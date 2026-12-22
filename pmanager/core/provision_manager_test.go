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

package core

import (
	"context"
	"errors"
	"iter"
	"strconv"
	"strings"
	"testing"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	cmocks "github.com/eclipse-cfm/cfm/common/mocks"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/eclipse-cfm/cfm/pmanager/memorystore"
	"github.com/eclipse-cfm/cfm/pmanager/mocks"
)

func TestProvisionManager_Start(t *testing.T) {
	tests := []struct {
		name          string
		manifest      *model.OrchestrationManifest
		setupStore    func(store api.DefinitionStore)
		setupOrch     func(orch *mocks.MockOrchestrator)
		expectedError string
		// expectedRecoverable is whether the error must be recoverable, so that the start is retried
		expectedRecoverable bool
		expectedResult      *api.Orchestration
	}{
		{
			name: "successful deployment with new orchestration",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-1",
				OrchestrationType: "test-type",
				Payload:           map[string]any{"key": "value"},
			},
			setupStore: func(store api.DefinitionStore) {
				definition := &api.OrchestrationDefinition{
					Type: "test-type",
					Activities: []api.Activity{
						{
							ID:   "activity1",
							Type: "test-activity",
						},
					},
				}
				ctx := context.Background()
				_, _ = store.StoreOrchestrationDefinition(ctx, definition)
			},
			setupOrch: func(orch *mocks.MockOrchestrator) {
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-1").Return(nil, nil)
				orch.EXPECT().Execute(mock.Anything, mock.AnythingOfType("*api.Orchestration")).Return(nil)
			},
			expectedResult: &api.Orchestration{
				ID: "test-orchestration-1",
			},
		},
		{
			name: "deduplication - successful deployment with existing orchestration",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-2",
				OrchestrationType: "test-type",
				Payload:           map[string]any{"key": "value"},
			},
			setupStore: func(store api.DefinitionStore) {
				definition := &api.OrchestrationDefinition{
					Type: "test-type",
					Activities: []api.Activity{
						{
							ID:   "activity1",
							Type: "test-activity",
						},
					},
				}
				ctx := context.Background()
				_, _ = store.StoreOrchestrationDefinition(ctx, definition)
			},
			setupOrch: func(orch *mocks.MockOrchestrator) {
				existingOrch := &api.Orchestration{
					ID:                "test-orchestration-2",
					OrchestrationType: "test-type",
					State:             api.OrchestrationStateRunning,
				}
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-2").Return(existingOrch, nil)
			},
			expectedResult: &api.Orchestration{
				ID: "test-orchestration-2",
			},
		},
		{
			name: "deduplication - existing orchestration that was not started is executed again",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-7",
				OrchestrationType: "test-type",
			},
			setupStore: storeTestDefinition,
			setupOrch: func(orch *mocks.MockOrchestrator) {
				existingOrch := &api.Orchestration{
					ID:                "test-orchestration-7",
					OrchestrationType: "test-type",
					State:             api.OrchestrationStateInitialized,
				}
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-7").Return(existingOrch, nil)
				orch.EXPECT().Execute(mock.Anything, existingOrch).Return(nil)
			},
			expectedResult: &api.Orchestration{
				ID: "test-orchestration-7",
			},
		},
		{
			name: "deduplication - existing orchestration of a different type is a conflict",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-8",
				OrchestrationType: "test-type",
			},
			setupStore: storeTestDefinition,
			setupOrch: func(orch *mocks.MockOrchestrator) {
				existingOrch := &api.Orchestration{
					ID:                "test-orchestration-8",
					OrchestrationType: "other-type",
					State:             api.OrchestrationStateInitialized,
				}
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-8").Return(existingOrch, nil)
			},
			expectedError: "already exists with a different namespace, type or correlation ID",
		},
		{
			name: "deduplication - existing orchestration with a different correlation ID is a conflict",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-9",
				CorrelationID:     "profile-1",
				OrchestrationType: "test-type",
			},
			setupStore: storeTestDefinition,
			setupOrch: func(orch *mocks.MockOrchestrator) {
				existingOrch := &api.Orchestration{
					ID:                "test-orchestration-9",
					CorrelationID:     "profile-2",
					OrchestrationType: "test-type",
					State:             api.OrchestrationStateRunning,
				}
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-9").Return(existingOrch, nil)
			},
			expectedError: "already exists with a different namespace, type or correlation ID",
		},
		{
			name: "orchestration definition not found",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-3",
				OrchestrationType: "non-existent-type",
				Payload:           map[string]any{"key": "value"},
			},
			setupStore: func(store api.DefinitionStore) {
				// Don't store any definitions
			},
			setupOrch: func(orch *mocks.MockOrchestrator) {
				// No orchestrator calls expected
			},
			expectedError: "orchestration type 'non-existent-type' not found",
		},
		{
			name: "orchestrator get orchestration error",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-5",
				OrchestrationType: "test-type",
				Payload:           map[string]any{"key": "value"},
			},
			setupStore: func(store api.DefinitionStore) {
				definition := &api.OrchestrationDefinition{
					Type: "test-type",
					Activities: []api.Activity{
						{
							ID:   "activity1",
							Type: "test-activity",
						},
					},
				}
				ctx := context.Background()
				_, _ = store.StoreOrchestrationDefinition(ctx, definition)
			},
			setupOrch: func(orch *mocks.MockOrchestrator) {
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-5").Return(nil, errors.New("orchestrator error"))
			},
			expectedError: "error performing de-duplication for test-orchestration-5",
		},
		{
			name: "orchestrator execute orchestration error",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-6",
				OrchestrationType: "test-type",
				Payload:           map[string]any{"key": "value"},
			},
			setupStore: func(store api.DefinitionStore) {
				definition := &api.OrchestrationDefinition{
					Type: "test-type",
					Activities: []api.Activity{
						{
							ID:   "activity1",
							Type: "test-activity",
						},
					},
				}
				ctx := context.Background()
				_, _ = store.StoreOrchestrationDefinition(ctx, definition)
			},
			setupOrch: func(orch *mocks.MockOrchestrator) {
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-6").Return(nil, nil)
				orch.EXPECT().Execute(mock.Anything, mock.AnythingOfType("*api.Orchestration")).Return(errors.New("execution error"))
			},
			expectedError: "error executing orchestration",
		},
		{
			name: "orchestrator execute orchestration recoverable error",
			manifest: &model.OrchestrationManifest{
				ID:                "test-orchestration-8",
				OrchestrationType: "test-type",
			},
			setupStore: storeTestDefinition,
			setupOrch: func(orch *mocks.MockOrchestrator) {
				orch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-orchestration-8").Return(nil, nil)
				orch.EXPECT().Execute(mock.Anything, mock.AnythingOfType("*api.Orchestration")).
					Return(types.NewRecoverableError("enqueue failed"))
			},
			expectedError:       "error executing orchestration",
			expectedRecoverable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup memory store
			definitionStore := memorystore.NewDefinitionStore()
			tt.setupStore(definitionStore)

			// Setup mock orchestrator
			mockOrch := mocks.NewMockOrchestrator(t)
			tt.setupOrch(mockOrch)

			// Create provision manager
			pm := &provisionManager{
				orchestrator: mockOrch,
				store:        definitionStore,
				monitor:      &system.NoopMonitor{},
				trxContext:   store.NoOpTransactionContext{},
			}

			// Execute test
			ctx := context.Background()
			result, err := pm.Start(ctx, tt.manifest)

			// Assert results
			if tt.expectedError != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.expectedError)
				assert.Equal(t, tt.expectedRecoverable, types.IsRecoverable(err))
				assert.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.Equal(t, tt.expectedResult.ID, result.ID)
				//if tt.expectedResult.Status != "" {
				//	assert.Equal(t, tt.expectedResult.Status, result.Status)
				//}
			}
		})
	}
}

