//  Copyright (c) 2026 Metaform Systems, Inc
//
//  This program and the accompanying materials are made available under the
//  terms of the Apache License, Version 2.0 which is available at
//  https://www.apache.org/licenses/LICENSE-2.0
//
//  SPDX-License-Identifier: Apache-2.0
//
//  Contributors:
//       Metaform Systems, Inc. - initial API and implementation
//

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingTransactionContext fails before or after it runs the operation, and records the error the operation returned.
type failingTransactionContext struct {
	beginErr     error
	commitErr    error
	operationErr error
}

func (f *failingTransactionContext) Execute(ctx context.Context, operation func(context.Context) error) error {
	if f.beginErr != nil {
		return f.beginErr
	}
	if f.operationErr = operation(ctx); f.operationErr != nil {
		return f.operationErr
	}
	return f.commitErr
}

// streamScenario is what the store and the transaction do while a list of entities is read.
type streamScenario struct {
	countErr  error
	entities  []any
	streamErr error // returned after the entities
	trx       failingTransactionContext
}

// streamEndpoints are the functions that stream entities, each called with a valid request.
var streamEndpoints = map[string]func(h *HttpHandler, w http.ResponseWriter, req *http.Request, s *streamScenario){
	"query": func(h *HttpHandler, w http.ResponseWriter, req *http.Request, s *streamScenario) {
		queryThings(h, w, req, s, `{"predicate": "true", "count": true}`)
	},
	"query without count": func(h *HttpHandler, w http.ResponseWriter, req *http.Request, s *streamScenario) {
		queryThings(h, w, req, s, `{"predicate": "true"}`)
	},
	"list": func(h *HttpHandler, w http.ResponseWriter, req *http.Request, s *streamScenario) {
		listReq := httptest.NewRequest(http.MethodGet, "/things", nil).WithContext(req.Context())
		ListEntities[any](h, w, listReq, "/things",
			func(context.Context) (int64, error) { return int64(len(s.entities)), s.countErr },
			func(context.Context, store.PaginationOptions) iter.Seq2[any, error] { return s.stream },
			func(entity any) any { return entity },
			&s.trx)
	},
}

// counted tells whether the endpoint counts the entities
func counted(endpoint string) bool {
	return endpoint != "query without count"
}

func queryThings(h *HttpHandler, w http.ResponseWriter, req *http.Request, s *streamScenario, body string) {
	queryReq := httptest.NewRequest(http.MethodPost, "/things", strings.NewReader(body)).WithContext(req.Context())
	QueryEntities[any](h, w, queryReq, "/things",
		func(context.Context, query.Predicate) (int64, error) { return int64(len(s.entities)), s.countErr },
		func(context.Context, query.Predicate, store.PaginationOptions) iter.Seq2[any, error] { return s.stream },
		func(entity any) any { return entity },
		&s.trx)
}

func (s *streamScenario) stream(yield func(any, error) bool) {
	for _, entity := range s.entities {
		if !yield(entity, nil) {
			return
		}
	}
	if s.streamErr != nil {
		yield(nil, s.streamErr)
	}
}

