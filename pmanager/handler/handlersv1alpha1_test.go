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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cfmauth "github.com/eclipse-cfm/cfm/common/auth"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testOrchestrationType is an orchestration type without meaning to the engine.
const testOrchestrationType model.OrchestrationType = "test.orchestration"

type fakeProvisionManager struct {
	api.ProvisionManager
	orchestration *api.Orchestration
	err           error
	started       *model.OrchestrationManifest
}

func (f *fakeProvisionManager) Start(_ context.Context, manifest *model.OrchestrationManifest) (*api.Orchestration, error) {
	f.started = manifest
	return f.orchestration, f.err
}

func (f *fakeProvisionManager) GetOrchestration(context.Context, string, string) (*api.Orchestration, error) {
	return f.orchestration, f.err
}

func newTestOrchestration() *api.Orchestration {
	return &api.Orchestration{
		ID:                "orchestration-1",
		CorrelationID:     "profile-1",
		OrchestrationType: testOrchestrationType,
		ProcessingData:    map[string]any{"participantContextId": "secret-context"},
		OutputData:        map[string]any{"holderPid": "holder-1"},
		EngineState:       api.EngineState{Error: "boom"},
	}
}

func decodeObject(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body
}

func createOrchestrationRequest() *http.Request {
	body := `{"id":"orchestration-1","correlationId":"profile-1","orchestrationType":"vpa.deploy"}`
	return httptest.NewRequest(http.MethodPost, "/orchestrations", strings.NewReader(body))
}

func TestOrchestrationData_OnlyForAdmins(t *testing.T) {
	requests := map[string]func() *http.Request{
		"get": func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/orchestrations/orchestration-1", nil)
		},
		"create": createOrchestrationRequest,
	}

	for name, newRequest := range requests {
		t.Run(name+" without the admin scope", func(t *testing.T) {
			pm := &fakeProvisionManager{orchestration: newTestOrchestration()}
			claims := &cfmauth.Claims{Subject: "client-1", Scopes: []string{scopePmRead, scopePmWrite}}
			router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, newRequest())

			require.Less(t, w.Code, 300, w.Body.String())
			body := decodeObject(t, w)
			assert.Equal(t, "orchestration-1", body["id"])
			assert.Empty(t, body["processingData"])
			assert.Empty(t, body["outputData"])
			assert.NotContains(t, body, "engineState")
			assert.NotContains(t, w.Body.String(), "secret-context")
		})

		t.Run(name+" with the admin scope", func(t *testing.T) {
			pm := &fakeProvisionManager{orchestration: newTestOrchestration()}
			claims := &cfmauth.Claims{Subject: "operator", Scopes: []string{scopePmRead, scopePmWrite, scopePmAdmin}}
			router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, newRequest())

			require.Less(t, w.Code, 300, w.Body.String())
			body := decodeObject(t, w)
			assert.Equal(t, map[string]any{"participantContextId": "secret-context"}, body["processingData"])
			assert.Equal(t, map[string]any{"holderPid": "holder-1"}, body["outputData"])
			assert.NotContains(t, body, "engineState")
		})
	}
}

func TestOrchestrationError_OnlyForAdmins(t *testing.T) {
	const storedError = "Post \"http://vault.internal:8200/v1/secret\": 500 downstream-body"

	requests := map[string]func() *http.Request{
		"get": func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/orchestrations/orchestration-1", nil)
		},
		"create": createOrchestrationRequest,
	}
	admin := []string{scopePmRead, scopePmWrite, scopePmAdmin}
	noAdmin := []string{scopePmRead, scopePmWrite}

	tests := []struct {
		name       string
		scopes     []string
		state      api.OrchestrationState
		error      string
		finishedBy string
		expected   any
	}{
		{name: "without the admin scope", scopes: noAdmin, state: api.OrchestrationStateErrored, error: storedError, finishedBy: "A1",
			expected: "activity A1 of orchestration orchestration-1 failed"},
		{name: "without the admin scope, failed activity not recorded", scopes: noAdmin, state: api.OrchestrationStateErrored, error: storedError,
			expected: "orchestration orchestration-1 failed"},
		{name: "without the admin scope, not failed", scopes: noAdmin, state: api.OrchestrationStateCompleted, finishedBy: "A1"},
		{name: "with the admin scope of another namespace", scopes: append([]string{namespaceScope("second", permissionAdmin)}, noAdmin...),
			state: api.OrchestrationStateErrored, error: storedError, finishedBy: "A1",
			expected: "activity A1 of orchestration orchestration-1 failed"},
		{name: "with the admin scope", scopes: admin, state: api.OrchestrationStateErrored, error: storedError, finishedBy: "A1",
			expected: storedError},
		{name: "with the admin scope, not failed", scopes: admin, state: api.OrchestrationStateCompleted, finishedBy: "A1"},
	}

	for requestName, newRequest := range requests {
		for _, tt := range tests {
			t.Run(requestName+" "+tt.name, func(t *testing.T) {
				orchestration := newTestOrchestration()
				orchestration.State = tt.state
				orchestration.EngineState = api.EngineState{Error: tt.error, FinishedBy: tt.finishedBy}
				pm := &fakeProvisionManager{orchestration: orchestration}
				router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), &cfmauth.Claims{Subject: "client-1", Scopes: tt.scopes})

				w := httptest.NewRecorder()
				router.ServeHTTP(w, newRequest())

				require.Less(t, w.Code, 300, w.Body.String())
				body := decodeObject(t, w)
				if tt.expected == nil {
					assert.NotContains(t, body, "error")
				} else {
					assert.Equal(t, tt.expected, body["error"])
				}
				if tt.expected != storedError {
					assert.NotContains(t, w.Body.String(), "vault.internal")
					assert.NotContains(t, w.Body.String(), "downstream-body")
				}
			})
		}
	}
}