// storeTestDefinition stores a definition of type test-type with a single activity.
func storeTestDefinition(store api.DefinitionStore) {
	definition := &api.OrchestrationDefinition{
		Type:       "test-type",
		Activities: []api.Activity{{ID: "activity1", Type: "test-activity"}},
	}
	_, _ = store.StoreOrchestrationDefinition(context.Background(), definition)
}

// Test helper to verify orchestration instantiation
func TestProvisionManager_Start_OrchestrationInstantiation(t *testing.T) {
	// Setup memory store with test definition
	definitionStore := memorystore.NewDefinitionStore()
	definition := createTestOrchestrationDefinition("test-type")

	ctx := context.Background()
	_, _ = definitionStore.StoreOrchestrationDefinition(ctx, definition)

	// Setup mock orchestrator
	mockOrch := mocks.NewMockOrchestrator(t)
	mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "test-deployment").Return(nil, nil)
	mockOrch.EXPECT().Execute(mock.Anything, mock.MatchedBy(func(orch *api.Orchestration) bool {
		// Verify orchestration properties
		return orch.ID == "test-deployment"
	})).Return(nil)

	// Create provision manager
	pm := &provisionManager{
		orchestrator: mockOrch,
		store:        definitionStore,
		monitor:      &system.NoopMonitor{},
		trxContext:   store.NoOpTransactionContext{},
	}

	// Create test manifest
	manifest := &model.OrchestrationManifest{
		ID:                "test-deployment",
		OrchestrationType: "test-type",
		Payload:           map[string]any{"key": "value"},
	}

	// Execute test
	result, err := pm.Start(ctx, manifest)

	// Assert results
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "test-deployment", result.ID)
}