// get calls the endpoint over HTTP, with the recovery middleware of the router, and returns the response, the part of
// the body that was received and the error the client got while it read the body.
func (s *streamScenario) get(t *testing.T, endpoint string) (*http.Response, string, error) {
	t.Helper()
	finished := make(chan struct{})
	router := chi.NewRouter()
	router.Use(middleware.Recoverer)
	router.Get("/", func(w http.ResponseWriter, req *http.Request) {
		defer close(finished)
		streamEndpoints[endpoint](&HttpHandler{Monitor: system.NoopMonitor{}}, w, req, s)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	response, err := server.Client().Get(server.URL)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	<-finished // the caller reads what the handler recorded in s
	return response, string(body), err
}

func TestStreamEntities_Success(t *testing.T) {
	tests := map[string]struct {
		entities []any
		body     string
	}{
		"no entities":  {entities: nil, body: "[]"},
		"two entities": {entities: []any{"one", "two"}, body: "[\"one\"\n,\"two\"\n]"},
	}
	for endpoint := range streamEndpoints {
		for name, tc := range tests {
			t.Run(endpoint+"/"+name, func(t *testing.T) {
				s := &streamScenario{entities: tc.entities}

				response, body, err := s.get(t, endpoint)

				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, response.StatusCode)
				assert.Equal(t, "application/json", response.Header.Get("Content-Type"))
				assert.Equal(t, counted(endpoint), response.Header.Get("X-Total-Count") != "")
				assert.NotEmpty(t, response.Header.Get("Link"))
				assert.Equal(t, tc.body, body)
			})
		}
	}
}

// An error before the first entity is sent is answered with an error status
func TestStreamEntities_FailsBeforeTheFirstEntity(t *testing.T) {
	failure := errors.New("pq: secret detail")
	tests := map[string]struct {
		scenario streamScenario
		status   int
	}{
		"transaction cannot be started": {streamScenario{trx: failingTransactionContext{beginErr: failure}}, http.StatusInternalServerError},
		"count fails":                   {streamScenario{countErr: failure}, http.StatusInternalServerError},
		"count fails with client error": {streamScenario{countErr: types.ErrInvalidInput}, http.StatusBadRequest},
		"query fails":                   {streamScenario{streamErr: failure}, http.StatusInternalServerError},
		"first entity is not encodable": {streamScenario{entities: []any{make(chan int)}}, http.StatusInternalServerError},
		"commit of empty result fails":  {streamScenario{trx: failingTransactionContext{commitErr: failure}}, http.StatusInternalServerError},
	}
	for endpoint := range streamEndpoints {
		for name, tc := range tests {
			if tc.scenario.countErr != nil && !counted(endpoint) {
				continue
			}
			t.Run(endpoint+"/"+name, func(t *testing.T) {
				s := tc.scenario

				response, body, err := s.get(t, endpoint)

				require.NoError(t, err)
				assert.Equal(t, tc.status, response.StatusCode)
				assert.Empty(t, response.Header.Get("X-Total-Count"))
				assert.Empty(t, response.Header.Get("Link"))
				assert.NotContains(t, body, "secret detail")

				var errorResponse ErrorResponse
				require.NoError(t, json.Unmarshal([]byte(body), &errorResponse))
				assert.Equal(t, tc.status, errorResponse.Code)
			})
		}
	}
}

// An error after the first entity was sent aborts the connection, so that the client cannot take the part it received
// for the complete result
func TestStreamEntities_FailsInTheMiddleOfTheStream(t *testing.T) {
	failure := errors.New("connection lost")
	tests := map[string]struct {
		scenario     streamScenario
		operationErr bool // the operation reports the error, so that the transaction is rolled back
	}{
		"store fails":             {streamScenario{entities: []any{"one", "two"}, streamErr: failure}, true},
		"entity is not encodable": {streamScenario{entities: []any{"one", "two", make(chan int), "four"}}, true},
		"commit fails":            {streamScenario{entities: []any{"one", "two"}, trx: failingTransactionContext{commitErr: failure}}, false},
	}
	for endpoint := range streamEndpoints {
		for name, tc := range tests {
			t.Run(endpoint+"/"+name, func(t *testing.T) {
				s := tc.scenario

				response, body, err := s.get(t, endpoint)

				assert.Equal(t, http.StatusOK, response.StatusCode, "the status was sent before the error")
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				assert.Contains(t, body, `"one"`, "the first entity is flushed with the status")
				assert.NotContains(t, body, "four")
				assert.False(t, json.Valid([]byte(body)), "the part that was received must not be a valid array: %s", body)
				if tc.operationErr {
					assert.Error(t, s.trx.operationErr)
				}
			})
		}
	}
}

// The response is only flushed every streamFlushInterval entities. An error between two flushes still aborts the
// connection, and the part that was received is no valid array
func TestStreamEntities_FailsBetweenTwoFlushes(t *testing.T) {
	entities := make([]any, streamFlushInterval+streamFlushInterval/2)
	for i := range entities {
		entities[i] = i
	}
	for endpoint := range streamEndpoints {
		t.Run(endpoint, func(t *testing.T) {
			s := &streamScenario{entities: entities, streamErr: errors.New("connection lost")}

			response, body, err := s.get(t, endpoint)

			assert.Equal(t, http.StatusOK, response.StatusCode, "the status was sent with the first entity")
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.False(t, json.Valid([]byte(body)), "the part that was received must not be a valid array")
		})
	}
}

// More entities than one flush interval are streamed in one valid array
func TestStreamEntities_StreamsAcrossFlushes(t *testing.T) {
	entities := make([]any, 2*streamFlushInterval+1)
	for i := range entities {
		entities[i] = i
	}
	for endpoint := range streamEndpoints {
		t.Run(endpoint, func(t *testing.T) {
			s := &streamScenario{entities: entities}

			response, body, err := s.get(t, endpoint)

			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, response.StatusCode)
			var received []int
			require.NoError(t, json.Unmarshal([]byte(body), &received))
			assert.Len(t, received, len(entities))
		})
	}
}

func TestListEntities_RejectsInvalidPaginationBeforeTheTransaction(t *testing.T) {
	for _, parameter := range []string{"offset", "limit"} {
		t.Run(parameter, func(t *testing.T) {
			trx := &countingTransactionContext{}
			w := httptest.NewRecorder()

			ListEntities[any](&HttpHandler{Monitor: system.NoopMonitor{}}, w,
				httptest.NewRequest(http.MethodGet, "/things?"+parameter+"=x", nil), "/things",
				func(context.Context) (int64, error) { return 0, nil },
				func(context.Context, store.PaginationOptions) iter.Seq2[any, error] {
					return func(func(any, error) bool) {}
				},
				func(entity any) any { return entity },
				trx)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "Invalid "+parameter)
			assert.Zero(t, trx.started)
		})
	}
}
