//  Copyright (c) 2025 Metaform Systems, Inc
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
	"fmt"
	"io"
	"iter"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	cfmauth "github.com/eclipse-cfm/cfm/common/auth"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const contentType = "application/json"

// MaxPayloadSize is the largest request body in bytes that ReadPayload accepts.
const MaxPayloadSize = 1 << 20

// ErrorResponse represents a generic JSON error response
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Code    int    `json:"code,omitempty"`
	ID      string `json:"id,omitempty"`
}

type HttpHandler struct {
	Monitor system.LogMonitor
}

func (h HttpHandler) WriteError(w http.ResponseWriter, message string, statusCode int) {
	h.WriteErrorWithID(w, message, statusCode, "")
}

// WriteErrorWithID writes a JSON error response to the response writer
func (h HttpHandler) WriteErrorWithID(w http.ResponseWriter, message string, statusCode int, errorID string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)

	response := ErrorResponse{
		Error:   http.StatusText(statusCode),
		Message: message,
		Code:    statusCode,
	}

	if errorID != "" {
		response.ID = errorID
	}

	if err := json.NewEncoder(w).Encode(response); err != nil {
		h.Monitor.Infow("Error encoding JSON error response: %v", err)
	}
}

func (h HttpHandler) InvalidMethod(w http.ResponseWriter, req *http.Request, expectedMethod string) bool {
	if req.Method != expectedMethod {
		h.WriteError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return true
	}
	return false
}

// ReadPayload decodes the JSON request body into payload and validates it. It writes the error response and returns
// false if the body is larger than MaxPayloadSize, is not valid JSON or fails validation.
func (h HttpHandler) ReadPayload(w http.ResponseWriter, req *http.Request, payload any) bool {
	// Read the request body, which stops at the size limit
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, MaxPayloadSize))
	if err != nil {
		if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
			h.WriteError(w, fmt.Sprintf("Request body is larger than %d bytes", tooLarge.Limit), http.StatusRequestEntityTooLarge)
			return false
		}
		h.WriteError(w, "Failed to read request body", http.StatusBadRequest)
		return false
	}

	defer req.Body.Close()

	if err := json.Unmarshal(body, payload); err != nil {
		h.WriteError(w, jsonErrorMessage(err), http.StatusBadRequest)
		return false
	}

	if err := model.Validator.Struct(payload); err != nil {
		h.WriteError(w, "Invalid payload: "+model.ValidationMessage(err), http.StatusBadRequest)
		return false
	}
	return true
}

func (h HttpHandler) HandleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, types.ErrNotFound):
		h.WriteError(w, "Not found", http.StatusNotFound)
	case errors.Is(err, types.ErrConflict):
		h.WriteError(w, "Conflict", http.StatusConflict)
	case errors.Is(err, types.ErrInvalidInput):
		h.WriteError(w, "Invalid input", http.StatusBadRequest)
	case types.IsClientError(err):
		var clientErr types.ClientError
		errors.As(err, &clientErr)
		if badReq, ok := clientErr.(types.BadRequestError); ok {
			h.WriteError(w, fmt.Sprintf("Bad request: %s", badReq.Message), http.StatusBadRequest)
		} else {
			h.WriteError(w, fmt.Sprintf("Client error: %v", clientErr), http.StatusBadRequest)
		}
	default:
		// Fatal and unclassified errors carry internal details (database, NATS or driver messages), so the caller only
		// gets an ID that correlates the response with the logged error.
		id := uuid.New().String()
		h.Monitor.Severef("Internal error [%s]: %v", id, err)
		h.WriteErrorWithID(w, fmt.Sprintf("Internal server error occurred [%s]", id), http.StatusInternalServerError, id)
	}
}