func TestProvisionManager_Start_RecordsCompensatedOrchestration(t *testing.T) {
	definitionStore := memorystore.NewDefinitionStore()
	ctx := context.Background()
	_, _ = definitionStore.StoreOrchestrationDefinition(ctx, createTestOrchestrationDefinition("test-type"))

	mockOrch := mocks.NewMockOrchestrator(t)
	mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "compensation").Return(nil, nil)
	mockOrch.EXPECT().Execute(mock.Anything, mock.MatchedBy(func(orch *api.Orchestration) bool {
		return orch.CompensatedOrchestrationID == "failed-deployment"
	})).Return(nil)

	pm := &provisionManager{
		orchestrator: mockOrch,
		store:        definitionStore,
		monitor:      &system.NoopMonitor{},
		trxContext:   store.NoOpTransactionContext{},
	}

	result, err := pm.Start(ctx, &model.OrchestrationManifest{
		ID:                    "compensation",
		OrchestrationType:     "test-type",
		CompensatedManifestID: "failed-deployment",
	})

	require.NoError(t, err)
	assert.Equal(t, "failed-deployment", result.CompensatedOrchestrationID)
}

func TestProvisionManager_Start_RecordsReplyTo(t *testing.T) {
	definitionStore := memorystore.NewDefinitionStore()
	ctx := context.Background()
	_, _ = definitionStore.StoreOrchestrationDefinition(ctx, createTestOrchestrationDefinition("test-type"))

	mockOrch := mocks.NewMockOrchestrator(t)
	mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "deployment").Return(nil, nil)
	mockOrch.EXPECT().Execute(mock.Anything, mock.MatchedBy(func(orch *api.Orchestration) bool {
		return orch.ReplyTo == "second-manager-response"
	})).Return(nil)

	pm := &provisionManager{
		orchestrator: mockOrch,
		store:        definitionStore,
		monitor:      &system.NoopMonitor{},
		trxContext:   store.NoOpTransactionContext{},
	}

	result, err := pm.Start(ctx, &model.OrchestrationManifest{
		ID:                "deployment",
		OrchestrationType: "test-type",
		ReplyTo:           "second-manager-response",
	})

	require.NoError(t, err)
	assert.Equal(t, "second-manager-response", result.ReplyTo)
}

func TestProvisionManager_Start_RecordsNoResponse(t *testing.T) {
	for _, noResponse := range []bool{true, false} {
		t.Run(strconv.FormatBool(noResponse), func(t *testing.T) {
			definitionStore := memorystore.NewDefinitionStore()
			ctx := context.Background()
			_, _ = definitionStore.StoreOrchestrationDefinition(ctx, createTestOrchestrationDefinition("test-type"))

			mockOrch := mocks.NewMockOrchestrator(t)
			mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, "deployment").Return(nil, nil)
			mockOrch.EXPECT().Execute(mock.Anything, mock.MatchedBy(func(orch *api.Orchestration) bool {
				return orch.NoResponse == noResponse
			})).Return(nil)

			pm := &provisionManager{
				orchestrator: mockOrch,
				store:        definitionStore,
				monitor:      &system.NoopMonitor{},
				trxContext:   store.NoOpTransactionContext{},
			}

			_, err := pm.Start(ctx, &model.OrchestrationManifest{
				ID:                "deployment",
				OrchestrationType: "test-type",
				NoResponse:        noResponse,
			})

			require.NoError(t, err)
		})
	}
}

