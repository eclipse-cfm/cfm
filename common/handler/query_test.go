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
	"iter"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type queryTestEntity struct {
	Name string `json:"name"`
}

// countingTransactionContext counts the transactions that were started.
type countingTransactionContext struct {
	started int
}

func (c *countingTransactionContext) Execute(ctx context.Context, callback func(ctx context.Context) error) error {
	c.started++
	return callback(ctx)
}

// queryResult is what a call of QueryEntities did.
type queryResult struct {
	response     *httptest.ResponseRecorder
	transactions int
	storeCalls   int
	predicate    query.Predicate
	pagination   store.PaginationOptions
}

// runQuery sends the body to QueryEntities, backed by a store with one entity.
func runQuery(body string) queryResult {
	h := &HttpHandler{Monitor: system.NoopMonitor{}}
	trx := &countingTransactionContext{}
	result := queryResult{response: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "/things/query", strings.NewReader(body))

	QueryEntities[queryTestEntity](h, result.response, req, "/things/query",
		func(_ context.Context, predicate query.Predicate) (int64, error) {
			result.storeCalls++
			result.predicate = predicate
			return 1, nil
		},
		func(_ context.Context, _ query.Predicate, options store.PaginationOptions) iter.Seq2[queryTestEntity, error] {
			result.storeCalls++
			result.pagination = options
			return func(yield func(queryTestEntity, error) bool) {
				yield(queryTestEntity{Name: "one"}, nil)
			}
		},
		func(entity queryTestEntity) any { return entity },
		trx)

	result.transactions = trx.started
	return result
}

func queryBody(t *testing.T, predicate string) string {
	t.Helper()
	body, err := json.Marshal(model.Query{Predicate: predicate})
	require.NoError(t, err)
	return string(body)
}

func TestQueryEntities_ReturnsMatches(t *testing.T) {
	result := runQuery(`{"predicate": "name = 'one'", "offset": 5, "limit": 20}`)

	require.Equal(t, http.StatusOK, result.response.Code, result.response.Body.String())
	assert.Equal(t, 1, result.transactions)
	assert.Equal(t, 2, result.storeCalls)
	assert.Equal(t, "name = one", result.predicate.String())
	assert.Equal(t, store.PaginationOptions{Offset: 5, Limit: 20}, result.pagination)
	assert.Equal(t, "1", result.response.Header().Get("X-Total-Count"))

	var entities []queryTestEntity
	require.NoError(t, json.Unmarshal(result.response.Body.Bytes(), &entities))
	assert.Equal(t, []queryTestEntity{{Name: "one"}}, entities)
}

func TestQueryEntities_AcceptsPredicateAtTheLimits(t *testing.T) {
	const prefix, suffix = "name = '", "'"
	predicates := map[string]string{
		"longest predicate": prefix + strings.Repeat("a", query.MaxPredicateLength-len(prefix)-len(suffix)) + suffix,
		"deepest nesting": strings.Repeat("(", query.MaxPredicateDepth) + "name = 'one' AND name != 'two'" +
			strings.Repeat(")", query.MaxPredicateDepth),
	}

	for name, predicate := range predicates {
		t.Run(name, func(t *testing.T) {
			result := runQuery(queryBody(t, predicate))

			require.Equal(t, http.StatusOK, result.response.Code, result.response.Body.String())
			assert.Equal(t, 1, result.transactions)
		})
	}
}

// A request that is rejected must not start a transaction, because a transaction holds a database connection
func TestQueryEntities_RejectsRequestBeforeTheTransaction(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		status  int
		message string
	}{
		{
			name:    "predicate too long",
			body:    queryBody(t, "name = '"+strings.Repeat("a", query.MaxPredicateLength)+"'"),
			status:  http.StatusBadRequest,
			message: "Client error: predicate is too long: 4105 characters, the limit is 4096",
		},
		{
			name:    "predicate nested too deeply",
			body:    queryBody(t, strings.Repeat("(", query.MaxPredicateDepth+1)+"name = 'one' AND name != 'two'"+strings.Repeat(")", query.MaxPredicateDepth+1)),
			status:  http.StatusBadRequest,
			message: "Client error: predicate is nested too deeply: 33 levels of parentheses, the limit is 32",
		},
		{
			name:    "unclosed parentheses",
			body:    queryBody(t, strings.Repeat("(", 4000)),
			status:  http.StatusBadRequest,
			message: "Client error: predicate is nested too deeply: 4000 levels of parentheses, the limit is 32",
		},
		{
			name:    "syntax error",
			body:    queryBody(t, "name ="),
			status:  http.StatusBadRequest,
			message: "Client error: parse error",
		},
		{
			name:    "invalid JSON",
			body:    `{"predicate": `,
			status:  http.StatusBadRequest,
			message: "Invalid JSON",
		},
		{
			name:    "body too large",
			body:    `{"predicate": "` + strings.Repeat("a", MaxPayloadSize) + `"}`,
			status:  http.StatusRequestEntityTooLarge,
			message: "Request body is larger than 1048576 bytes",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := runQuery(tc.body)

			assert.Equal(t, tc.status, result.response.Code)
			assert.Equal(t, 0, result.transactions)
			assert.Equal(t, 0, result.storeCalls)

			var response ErrorResponse
			require.NoError(t, json.Unmarshal(result.response.Body.Bytes(), &response))
			assert.Contains(t, response.Message, tc.message)
			assert.Equal(t, tc.status, response.Code)
		})
	}
}

// The OpenAPI document takes the length limit from the struct tag, which cannot refer to the constant
func TestQueryPredicate_DocumentedLengthMatchesTheLimit(t *testing.T) {
	field, ok := reflect.TypeOf(model.Query{}).FieldByName("Predicate")
	require.True(t, ok)

	assert.Equal(t, strconv.Itoa(query.MaxPredicateLength), field.Tag.Get("maxLength"))
	assert.Contains(t, field.Tag.Get("description"), strconv.Itoa(query.MaxPredicateDepth)+" nested levels")
}