// The provision manager reports an ID that does not exist in the namespace as nil, without an error
func TestGetOrchestration_UnknownID(t *testing.T) {
	scopes := map[string][]string{
		"without the admin scope": {scopePmRead},
		"with the admin scope":    {scopePmRead, scopePmAdmin},
	}

	for name, granted := range scopes {
		t.Run(name, func(t *testing.T) {
			pm := &fakeProvisionManager{}
			claims := &cfmauth.Claims{Subject: "client-1", Scopes: granted}
			router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/orchestrations/does-not-exist", nil))

			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			body := decodeObject(t, w)
			assert.Equal(t, "Not found", body["message"])
			assert.EqualValues(t, http.StatusNotFound, body["code"])
		})
	}
}

func TestGetOrchestration_Error(t *testing.T) {
	pm := &fakeProvisionManager{err: fmt.Errorf("orchestration is gone: %w", types.ErrNotFound)}
	claims := &cfmauth.Claims{Subject: "client-1", Scopes: []string{scopePmRead}}
	router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/orchestrations/orchestration-1", nil))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestCreateOrchestration_IDConflict(t *testing.T) {
	pm := &fakeProvisionManager{err: fmt.Errorf("orchestration exists: %w", types.ErrConflict)}
	claims := &cfmauth.Claims{Subject: "client-1", Scopes: []string{scopePmWrite}}
	router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, createOrchestrationRequest())

	assert.Equal(t, http.StatusConflict, w.Code)
}

// A response is only published for a caller that names the subject it receives the response on. The caller cannot set
// this in another way.
func TestCreateOrchestration_NoResponseWithoutReplyTo(t *testing.T) {
	tests := []struct {
		name       string
		field      string
		noResponse bool
	}{
		{"without replyTo", ``, true},
		{"with an empty replyTo", `,"replyTo":""`, true},
		{"with replyTo", `,"replyTo":"my-response"`, false},
		{"with the default response subject", `,"replyTo":"cfm-orchestration-response"`, false},
		{"set by the caller without replyTo", `,"noResponse":false`, true},
		{"set by the caller with replyTo", `,"replyTo":"my-response","noResponse":true`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pm := &fakeProvisionManager{orchestration: newTestOrchestration()}
			claims := &cfmauth.Claims{Subject: "client-1", Scopes: []string{scopePmWrite}}
			router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)
			body := `{"id":"orchestration-1","correlationId":"profile-1","orchestrationType":"vpa.deploy"` + tt.field + `}`

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/orchestrations", strings.NewReader(body)))

			require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
			require.NotNil(t, pm.started)
			assert.Equal(t, tt.noResponse, pm.started.NoResponse)
		})
	}
}