func TestProvisionManager_Start_RejectsInvalidReplyTo(t *testing.T) {
	for _, replyTo := range []string{"a.b", "*", ">", "with space", "cfm-orchestration"} {
		t.Run(replyTo, func(t *testing.T) {
			pm := &provisionManager{
				orchestrator: mocks.NewMockOrchestrator(t),
				store:        memorystore.NewDefinitionStore(),
				monitor:      &system.NoopMonitor{},
				trxContext:   store.NoOpTransactionContext{},
			}

			_, err := pm.Start(context.Background(), &model.OrchestrationManifest{
				ID:                "deployment",
				OrchestrationType: "test-type",
				ReplyTo:           replyTo,
			})

			var clientErr types.ClientError
			require.ErrorAs(t, err, &clientErr)
			assert.True(t, clientErr.IsClientError())
		})
	}
}

// An ID or a correlation ID that the orchestration index cannot store is rejected before anything is stored
func TestProvisionManager_Start_RejectsIDsThatCannotBeIndexed(t *testing.T) {
	// the key "default.<id>-compensation" of the compensation must fit into the index
	const maxIDLength = api.MaxOrchestrationKeyLength - len("default.") - len("-compensation")

	tests := []struct {
		name          string
		id            string
		correlationID string
		namespace     string
		wantErr       string
	}{
		{name: "ID too long", id: strings.Repeat("a", maxIDLength+1), correlationID: "corr", wantErr: "invalid id: must be at most 234 characters"},
		{name: "ID too long for its namespace", id: strings.Repeat("a", maxIDLength), correlationID: "corr", namespace: "a-longer-namespace", wantErr: "invalid id: must be at most 223 characters"},
		{name: "ID with a dot", id: "deploy.1", correlationID: "corr", wantErr: "invalid id"},
		{name: "ID with a wildcard", id: "deploy-*", correlationID: "corr", wantErr: "invalid id"},
		{name: "correlation ID too long", id: "deployment", correlationID: strings.Repeat("c", model.MaxCorrelationIDLength+1), wantErr: "invalid correlationId"},
		{name: "correlation ID with a NUL character", id: "deployment", correlationID: "corr\x00", wantErr: "invalid correlationId"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// the orchestrator mock fails the test if the orchestration is looked up or executed
			pm := &provisionManager{
				orchestrator: mocks.NewMockOrchestrator(t),
				store:        memorystore.NewDefinitionStore(),
				monitor:      &system.NoopMonitor{},
				trxContext:   store.NoOpTransactionContext{},
			}

			_, err := pm.Start(context.Background(), &model.OrchestrationManifest{
				ID:                tt.id,
				CorrelationID:     tt.correlationID,
				OrchestrationType: "test-type",
				Namespace:         tt.namespace,
			})

			var clientErr types.ClientError
			require.ErrorAs(t, err, &clientErr)
			assert.True(t, clientErr.IsClientError())
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// The longest ID is accepted, and so is the compensation that the Provision Manager starts for it
func TestProvisionManager_Start_AcceptsLongestIDAndItsCompensation(t *testing.T) {
	const maxIDLength = api.MaxOrchestrationKeyLength - len("default.") - len("-compensation")
	id := strings.Repeat("a", maxIDLength)
	compensationID := api.CompensationID(id)

	definitionStore := memorystore.NewDefinitionStore()
	ctx := context.Background()
	_, _ = definitionStore.StoreOrchestrationDefinition(ctx, createTestOrchestrationDefinition("test-type"))

	mockOrch := mocks.NewMockOrchestrator(t)
	mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, id).Return(nil, nil)
	mockOrch.EXPECT().GetOrchestration(mock.Anything, model.DefaultNamespace, compensationID).Return(nil, nil)
	mockOrch.EXPECT().Execute(mock.Anything, mock.AnythingOfType("*api.Orchestration")).Return(nil).Twice()

	pm := &provisionManager{
		orchestrator: mockOrch,
		store:        definitionStore,
		monitor:      &system.NoopMonitor{},
		trxContext:   store.NoOpTransactionContext{},
	}

	_, err := pm.Start(ctx, &model.OrchestrationManifest{ID: id, CorrelationID: "corr", OrchestrationType: "test-type"})
	require.NoError(t, err)

	// a caller cannot use an ID of that length, since CompensatedManifestID is never read from a serialized manifest
	_, err = pm.Start(ctx, &model.OrchestrationManifest{ID: compensationID, CorrelationID: "corr", OrchestrationType: "test-type"})
	require.Error(t, err)

	_, err = pm.Start(ctx, &model.OrchestrationManifest{ID: compensationID, CorrelationID: "corr", OrchestrationType: "test-type", CompensatedManifestID: id})
	require.NoError(t, err)
}

// TestCountOrchestrations_WithEmptyResult tests counting with no matching orchestrations
func TestCountOrchestrations_WithEmptyResult(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	mockEntityStore.On("CountByPredicate", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{})).
		Return(int64(0), nil)

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	count, err := pm.CountOrchestrations(ctx, model.DefaultNamespace, &query.AtomicPredicate{})

	require.NoError(t, err)
	assert.Equal(t, int64(0), count)
	mockEntityStore.AssertExpectations(t)
}

// TestCountOrchestrations_WithResults tests counting multiple matching orchestrations
func TestCountOrchestrations_WithResults(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	predicate := &query.AtomicPredicate{}
	mockEntityStore.On("CountByPredicate", ctx, namespacePredicate(model.DefaultNamespace, predicate)).
		Return(int64(5), nil)

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	count, err := pm.CountOrchestrations(ctx, model.DefaultNamespace, predicate)

	require.NoError(t, err)
	assert.Equal(t, int64(5), count)
	mockEntityStore.AssertExpectations(t)
}

// TestCountOrchestrations_WithStorageError tests handling of storage layer errors
func TestCountOrchestrations_WithStorageError(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	expectedErr := types.ErrNotFound

	mockEntityStore.On("CountByPredicate", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{})).
		Return(int64(0), expectedErr)

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	count, err := pm.CountOrchestrations(ctx, model.DefaultNamespace, &query.AtomicPredicate{})

	require.Error(t, err)
	assert.Equal(t, expectedErr, err)
	assert.Equal(t, int64(0), count)
	mockEntityStore.AssertExpectations(t)
}