// jsonErrorMessage describes why a request body could not be decoded without exposing internal type names.
func jsonErrorMessage(err error) string {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return fmt.Sprintf("Invalid JSON at offset %d", syntaxErr.Offset)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" {
		if kind := jsonKind(typeErr.Type); kind != "" {
			return fmt.Sprintf("Invalid JSON: field %q must be %s", typeErr.Field, kind)
		}
		return fmt.Sprintf("Invalid JSON: field %q has the wrong type", typeErr.Field)
	}
	return "Invalid JSON"
}

// jsonKind names the JSON type that decodes into t, or returns "" if there is no single one.
func jsonKind(t reflect.Type) string {
	if t == nil {
		return ""
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "an array"
	case reflect.Map, reflect.Struct:
		return "an object"
	default:
		return ""
	}
}

func (h HttpHandler) Created(w http.ResponseWriter) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusCreated)
}

func (h HttpHandler) Accepted(w http.ResponseWriter) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusAccepted)
}

func (h HttpHandler) ResponseAccepted(w http.ResponseWriter, response any) {
	h.Accepted(w)
	h.write(w, response)
}

func (h HttpHandler) OK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
}

func (h HttpHandler) ResponseOK(w http.ResponseWriter, response any) {
	h.OK(w)
	h.write(w, response)
}

func (h HttpHandler) ResponseCreated(w http.ResponseWriter, response any) {
	h.Created(w)
	h.write(w, response)
}

func (h HttpHandler) write(w http.ResponseWriter, response any) {
	if err := json.NewEncoder(w).Encode(response); err != nil {
		h.Monitor.Infow("Error encoding response: %v", err)
	}
}

// ClaimsRule is applied to the caller's claims and returns true when the requirement is satisfied.
type ClaimsRule struct {
	description string
	check       func(*cfmauth.Claims) bool
}

// RequireScope returns a ClaimsRule that checks for the given scope.
func RequireScope(scope string) ClaimsRule {
	return ClaimsRule{
		description: "required scope '" + scope + "' not present",
		check:       func(c *cfmauth.Claims) bool { return c.HasScope(scope) },
	}
}

// IsAuthorized checks whether the caller's token satisfies all given rules.
// Returns true when all rules pass. It fails closed: a request without claims in its context was not authenticated
// (for example, a route registered outside the auth middleware), so it writes a 401 and returns false. When auth is
// disabled, the no-op validator attaches anonymous claims that satisfy every rule.
// Returns false and writes a 403 naming the first failing rule.
func (h HttpHandler) IsAuthorized(w http.ResponseWriter, r *http.Request, rules ...ClaimsRule) bool {
	claims, ok := cfmauth.ClaimsFromContext(r.Context())
	if !ok || claims == nil {
		h.Monitor.Warnw("Request has no authentication claims, refusing it", "path", r.URL.Path)
		h.WriteError(w, "Not authenticated", http.StatusUnauthorized)
		return false
	}
	for _, rule := range rules {
		if !rule.check(claims) {
			h.WriteError(w, "Access not granted: "+rule.description, http.StatusForbidden)
			return false
		}
	}
	return true
}

// Principal returns the subject claim of the authenticated caller, cfmauth.AnonymousSubject when auth is disabled, or
// an empty string when the request carries no claims.
func (h HttpHandler) Principal(r *http.Request) string {
	claims, ok := cfmauth.ClaimsFromContext(r.Context())
	if !ok {
		return ""
	}
	return claims.Subject
}

func (h HttpHandler) ExtractPathVariable(w http.ResponseWriter, req *http.Request, key string) (string, bool) {
	value := chi.URLParam(req, key)
	if value == "" {
		h.WriteError(w, fmt.Sprintf("Missing %s parameter", key), http.StatusBadRequest)
		return "", false
	}
	return value, true
}