// A manifest whose ID or correlation ID cannot be stored is rejected before the orchestration is started
func TestCreateOrchestration_RejectsInvalidIDs(t *testing.T) {
	bodies := map[string]string{
		"ID with a dot":           `{"id":"orchestration.1","correlationId":"profile-1","orchestrationType":"vpa.deploy"}`,
		"ID with a wildcard":      `{"id":"orchestration-*","correlationId":"profile-1","orchestrationType":"vpa.deploy"}`,
		"correlation ID too long": `{"id":"orchestration-1","correlationId":"` + strings.Repeat("c", 256) + `","orchestrationType":"vpa.deploy"}`,
	}

	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			// the provision manager would accept the manifest
			pm := &fakeProvisionManager{orchestration: newTestOrchestration()}
			claims := &cfmauth.Claims{Subject: "client-1", Scopes: []string{scopePmWrite}}
			router := newClaimsRouter(NewHandler(pm, nil, nil, system.NoopMonitor{}), claims)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/orchestrations", strings.NewReader(body)))

			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// fakeDefinitionManager records the orchestration definitions it is asked to create
type fakeDefinitionManager struct {
	api.DefinitionManager
	created []*api.OrchestrationDefinition
	calls   int
	err     error
}

func (f *fakeDefinitionManager) CreateOrchestrationDefinitions(_ context.Context, definitions []*api.OrchestrationDefinition) ([]*api.OrchestrationDefinition, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	f.created = append(f.created, definitions...)
	return definitions, nil
}

func createOrchestrationDefinitionRequest(compensation string) *http.Request {
	body := `{"id":"template-1","activities":{` +
		`"test.deploy":[{"id":"a1","type":"test-activity"}],` +
		`"test.rollback":[{"id":"a2","type":"test-activity"}]}` +
		compensation + `}`
	return httptest.NewRequest(http.MethodPost, "/orchestration-definitions", strings.NewReader(body))
}

func TestCreateOrchestrationDefinition_SetsCompensationType(t *testing.T) {
	dm := &fakeDefinitionManager{}
	claims := &cfmauth.Claims{Subject: "admin-1", Scopes: []string{scopePmAdmin}}
	router := newClaimsRouter(NewHandler(nil, dm, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, createOrchestrationDefinitionRequest(`,"compensation":{"test.deploy":"test.rollback"}`))

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, 1, dm.calls, "the definitions of a template are created in one call")
	require.Len(t, dm.created, 2)
	for _, definition := range dm.created {
		if definition.Type == "test.deploy" {
			assert.Equal(t, model.OrchestrationType("test.rollback"), definition.CompensationType)
		} else {
			assert.Empty(t, definition.CompensationType)
		}
	}
}

func TestCreateOrchestrationDefinition_WithoutCompensation(t *testing.T) {
	dm := &fakeDefinitionManager{}
	claims := &cfmauth.Claims{Subject: "admin-1", Scopes: []string{scopePmAdmin}}
	router := newClaimsRouter(NewHandler(nil, dm, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, createOrchestrationDefinitionRequest(""))

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Len(t, dm.created, 2)
	for _, definition := range dm.created {
		assert.Empty(t, definition.CompensationType)
	}
}

func TestCreateOrchestrationDefinition_Conflict(t *testing.T) {
	dm := &fakeDefinitionManager{err: fmt.Errorf("definition exists: %w", types.ErrConflict)}
	claims := &cfmauth.Claims{Subject: "admin-1", Scopes: []string{scopePmAdmin}}
	router := newClaimsRouter(NewHandler(nil, dm, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, createOrchestrationDefinitionRequest(""))

	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
}

func TestCreateOrchestrationDefinition_RejectsInvalidCompensation(t *testing.T) {
	dm := &fakeDefinitionManager{}
	claims := &cfmauth.Claims{Subject: "admin-1", Scopes: []string{scopePmAdmin}}
	router := newClaimsRouter(NewHandler(nil, dm, nil, system.NoopMonitor{}), claims)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, createOrchestrationDefinitionRequest(`,"compensation":{"test.deploy":"test.unknown"}`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, dm.created)
}

func TestCreateOrchestrationDefinition_RejectsInvalidActivities(t *testing.T) {
	bodies := map[string]string{
		"invalid orchestration type": `{"activities":{"test deploy":[{"id":"a1","type":"test-activity"}]}}`,
		"empty orchestration type":   `{"activities":{"":[{"id":"a1","type":"test-activity"}]}}`,
		"type without activities":    `{"activities":{"test.deploy":[]}}`,
		"type with null activities":  `{"activities":{"test.deploy":null}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			dm := &fakeDefinitionManager{}
			claims := &cfmauth.Claims{Subject: "admin-1", Scopes: []string{scopePmAdmin}}
			router := newClaimsRouter(NewHandler(nil, dm, nil, system.NoopMonitor{}), claims)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/orchestration-definitions", strings.NewReader(body)))

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Empty(t, dm.created)
		})
	}
}