// TestQueryOrchestrations_WithEmptyResult tests querying with no matching orchestrations
func TestQueryOrchestrations_WithEmptyResult(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{}), store.PaginationOptions{}).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				// Return empty sequence
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	predicate := &query.AtomicPredicate{}
	options := store.PaginationOptions{}

	var results []api.OrchestrationEntry
	var errs []error

	for entry, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, predicate, options) {
		results = append(results, *entry)
		if err != nil {
			errs = append(errs, err)
		}
	}

	require.Equal(t, 0, len(errs))
	assert.Equal(t, 0, len(results))
	mockEntityStore.AssertExpectations(t)
}

// TestQueryOrchestrations_WithResults tests querying multiple matching orchestrations
func TestQueryOrchestrations_WithResults(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	expectedEntries := []api.OrchestrationEntry{
		{
			ID:                "orch-1",
			CorrelationID:     "corr-1",
			OrchestrationType: "test-type",
		},
		{
			ID:                "orch-2",
			CorrelationID:     "corr-2",
			OrchestrationType: "test-type",
		},
	}

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{}), store.PaginationOptions{}).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				for _, entry := range expectedEntries {
					if !yield(&entry, nil) {
						return
					}
				}
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	predicate := &query.AtomicPredicate{}
	options := store.PaginationOptions{}

	var results []api.OrchestrationEntry

	for entry, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, predicate, options) {
		require.NoError(t, err)
		results = append(results, *entry)
	}

	require.Equal(t, 2, len(results))
	assert.Equal(t, "orch-1", results[0].ID)
	assert.Equal(t, "orch-2", results[1].ID)
	mockEntityStore.AssertExpectations(t)
}

// TestQueryOrchestrations_WithStorageError tests handling of storage layer errors
func TestQueryOrchestrations_WithStorageError(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	expectedErr := types.ErrNotFound

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{}), store.PaginationOptions{}).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				yield(&api.OrchestrationEntry{}, expectedErr)
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	predicate := &query.AtomicPredicate{}
	options := store.PaginationOptions{}

	var errorCount int

	for _, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, predicate, options) {
		if err != nil {
			errorCount++
			require.Equal(t, expectedErr, err)
		}
	}

	require.Equal(t, 1, errorCount)
	mockEntityStore.AssertExpectations(t)
}