func (h HttpHandler) WriteLinkHeaders(w http.ResponseWriter, path string, offset int64, limit int64, totalCount int64) {
	links := []string{selfLink(path, offset, limit)}

	if offset+limit < totalCount {
		nextLink := fmt.Sprintf("<%s?offset=%d&limit=%d>; rel=\"next\"", path, offset+limit, limit)
		links = append(links, nextLink)
	}

	links = append(links, prevAndFirstLinks(path, offset, limit)...)

	if limit > 0 {
		lastOffset := ((totalCount - 1) / limit) * limit
		if lastOffset < 0 {
			lastOffset = 0
		}
		lastLink := fmt.Sprintf("<%s?offset=%d&limit=%d>; rel=\"last\"", path, lastOffset, limit)
		links = append(links, lastLink)
	}

	w.Header().Set("Link", strings.Join(links, ", "))
	w.Header().Set("X-Total-Count", fmt.Sprintf("%d", totalCount))
}

// writeUncountedLinkHeaders writes the links of a page whose entities were not counted. Without the count, the next
// and the last page are not known: a caller reads the next page as long as a page is full.
func writeUncountedLinkHeaders(w http.ResponseWriter, path string, offset int64, limit int64) {
	links := append([]string{selfLink(path, offset, limit)}, prevAndFirstLinks(path, offset, limit)...)
	w.Header().Set("Link", strings.Join(links, ", "))
}

func selfLink(path string, offset int64, limit int64) string {
	return fmt.Sprintf("<%s?offset=%d&limit=%d>; rel=\"self\"", path, offset, limit)
}

// prevAndFirstLinks returns the links to the previous page, if there is one, and to the first page.
func prevAndFirstLinks(path string, offset int64, limit int64) []string {
	var links []string
	if offset > 0 {
		prevOffset := offset - limit
		if prevOffset < 0 {
			prevOffset = 0
		}
		links = append(links, fmt.Sprintf("<%s?offset=%d&limit=%d>; rel=\"prev\"", path, prevOffset, limit))
	}
	return append(links, fmt.Sprintf("<%s?offset=0&limit=%d>; rel=\"first\"", path, limit))
}

func QueryEntities[T any](
	h *HttpHandler,
	w http.ResponseWriter,
	req *http.Request,
	path string,
	countFn func(context.Context, query.Predicate) (int64, error),
	queryFn func(context.Context, query.Predicate, store.PaginationOptions) iter.Seq2[T, error],
	transformFn func(T) any,
	txContext store.TransactionContext) {

	if h.InvalidMethod(w, req, http.MethodPost) {
		return
	}

	// The body is read and the predicate parsed before the transaction starts, so that a request that is rejected, or
	// a predicate that takes long to parse, does not hold a database connection.
	var queryMessage model.Query
	if !h.ReadPayload(w, req, &queryMessage) {
		return
	}
	// ReadPayload has validated the range of offset and limit, so only the default is left to apply. A request without
	// a limit must not return an unbounded number of entities.
	offset := queryMessage.Offset
	limit := queryMessage.Limit
	if limit == 0 {
		limit = model.DefaultQueryLimit
	}

	predicate, err := query.ParsePredicate(queryMessage.Predicate)
	if err != nil {
		h.WriteError(w, fmt.Sprintf("Client error: %v", err), http.StatusBadRequest)
		return
	}

	// Counting is a second pass over the matching entities, so it is only done when the caller asks for it
	var count func(ctx context.Context) (int64, error)
	if queryMessage.Count {
		count = func(ctx context.Context) (int64, error) { return countFn(ctx, predicate) }
	}

	streamEntities(h, w, req, path, store.PaginationOptions{Offset: offset, Limit: limit},
		count,
		func(ctx context.Context, options store.PaginationOptions) iter.Seq2[T, error] {
			return queryFn(ctx, predicate, options)
		},
		transformFn, txContext)
}