// TestQueryOrchestrations_WithPagination tests pagination of results
func TestQueryOrchestrations_WithPagination(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	expectedEntries := []api.OrchestrationEntry{
		{
			ID:                "orch-1",
			CorrelationID:     "corr-1",
			OrchestrationType: "test-type",
		},
		{
			ID:                "orch-2",
			CorrelationID:     "corr-2",
			OrchestrationType: "test-type",
		},
	}

	paginationOptions := store.PaginationOptions{
		Limit:  2,
		Offset: 0,
	}

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{}), paginationOptions).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				for _, entry := range expectedEntries {
					if !yield(&entry, nil) {
						return
					}
				}
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	predicate := &query.AtomicPredicate{}

	var results []api.OrchestrationEntry

	for entry, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, predicate, paginationOptions) {
		require.NoError(t, err)
		results = append(results, *entry)
	}

	require.Equal(t, 2, len(results))
	mockEntityStore.AssertExpectations(t)
}

// TestQueryOrchestrations_ContextCancellation tests early termination via iterator
func TestQueryOrchestrations_ContextCancellation(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	expectedEntries := []api.OrchestrationEntry{
		{
			ID:                "orch-1",
			CorrelationID:     "corr-1",
			OrchestrationType: "test-type",
		},
		{
			ID:                "orch-2",
			CorrelationID:     "corr-2",
			OrchestrationType: "test-type",
		},
		{
			ID:                "orch-3",
			CorrelationID:     "corr-3",
			OrchestrationType: "test-type",
		},
	}

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, &query.AtomicPredicate{}), store.PaginationOptions{}).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				for _, entry := range expectedEntries {
					if !yield(&entry, nil) {
						return
					}
				}
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	predicate := &query.AtomicPredicate{}
	options := store.PaginationOptions{}

	var results []api.OrchestrationEntry
	count := 0

	for entry, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, predicate, options) {
		require.NoError(t, err)
		results = append(results, *entry)
		count++
		// Stop after first iteration
		if count >= 1 {
			break
		}
	}

	require.Equal(t, 1, len(results))
	assert.Equal(t, "orch-1", results[0].ID)
}

// TestQueryOrchestrations_ComplexPredicate tests querying with complex predicates
func TestQueryOrchestrations_ComplexPredicate(t *testing.T) {
	ctx := context.Background()
	mockEntityStore := cmocks.NewMockEntityStore[*api.OrchestrationEntry](t)
	trxContext := store.NoOpTransactionContext{}

	// Create a complex predicate (example: AND of multiple conditions)
	complexPredicate := &query.CompoundPredicate{
		Operator: "AND",
		Predicates: []query.Predicate{
			&query.AtomicPredicate{},
		},
	}

	expectedEntries := []api.OrchestrationEntry{
		{
			ID:                "orch-filtered-1",
			CorrelationID:     "corr-1",
			OrchestrationType: "specific-type",
		},
	}

	mockEntityStore.On("FindByPredicatePaginated", ctx, namespacePredicate(model.DefaultNamespace, complexPredicate), store.PaginationOptions{}).
		Return(func(ctx context.Context, predicate query.Predicate, options store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
			return func(yield func(*api.OrchestrationEntry, error) bool) {
				for _, entry := range expectedEntries {
					if !yield(&entry, nil) {
						return
					}
				}
			}
		})

	pm := &provisionManager{
		store:      nil,
		index:      mockEntityStore,
		trxContext: trxContext,
	}

	var results []api.OrchestrationEntry

	for entry, err := range pm.QueryOrchestrations(ctx, model.DefaultNamespace, complexPredicate, store.PaginationOptions{}) {
		require.NoError(t, err)
		results = append(results, *entry)
	}

	require.Equal(t, 1, len(results))
	assert.Equal(t, "orch-filtered-1", results[0].ID)
	assert.Equal(t, model.OrchestrationType("specific-type"), results[0].OrchestrationType)
	mockEntityStore.AssertExpectations(t)
}

// Helper function to create a test orchestration definition
func createTestOrchestrationDefinition(orchestrationType string) *api.OrchestrationDefinition {
	return &api.OrchestrationDefinition{
		Type: model.OrchestrationType(orchestrationType),
		Activities: []api.Activity{
			{
				ID:   "activity1",
				Type: "test-activity",
			},
		},
	}
}