func ListEntities[T any](
	h *HttpHandler,
	w http.ResponseWriter,
	req *http.Request,
	path string,
	countFn func(context.Context) (int64, error),
	listFn func(context.Context, store.PaginationOptions) iter.Seq2[T, error],
	transformFn func(T) any,
	txContext store.TransactionContext) {

	if h.InvalidMethod(w, req, http.MethodGet) {
		return
	}

	offset := req.URL.Query().Get("offset")
	limit := req.URL.Query().Get("limit")
	options := store.PaginationOptions{}
	if offset != "" {
		offsetVal, err := strconv.Atoi(offset) // Safe conversion as prevision will not be lost
		if err != nil {
			h.WriteError(w, fmt.Sprintf("Invalid offset: %s", err), http.StatusBadRequest)
			return
		}
		options.Offset = int64(offsetVal) // Safe conversion as prevision will not be lost
	}
	if limit != "" {
		limitVal, err := strconv.Atoi(limit)
		if err != nil {
			h.WriteError(w, fmt.Sprintf("Invalid limit: %s", err), http.StatusBadRequest)
			return
		}
		options.Limit = int64(limitVal)
	}

	streamEntities(h, w, req, path, options, countFn, listFn, transformFn, txContext)
}

// streamFlushInterval is the number of entities that streamEntities writes between two flushes of the response.
const streamFlushInterval = 100

// streamEntities reads the entities in a transaction and writes them to the response as a JSON array while they are
// read.
//
// The status 200 is sent together with the first entity, so an error that occurs before is answered with an error
// status. After that the status cannot be changed anymore. An error then aborts the connection by panicking with
// http.ErrAbortHandler, so that the client sees a failed transfer and not a valid but incomplete array. For the same
// reason the array is only closed after the transaction has ended without an error.
//
// A nil countFn skips the count: the response then has no X-Total-Count header, and its Link header names neither the
// next nor the last page.
//
// The response is flushed after the first entity, so that the status is sent with it, and then every
// streamFlushInterval entities.
func streamEntities[T any](
	h *HttpHandler,
	w http.ResponseWriter,
	req *http.Request,
	path string,
	options store.PaginationOptions,
	countFn func(context.Context) (int64, error),
	listFn func(context.Context, store.PaginationOptions) iter.Seq2[T, error],
	transformFn func(T) any,
	txContext store.TransactionContext) {

	var totalCount int64
	started := false
	// start sends the status and the headers, and opens the array
	start := func() error {
		started = true
		if countFn != nil {
			h.WriteLinkHeaders(w, path, options.Offset, options.Limit, totalCount)
		} else {
			writeUncountedLinkHeaders(w, path, options.Offset, options.Limit)
		}
		h.OK(w)
		_, err := w.Write([]byte("["))
		return err
	}

	err := txContext.Execute(req.Context(), func(ctx context.Context) error {
		if countFn != nil {
			var err error
			if totalCount, err = countFn(ctx); err != nil {
				return err
			}
		}

		written := 0
		for entity, err := range listFn(ctx, options) {
			if err != nil {
				return fmt.Errorf("failed to read entities: %w", err)
			}
			// Encode before writing, so that an entity that cannot be encoded leaves no trace in the response
			encoded, err := json.Marshal(transformFn(entity))
			if err != nil {
				return fmt.Errorf("failed to encode entity: %w", err)
			}

			if !started {
				err = start()
			} else {
				_, err = w.Write([]byte(","))
			}
			if err != nil {
				return fmt.Errorf("failed to write response: %w", err)
			}
			if _, err = w.Write(append(encoded, '\n')); err != nil {
				return fmt.Errorf("failed to write response: %w", err)
			}

			if written%streamFlushInterval == 0 {
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
			written++
		}
		return nil
	})

	if err != nil && !started {
		h.HandleError(w, err)
		return
	}
	if err == nil && !started {
		err = start()
	}
	if err == nil {
		_, err = w.Write([]byte("]"))
	}
	if err != nil {
		if req.Context().Err() != nil {
			h.Monitor.Debugf("Client closed the connection while results were streamed: %v", err)
		} else {
			h.Monitor.Severef("Error streaming results, aborting the response: %v", err)
		}
		panic(http.ErrAbortHandler)
	}
}
