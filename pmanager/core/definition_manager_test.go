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
	"strings"
	"testing"
	"time"

	memorystore2 "github.com/eclipse-cfm/cfm/common/memorystore"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	cstore "github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/eclipse-cfm/cfm/pmanager/memorystore"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testOrchestrationType is an orchestration type without meaning to the engine.
const testOrchestrationType model.OrchestrationType = "test.orchestration"

func TestCreateOrchestrationDefinition_Success(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create required activity definition first
	activityDef := &api.ActivityDefinition{
		Type:         "test-activity",
		Description:  "Test activity",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}
	_, err := store.StoreActivityDefinition(context.Background(), activityDef)
	require.NoError(t, err, "Failed to store activity definition")

	// Create an orchestration definition that references the activity
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("test-orchestration"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      "test-activity",
				DependsOn: []string{},
			},
		},
	}

	result, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.NoError(t, err, "CreateOrchestrationDefinition should succeed")
	assert.NotNil(t, result, "Result should not be nil")
	assert.Equal(t, orchestrationDef.Type, result.Type, "Orchestration type should match")
	assert.Equal(t, orchestrationDef.Active, result.Active, "Active flag should match")
	assert.Equal(t, len(orchestrationDef.Activities), len(result.Activities), "Activities count should match")
}

func TestCreateOrchestrationDefinition_MissingActivityDefinition(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create an orchestration definition that references a non-existent activity
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("test-orchestration"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      "non-existent-activity", // This activity definition doesn't exist
				DependsOn: []string{},
			},
		},
	}

	result, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.Error(t, err, "CreateOrchestrationDefinition should fail when activity definition is missing")
	assert.Nil(t, result, "Result should be nil on error")

	// Verify the error is a client error about the missing activity
	var clientErr types.ClientError
	require.True(t, errors.As(err, &clientErr), "Error should be a ClientError")
	assert.Contains(t, err.Error(), "activity type 'non-existent-activity' not found",
		"Error message should mention the missing activity type")
}

func TestCreateOrchestrationDefinition_MultipleMissingActivityDefinitions(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create one valid activity definition
	activityDef := &api.ActivityDefinition{
		Type:         "valid-activity",
		Description:  "Valid activity",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}
	_, err := store.StoreActivityDefinition(context.Background(), activityDef)
	require.NoError(t, err, "Failed to store valid activity definition")

	// Create orchestration definition with mix of valid and invalid activity references
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("mixed-orchestration"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      "valid-activity", // This exists
				DependsOn: []string{},
			},
			{
				ID:        "activity-2",
				Type:      "missing-activity-1", // This doesn't exist
				DependsOn: []string{"activity-1"},
			},
			{
				ID:        "activity-3",
				Type:      "missing-activity-2", // This also doesn't exist
				DependsOn: []string{"activity-1"},
			},
		},
	}

	result, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.Error(t, err, "CreateOrchestrationDefinition should fail when multiple activity definitions are missing")
	assert.Nil(t, result, "Result should be nil on error")

	// Verify the error mentions both missing activities
	assert.Contains(t, err.Error(), "missing-activity-1", "Error should mention first missing activity")
	assert.Contains(t, err.Error(), "missing-activity-2", "Error should mention second missing activity")
}

func TestCreateOrchestrationDefinition_EmptyActivities(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create an orchestration definition with no activities
	orchestrationDef := &api.OrchestrationDefinition{
		Type:       model.OrchestrationType("empty-orchestration"),
		Active:     true,
		Schema:     map[string]any{"type": "object"},
		Activities: []api.Activity{}, // Empty activities slice
	}

	result, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.Error(t, err, "CreateOrchestrationDefinition should reject empty activities")
	assert.True(t, types.IsClientError(err), "Error should be a ClientError")
	assert.Nil(t, result, "Result should be nil on error")
}

func TestCreateOrchestrationDefinition_InvalidDefinitionRejected(t *testing.T) {
	tests := []struct {
		name       string
		orchType   model.OrchestrationType
		activities []api.Activity
		wantMsg    string
	}{
		{
			name:       "unknown dependency",
			orchType:   testOrchestrationType,
			activities: []api.Activity{{ID: "a", Type: "test-activity", DependsOn: []string{"does-not-exist"}}},
			wantMsg:    "dependency not found: does-not-exist",
		},
		{
			name:     "cycle",
			orchType: testOrchestrationType,
			activities: []api.Activity{
				{ID: "a", Type: "test-activity", DependsOn: []string{"b"}},
				{ID: "b", Type: "test-activity", DependsOn: []string{"a"}},
			},
			wantMsg: "cycle detected",
		},
		{
			name:       "duplicate activity ID",
			orchType:   testOrchestrationType,
			activities: []api.Activity{{ID: "a", Type: "test-activity"}, {ID: "a", Type: "test-activity"}},
			wantMsg:    "duplicate activity ID: a",
		},
		{
			name:       "type too long",
			orchType:   model.OrchestrationType(strings.Repeat("a", 300)),
			activities: []api.Activity{{ID: "a", Type: "test-activity"}},
			wantMsg:    "must be at most 247 characters",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := memorystore.NewDefinitionStore()
			manager := definitionManager{trxContext: cstore.NoOpTransactionContext{}, store: store}
			_, err := store.StoreActivityDefinition(ctx, &api.ActivityDefinition{Type: "test-activity"})
			require.NoError(t, err)

			_, err = manager.CreateOrchestrationDefinition(ctx, &api.OrchestrationDefinition{Type: tt.orchType, Activities: tt.activities})

			require.Error(t, err)
			assert.True(t, types.IsClientError(err))
			assert.Contains(t, err.Error(), tt.wantMsg)
			exists, err := store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, tt.orchType)
			require.NoError(t, err)
			assert.False(t, exists, "an invalid definition must not be stored")
		})
	}
}

func TestCreateOrchestrationDefinition_StoreError(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create and store the orchestration definition first
	orchestrationDef := &api.OrchestrationDefinition{
		Type:       model.OrchestrationType("duplicate-orchestration"),
		Active:     true,
		Schema:     map[string]any{"type": "object"},
		Activities: []api.Activity{{ID: "activity-1", Type: "test-activity"}},
	}

	_, err := store.StoreActivityDefinition(ctx, &api.ActivityDefinition{Type: "test-activity"})
	require.NoError(t, err, "Failed to store activity definition")
	_, err = store.StoreOrchestrationDefinition(context.Background(), orchestrationDef)
	require.NoError(t, err, "First store should succeed")

	// Attempt to store the same orchestration definition again
	result, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.Error(t, err, "CreateOrchestrationDefinition should fail on duplicate")
	assert.Nil(t, result, "Result should be nil on error")

	// Verify the error is a conflict error
	require.True(t, errors.Is(err, types.ErrConflict), "Error should be a ConflictError")
}

func TestCreateActivityDefinition_Success(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	activityDef := &api.ActivityDefinition{
		Type:         "test-activity",
		Description:  "Test activity definition",
		InputSchema:  map[string]any{"type": "object", "properties": map[string]any{"input": map[string]any{"type": "string"}}},
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"output": map[string]any{"type": "string"}}},
	}

	result, err := manager.CreateActivityDefinition(ctx, activityDef)

	require.NoError(t, err, "CreateActivityDefinition should succeed")
	assert.NotNil(t, result, "Result should not be nil")
	assert.Equal(t, activityDef.Type, result.Type, "Activity type should match")
	assert.Equal(t, activityDef.Description, result.Description, "Description should match")
	assert.Equal(t, activityDef.InputSchema, result.InputSchema, "InputSchema should match")
	assert.Equal(t, activityDef.OutputSchema, result.OutputSchema, "OutputSchema should match")
}

func TestCreateActivityDefinition_Duplicate(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	activityDef := &api.ActivityDefinition{
		Type:         "duplicate-activity",
		Description:  "Test activity definition",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}

	_, err := store.StoreActivityDefinition(context.Background(), activityDef)
	require.NoError(t, err, "First store should succeed")

	// Try to create the same activity definition again
	result, err := manager.CreateActivityDefinition(ctx, activityDef)

	require.Error(t, err, "CreateActivityDefinition should fail on duplicate")
	assert.Nil(t, result, "Result should be nil on error")

	require.True(t, errors.Is(err, types.ErrConflict), "Error should be a ConflictError")
}

func TestIntegration_CompleteWorkflow(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create activity definitions first
	activityDef1 := &api.ActivityDefinition{
		Type:         "prepare",
		Description:  "Prepare resources",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}

	activityDef2 := &api.ActivityDefinition{
		Type:         "deploy",
		Description:  "Send application",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}

	result1, err := manager.CreateActivityDefinition(ctx, activityDef1)
	require.NoError(t, err, "Should create first activity definition")
	assert.Equal(t, activityDef1.Type, result1.Type, "First activity type should match")

	result2, err := manager.CreateActivityDefinition(ctx, activityDef2)
	require.NoError(t, err, "Should create second activity definition")
	assert.Equal(t, activityDef2.Type, result2.Type, "Second activity type should match")

	// Create an orchestration definition that uses both activities
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("full-orchestration"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "prepare-step",
				Type:      "prepare",
				DependsOn: []string{},
			},
			{
				ID:        "orchestration-step",
				Type:      "deploy",
				DependsOn: []string{"prepare-step"},
			},
		},
	}

	result3, err := manager.CreateOrchestrationDefinition(ctx, orchestrationDef)

	require.NoError(t, err, "Should create orchestration definition")
	assert.NotNil(t, result3, "Result should not be nil")
	assert.Equal(t, orchestrationDef.Type, result3.Type, "Orchestration type should match")
	assert.Equal(t, 2, len(result3.Activities), "Should have 2 activities")

	// Verify the activities are correctly referenced
	activityTypes := make(map[api.ActivityType]bool)
	for _, activity := range result3.Activities {
		activityTypes[activity.Type] = true
	}
	assert.True(t, activityTypes["prepare"], "Should contain prepare activity")
	assert.True(t, activityTypes["deploy"], "Should contain deploy activity")

	// Verify stored definitions can be retrieved
	retrievedOrchestration, err := store.FindOrchestrationDefinition(context.Background(), model.DefaultNamespace, orchestrationDef.Type)
	require.NoError(t, err, "Should retrieve orchestration definition")
	assert.Equal(t, orchestrationDef.Type, retrievedOrchestration.Type, "Retrieved deployment type should match")

	retrievedActivity1, err := store.FindActivityDefinition(ctx, model.DefaultNamespace, "prepare")
	require.NoError(t, err, "Should retrieve first activity definition")
	assert.Equal(t, api.ActivityType("prepare"), retrievedActivity1.Type, "Retrieved activity type should match")

	retrievedActivity2, err := store.FindActivityDefinition(ctx, model.DefaultNamespace, "deploy")
	require.NoError(t, err, "Should retrieve second activity definition")
	assert.Equal(t, api.ActivityType("deploy"), retrievedActivity2.Type, "Retrieved activity type should match")
}

func TestDeleteOrchestrationDefinition_Success(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext:         cstore.NoOpTransactionContext{},
		store:              store,
		orchestrationStore: memorystore2.NewInMemoryEntityStore[*api.OrchestrationEntry](),
	}

	orchestrationDef := &api.OrchestrationDefinition{
		Type:        model.OrchestrationType("test-orchestration-to-delete"),
		Description: "Orchestration to be deleted",
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "test-template-ref",
	}

	ctx := context.Background()

	_, err := store.StoreOrchestrationDefinition(ctx, orchestrationDef)
	require.NoError(t, err, "Failed to store orchestration definition")

	err = manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationDef.TemplateRef)

	require.NoError(t, err, "DeleteOrchestrationDefinition should succeed")

	exists, err := store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationDef.Type)
	require.NoError(t, err, "Failed to check existence")
	assert.False(t, exists, "Orchestration definition should no longer exist")
}

func TestDeleteOrchestrationDefinition_NotFound(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}

	ctx := context.Background()
	err := manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, "non-existent-ref")

	require.Error(t, err, "DeleteOrchestrationDefinition should fail for non-existent orchestration")
	assert.True(t, errors.Is(err, types.ErrNotFound), "Error should be ErrNotFound")
}

func TestDeleteOrchestrationDefinition_ExistsCheckError(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.simulateError("findByPredicate")
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      mockStore,
	}

	ctx := context.Background()
	err := manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, "test-template-id")

	require.Error(t, err, "DeleteOrchestrationDefinition should fail when exists check errors")
	assert.True(t, types.IsRecoverable(err), "Error should be a RecoverableError")
	assert.Contains(t, err.Error(), "failed to check orchestration definition for template-ref",
		"Error message should indicate existence check failure")
}

func TestDeleteOrchestrationDefinition_DeleteError(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.setOrchestrationDefinition(api.OrchestrationDefinition{})
	mockStore.simulateError("deleteOrchestration")
	manager := definitionManager{
		trxContext:         cstore.NoOpTransactionContext{},
		store:              mockStore,
		orchestrationStore: memorystore2.NewInMemoryEntityStore[*api.OrchestrationEntry](),
	}

	ctx := context.Background()
	err := manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, "test-template-id")

	require.Error(t, err, "DeleteOrchestrationDefinition should fail when delete errors")
	assert.True(t, types.IsRecoverable(err), "Error should be a RecoverableError")
	assert.Contains(t, err.Error(), "failed to delete orchestration definition for template-ref",
		"Error message should indicate deletion failure")
}

func TestDeleteOrchestrationDefinition_DeleteReturnsFalse(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.setOrchestrationDefinition(api.OrchestrationDefinition{})
	mockStore.setDeleteOrchestrationDefinitionReturned(false)
	manager := definitionManager{
		trxContext:         cstore.NoOpTransactionContext{},
		store:              mockStore,
		orchestrationStore: memorystore2.NewInMemoryEntityStore[*api.OrchestrationEntry](),
	}

	ctx := context.Background()
	err := manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, "test-template-id")

	require.Error(t, err, "DeleteOrchestrationDefinition should fail when delete returns false")
	assert.True(t, types.IsClientError(err), "Error should be a ClientError")
	assert.Contains(t, err.Error(), "unable to delete orchestration definition template-ref",
		"Error message should indicate deletion failed")
}

func TestDeleteOrchestrationDefinition_Multiple(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext:         cstore.NoOpTransactionContext{},
		store:              store,
		orchestrationStore: memorystore2.NewInMemoryEntityStore[*api.OrchestrationEntry](),
	}

	ctx := context.Background()

	// Create multiple orchestration definitions
	orchestration1 := &api.OrchestrationDefinition{
		Namespace:   model.DefaultNamespace,
		Type:        model.OrchestrationType("orchestration-1"),
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "template-1",
	}
	orchestration2 := &api.OrchestrationDefinition{
		Namespace:   model.DefaultNamespace,
		Type:        model.OrchestrationType("orchestration-2"),
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "template-2",
	}
	orchestration3 := &api.OrchestrationDefinition{
		Type:        model.OrchestrationType("orchestration-3"),
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "template-3",
	}

	_, err := store.StoreOrchestrationDefinition(ctx, orchestration1)
	require.NoError(t, err)
	_, err = store.StoreOrchestrationDefinition(ctx, orchestration2)
	require.NoError(t, err)
	_, err = store.StoreOrchestrationDefinition(ctx, orchestration3)
	require.NoError(t, err)

	// Delete first one
	err = manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration1.TemplateRef)
	require.NoError(t, err, "First deletion should succeed")

	exists, err := store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration1.Type)
	require.NoError(t, err)
	assert.False(t, exists, "First orchestration should be deleted")

	// Verify others still exist
	exists, err = store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration2.Type)
	require.NoError(t, err)
	assert.True(t, exists, "Second orchestration should still exist")

	exists, err = store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration3.Type)
	require.NoError(t, err)
	assert.True(t, exists, "Third orchestration should still exist")

	// Delete second one
	err = manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration2.TemplateRef)
	require.NoError(t, err, "Second deletion should succeed")

	exists, err = store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration2.Type)
	require.NoError(t, err)
	assert.False(t, exists, "Second orchestration should be deleted")

	// Verify third still exists
	exists, err = store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestration3.Type)
	require.NoError(t, err)
	assert.True(t, exists, "Third orchestration should still exist")
}

func TestDeleteOrchestrationDefinition_WithOrchestrations(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	orchestrationIndex := memorystore2.NewInMemoryEntityStore[*api.OrchestrationEntry]()
	manager := definitionManager{
		trxContext:         cstore.NoOpTransactionContext{},
		store:              store,
		orchestrationStore: orchestrationIndex,
	}

	orchestrationDef := &api.OrchestrationDefinition{
		Type:        model.OrchestrationType("test-orchestration-to-delete"),
		Description: "Orchestration to be deleted",
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "test-template-ref",
	}

	ctx := t.Context()

	orchestrationDef, err := store.StoreOrchestrationDefinition(ctx, orchestrationDef)
	require.NoError(t, err, "Failed to store orchestration definition")

	_, err = orchestrationIndex.Create(ctx, &api.OrchestrationEntry{
		ID:                uuid.NewString(),
		Version:           0,
		CorrelationID:     "test-correlationId",
		State:             0,
		StateTimestamp:    time.Time{},
		CreatedTimestamp:  time.Time{},
		OrchestrationType: testOrchestrationType,
		Namespace:         model.DefaultNamespace,
		DefinitionID:      orchestrationDef.Type.String(),
	})
	require.NoError(t, err, "Failed to create orchestration entry")

	err = manager.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationDef.TemplateRef)
	require.Error(t, err, "Failed to delete orchestration definition")

}

func TestQueryOrchestrationDefinitions(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := t.Context()
	orchestration1 := &api.OrchestrationDefinition{
		Namespace:   model.DefaultNamespace,
		Type:        model.OrchestrationType("orchestration-1"),
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "template-1",
	}
	orchestration2 := &api.OrchestrationDefinition{
		Namespace:   model.DefaultNamespace,
		Type:        model.OrchestrationType("orchestration-2"),
		Active:      true,
		Schema:      map[string]any{"type": "object"},
		Activities:  []api.Activity{},
		TemplateRef: "template-1",
	}
	_, err := store.StoreOrchestrationDefinition(ctx, orchestration1)
	require.NoError(t, err)
	_, err = store.StoreOrchestrationDefinition(ctx, orchestration2)
	require.NoError(t, err)

	predicate := query.Contains("TemplateRef", "template")
	definitions, err := manager.QueryOrchestrationDefinitions(ctx, model.DefaultNamespace, predicate)
	require.NoError(t, err)

	assert.Len(t, definitions, 2)
	assert.ElementsMatch(t, definitions, []api.OrchestrationDefinition{*orchestration1, *orchestration2})
}

func TestDeleteActivityDefinition_Success(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}

	activityDef := &api.ActivityDefinition{
		Type:         "test-activity-to-delete",
		Description:  "Activity to be deleted",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}

	ctx := context.Background()

	_, err := store.StoreActivityDefinition(ctx, activityDef)
	require.NoError(t, err, "Failed to store activity definition")

	err = manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)

	require.NoError(t, err, "DeleteActivityDefinition should succeed")

	exists, err := store.ExistsActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)
	require.NoError(t, err, "Failed to check existence")
	assert.False(t, exists, "Activity definition should no longer exist")
}

func TestDeleteActivityDefinition_NotFound(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}

	ctx := context.Background()
	err := manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, "non-existent-activity")

	require.Error(t, err, "DeleteActivityDefinition should fail for non-existent activity")
	assert.True(t, errors.Is(err, types.ErrNotFound), "Error should be ErrNotFound")
}

func TestDeleteActivityDefinition_ReferencedByOrchestration(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}

	// Create an activity definition
	activityDef := &api.ActivityDefinition{
		Type:         "referenced-activity",
		Description:  "Activity referenced by orchestration",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}

	ctx := context.Background()
	_, err := store.StoreActivityDefinition(ctx, activityDef)

	require.NoError(t, err, "Failed to store activity definition")

	// Create an orchestration definition that references the activity
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("test-orchestration-with-ref"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      activityDef.Type,
				DependsOn: []string{},
			},
		},
	}
	_, err = store.StoreOrchestrationDefinition(ctx, orchestrationDef)
	require.NoError(t, err, "Failed to store orchestration definition")

	err = manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)

	// Then: Should fail with a client error indicating it's referenced
	require.Error(t, err, "DeleteActivityDefinition should fail when activity is referenced")
	assert.True(t, types.IsClientError(err), "Error should be a ClientError")
	assert.Contains(t, err.Error(), "referenced by an orchestration definition",
		"Error message should indicate the activity is referenced")
	assert.Contains(t, err.Error(), activityDef.Type,
		"Error message should contain the activity type")

	// Verify the activity definition still exists
	exists, err := store.ExistsActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)
	require.NoError(t, err, "Failed to check existence")
	assert.True(t, exists, "Activity definition should still exist after failed deletion")
}

func TestDeleteActivityDefinition_ExistsCheckError(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.simulateError("existsActivity")
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      mockStore,
	}

	ctx := context.Background()
	err := manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, "test-activity")

	require.Error(t, err, "DeleteActivityDefinition should fail when exists check errors")
	assert.True(t, types.IsRecoverable(err), "Error should be a RecoverableError")
	assert.Contains(t, err.Error(), "failed to check activity definition for type",
		"Error message should indicate existence check failure")
}

func TestDeleteActivityDefinition_ReferenceCheckError(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.setActivityExists(true)
	mockStore.simulateError("referenced")
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      mockStore,
	}

	ctx := context.Background()
	err := manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, "test-activity")

	// Then: Should return a recoverable error
	require.Error(t, err, "DeleteActivityDefinition should fail when reference check errors")
	assert.True(t, types.IsRecoverable(err), "Error should be a RecoverableError")
	assert.Contains(t, err.Error(), "failed to check activity definition references for type",
		"Error message should indicate reference check failure")
}

func TestDeleteActivityDefinition_DeleteError(t *testing.T) {

	mockStore := newMockDefinitionStore()
	mockStore.setActivityExists(true)
	mockStore.simulateError("deleteActivity")
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      mockStore,
	}

	ctx := context.Background()
	err := manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, "test-activity")

	require.Error(t, err, "DeleteActivityDefinition should fail when delete errors")
	assert.True(t, types.IsRecoverable(err), "Error should be a RecoverableError")
	assert.Contains(t, err.Error(), "failed to check activity definition references for type",
		"Error message should mention the operation that failed")
}

func TestDeleteActivityDefinition_DeleteReturnsFalse(t *testing.T) {
	mockStore := newMockDefinitionStore()
	mockStore.setActivityExists(true)
	mockStore.setDeleteActivityDefinitionReturned(false)
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      mockStore,
	}

	ctx := context.Background()
	err := manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, "test-activity")

	require.Error(t, err, "DeleteActivityDefinition should fail when delete returns false")
	assert.True(t, types.IsClientError(err), "Error should be a ClientError")
	assert.Contains(t, err.Error(), "unable to delete activity definition type",
		"Error message should indicate deletion failed")
}

func TestDeleteActivityDefinition_MultipleReferences(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}

	ctx := context.Background()

	// Create an activity definition
	activityDef := &api.ActivityDefinition{
		Type:         "shared-activity",
		Description:  "Activity used by multiple orchestrations",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}
	_, err := store.StoreActivityDefinition(ctx, activityDef)
	require.NoError(t, err, "Failed to store activity definition")

	// Create first orchestration that references the activity
	orchestrationDef1 := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("orchestration-1"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      activityDef.Type,
				DependsOn: []string{},
			},
		},
	}
	_, err = store.StoreOrchestrationDefinition(ctx, orchestrationDef1)
	require.NoError(t, err, "Failed to store first orchestration")

	// Create second orchestration that also references the activity
	orchestrationDef2 := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("orchestration-2"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-2",
				Type:      activityDef.Type,
				DependsOn: []string{},
			},
		},
	}
	_, err = store.StoreOrchestrationDefinition(ctx, orchestrationDef2)
	require.NoError(t, err, "Failed to store second orchestration")

	err = manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)

	require.Error(t, err, "DeleteActivityDefinition should fail when activity is referenced")
	assert.True(t, types.IsClientError(err), "Error should be a ClientError")
	assert.Contains(t, err.Error(), "referenced by an orchestration definition",
		"Error message should indicate it's referenced")
}

func TestDeleteActivityDefinition_AfterOrchestrationDeletion(t *testing.T) {

	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	// Create an activity definition
	activityDef := &api.ActivityDefinition{
		Type:         "deletable-activity",
		Description:  "Activity that can be deleted",
		InputSchema:  map[string]any{"type": "object"},
		OutputSchema: map[string]any{"type": "object"},
	}
	_, err := store.StoreActivityDefinition(ctx, activityDef)
	require.NoError(t, err, "Failed to store activity definition")

	// Create an orchestration that references the activity
	orchestrationDef := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("temp-orchestration"),
		Active: true,
		Schema: map[string]any{"type": "object"},
		Activities: []api.Activity{
			{
				ID:        "activity-1",
				Type:      activityDef.Type,
				DependsOn: []string{},
			},
		},
	}
	_, err = store.StoreOrchestrationDefinition(ctx, orchestrationDef)
	require.NoError(t, err, "Failed to store orchestration")

	// First deletion attempt should fail
	err = manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)
	require.Error(t, err, "First deletion should fail because activity is referenced")

	// Delete the orchestration definition
	deleted, err := store.DeleteOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationDef.Type)
	require.NoError(t, err, "Failed to delete orchestration")
	assert.True(t, deleted, "Orchestration should be deleted")

	err = manager.DeleteActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)

	require.NoError(t, err, "DeleteActivityDefinition should succeed after orchestration is deleted")

	exists, err := store.ExistsActivityDefinition(ctx, model.DefaultNamespace, activityDef.Type)
	require.NoError(t, err, "Failed to check existence")
	assert.False(t, exists, "Activity definition should no longer exist")
}

func TestValidateActivitySchema_Success(t *testing.T) {
	activities := []api.Activity{
		{
			ID:        "activity-a",
			Type:      "type-a",
			DependsOn: []string{},
		},
		{
			ID:        "activity-b",
			Type:      "type-b",
			DependsOn: []string{"activity-a"},
		},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			Type: "type-a",
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			Type: "type-b",
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
				"required": []any{"field-a"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.NoError(t, err)
}

func TestValidateActivitySchema_MissingRequiredField(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
				"required": []any{"field-a"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "Missing required field-a")
	assert.Contains(t, err.Error(), "required input field field-a")
}
func TestValidateActivitySchema_DuplicatedFields(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{}},
		{ID: "activity-c", Type: "type-c", DependsOn: []string{"activity-a", "activity-b"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
			},
		},
		"type-c": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "Field defined by multiple output schemas")
	assert.Contains(t, err.Error(), "field field-1 is duplicated in multiple dependent activities")
}

func TestValidateActivitySchema_IncompatibleRequiredFieldTypes(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "array"},
				},
				"required": []any{"field-a"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "Type missmatch in Required Output and Input Field")
	assert.Contains(t, err.Error(), "type of input field field-a differs from the orchestration schema or dependent activities output")
}

func TestValidateActivitySchema_IncompatibleOptionalFieldTypes(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "array"},
				},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "Type missmatch in Optional Output and Input Field")
	assert.Contains(t, err.Error(), "type of input field field-a differs from the orchestration schema or dependent activities output")
}

func TestValidateActivitySchema_NonObjectFieldSchema(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": "string",
				},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": 1,
				},
			},
		},
	}
	require.NotPanics(t, func() {
		err := validateActivitySchema(nil, activities, activityDefinitions)
		require.NoError(t, err, "field schemas that are not objects carry no type to compare")
	})
}

func TestValidateActivitySchema_OptionalFieldMissing(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-a": map[string]any{"type": "string"},
				},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.NoError(t, err, "Validation should succeed")
}

func TestValidateActivitySchema_TransitiveDependency(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{}},
		{ID: "activity-c", Type: "type-c", DependsOn: []string{"activity-a", "activity-b"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-2": map[string]any{"type": "string"},
				},
			},
		},
		"type-c": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
					"field-2": map[string]any{"type": "string"},
				},
				"required": []any{"field-1", "field-2"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.NoError(t, err, "Validation should succeed")
}

func TestValidateActivitySchema_TransitiveDependencyNotDeclared(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{}},
		{ID: "activity-c", Type: "type-c", DependsOn: []string{"activity-b"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
			},
		},
		"type-b": {
			OutputSchema: map[string]any{
				"properties": map[string]any{
					"field-2": map[string]any{"type": "string"},
				},
			},
		},
		"type-c": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
					"field-2": map[string]any{"type": "string"},
				},
				"required": []any{"field-1", "field-2"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "Transitive dependency not declared")
	assert.Contains(t, err.Error(), "required input field field-1 is not provided by the orchestration schema or by dependent activities")
}

func TestValidateActivitySchema_RequiredFieldsButNoDependencies(t *testing.T) {
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a", DependsOn: []string{}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
				},
				"required": []any{"field-1"},
			},
		},
	}
	err := validateActivitySchema(nil, activities, activityDefinitions)
	require.Error(t, err, "No dependency declared but additional fields in InputSchema required")
	assert.Contains(t, err.Error(), "required input field field-1 is not provided by the orchestration schema or by dependent activities")
}

func TestCreateOrchestrationDefinition_ArbitraryTypeMissingInputRejected(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	_, err := store.StoreActivityDefinition(ctx, &api.ActivityDefinition{
		Type: "needs-input",
		InputSchema: map[string]any{
			"properties": map[string]any{"cluster.id": map[string]any{"type": "string"}},
			"required":   []any{"cluster.id"},
		},
	})
	require.NoError(t, err)

	definition := &api.OrchestrationDefinition{
		Type:       model.OrchestrationType("example.cluster.provision"),
		Active:     true,
		Schema:     map[string]any{"type": "object"},
		Activities: []api.Activity{{ID: "activity-1", Type: "needs-input"}},
	}

	_, err = manager.CreateOrchestrationDefinition(ctx, definition)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "required input field cluster.id is not provided by the orchestration schema or by dependent activities")
	exists, err := store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, definition.Type)
	require.NoError(t, err)
	assert.False(t, exists, "a definition that fails validation must not be stored")
}

func TestCreateOrchestrationDefinition_ArbitraryTypeInputFromSchemaAccepted(t *testing.T) {
	store := memorystore.NewDefinitionStore()
	manager := definitionManager{
		trxContext: cstore.NoOpTransactionContext{},
		store:      store,
	}
	ctx := context.Background()

	_, err := store.StoreActivityDefinition(ctx, &api.ActivityDefinition{
		Type: "needs-input",
		InputSchema: map[string]any{
			"properties": map[string]any{"cluster.id": map[string]any{"type": "string"}},
			"required":   []any{"cluster.id"},
		},
	})
	require.NoError(t, err)

	definition := &api.OrchestrationDefinition{
		Type:   model.OrchestrationType("example.cluster.provision"),
		Active: true,
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"cluster.id": map[string]any{"type": "string"}},
		},
		Activities: []api.Activity{{ID: "activity-1", Type: "needs-input"}},
	}

	result, err := manager.CreateOrchestrationDefinition(ctx, definition)

	require.NoError(t, err)
	assert.Equal(t, definition.Type, result.Type)
}

func TestValidateActivitySchema_InputFromSchema(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
	}
	activities := []api.Activity{{ID: "activity-a", Type: "type-a"}}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			InputSchema: map[string]any{
				"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
				"required":   []any{"field-1"},
			},
		},
	}
	require.NoError(t, validateActivitySchema(schema, activities, activityDefinitions))
}

func TestValidateActivitySchema_InputFromSchemaAndDependency(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
	}
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a"},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{"field-2": map[string]any{"type": "string"}},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"field-1": map[string]any{"type": "string"},
					"field-2": map[string]any{"type": "string"},
				},
				"required": []any{"field-1", "field-2"},
			},
		},
	}
	require.NoError(t, validateActivitySchema(schema, activities, activityDefinitions))
}

func TestValidateActivitySchema_SchemaTypeMismatch(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"field-1": map[string]any{"type": "array"}},
	}
	activities := []api.Activity{{ID: "activity-a", Type: "type-a"}}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			InputSchema: map[string]any{
				"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
			},
		},
	}
	err := validateActivitySchema(schema, activities, activityDefinitions)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "type of input field field-1 differs from the orchestration schema or dependent activities output")
}

func TestValidateActivitySchema_SchemaFieldAlsoOutputByDependency(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
	}
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a"},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			OutputSchema: map[string]any{
				"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
			},
		},
		"type-b": {},
	}
	err := validateActivitySchema(schema, activities, activityDefinitions)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "field field-1 is provided by both the orchestration schema and dependent activity activity-a")
}

func TestValidateActivitySchema_SchemaWithoutProperties(t *testing.T) {
	activities := []api.Activity{{ID: "activity-a", Type: "type-a"}}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			InputSchema: map[string]any{
				"properties": map[string]any{"field-1": map[string]any{"type": "string"}},
				"required":   []any{"field-1"},
			},
		},
	}
	for name, schema := range map[string]map[string]any{
		"nil schema":           nil,
		"no properties":        {"type": "object"},
		"malformed properties": {"properties": "not-an-object"},
	} {
		t.Run(name, func(t *testing.T) {
			require.NotPanics(t, func() {
				err := validateActivitySchema(schema, activities, activityDefinitions)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "required input field field-1")
			})
		})
	}
}

// TestValidateActivitySchema_FieldsDeclaredInSchema covers templates whose payload carries fields that no activity
// produces, such as the participant identifier, VPA data, and credential data of the dataspace deploy templates: they
// are provided because the template schema declares them, not because the engine knows about them.
func TestValidateActivitySchema_FieldsDeclaredInSchema(t *testing.T) {
	templateSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"payload.id":          map[string]any{"type": "string"},
			"payload.data":        map[string]any{"type": "array"},
			"payload.credentials": map[string]any{"type": "array"},
		},
	}
	activities := []api.Activity{
		{ID: "activity-a", Type: "type-a"},
		{ID: "activity-b", Type: "type-b", DependsOn: []string{"activity-a"}},
	}
	activityDefinitions := map[api.ActivityType]*api.ActivityDefinition{
		"type-a": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"payload.id":   map[string]any{"type": "string"},
					"payload.data": map[string]any{"type": "array"},
				},
				"required": []any{"payload.id", "payload.data"},
			},
			OutputSchema: map[string]any{
				"properties": map[string]any{"field-a": map[string]any{"type": "string"}},
			},
		},
		"type-b": {
			InputSchema: map[string]any{
				"properties": map[string]any{
					"payload.credentials": map[string]any{"type": "array"},
					"field-a":             map[string]any{"type": "string"},
				},
				"required": []any{"payload.credentials", "field-a"},
			},
		},
	}

	require.NoError(t, validateActivitySchema(templateSchema, activities, activityDefinitions))

	err := validateActivitySchema(map[string]any{"type": "object"}, activities, activityDefinitions)
	require.Error(t, err, "without the schema declaration the payload fields are not provided")
	assert.Contains(t, err.Error(), "required input field payload.id")
}

// Helper mock store for testing error scenarios
type mockDefinitionStore struct {
	simulatedErrors map[string]error
	state           map[string]any
}

func newMockDefinitionStore() *mockDefinitionStore {
	return &mockDefinitionStore{
		simulatedErrors: make(map[string]error),
		state:           make(map[string]any),
	}
}

// simulateError sets an error condition for a given operation
func (m *mockDefinitionStore) simulateError(operation string) {
	m.simulatedErrors[operation] = errors.New("simulated error for " + operation)
}

// setDeleteOrchestrationDefinitionReturned sets whether delete returns true
func (m *mockDefinitionStore) setDeleteOrchestrationDefinitionReturned(returned bool) {
	m.state["deleteOrchestrationReturned"] = returned
}

// setOrchestrationExists sets whether the orchestration exists
func (m *mockDefinitionStore) setOrchestrationExists(exists bool) {
	m.state["orchestrationExists"] = exists
}

func (m *mockDefinitionStore) setOrchestrationDefinition(definition api.OrchestrationDefinition) {
	m.state["orchestrationDefinition"] = definition
}

func (m *mockDefinitionStore) ExistsOrchestrationDefinition(context.Context, string, model.OrchestrationType) (bool, error) {
	if err, exists := m.simulatedErrors["existsOrchestration"]; exists {
		return false, err
	}
	return m.state["orchestrationExists"].(bool), nil
}

func (m *mockDefinitionStore) DeleteOrchestrationDefinition(context.Context, string, model.OrchestrationType) (bool, error) {
	if err, exists := m.simulatedErrors["deleteOrchestration"]; exists {
		return false, err
	}
	return m.state["deleteOrchestrationReturned"].(bool), nil
}

// setActivityExists sets whether the activity exists
func (m *mockDefinitionStore) setActivityExists(exists bool) {
	m.state["activityExists"] = exists
}

// setDeleteActivityDefinitionReturned sets whether delete returns true
func (m *mockDefinitionStore) setDeleteActivityDefinitionReturned(returned bool) {
	m.state["deleteActivityReturned"] = returned
}

func (m *mockDefinitionStore) FindOrchestrationDefinition(context.Context, string, model.OrchestrationType) (*api.OrchestrationDefinition, error) {
	return nil, types.ErrNotFound
}

func (m *mockDefinitionStore) FindOrchestrationDefinitionsByPredicate(context.Context, string, query.Predicate) iter.Seq2[api.OrchestrationDefinition, error] {
	if err, exists := m.simulatedErrors["findByPredicate"]; exists {
		// return an iterator that yields an error
		return func(yield func(api.OrchestrationDefinition, error) bool) {
			yield(api.OrchestrationDefinition{}, err)
		}
	}
	// return an iterator that yields a result
	return func(yield func(api.OrchestrationDefinition, error) bool) {
		yield(m.state["orchestrationDefinition"].(api.OrchestrationDefinition), nil)
	}
}

func (m *mockDefinitionStore) FindActivityDefinition(context.Context, string, api.ActivityType) (*api.ActivityDefinition, error) {
	return nil, types.ErrNotFound
}

func (m *mockDefinitionStore) FindActivityDefinitionsByPredicate(context.Context, string, query.Predicate) iter.Seq2[api.ActivityDefinition, error] {
	return nil
}

func (m *mockDefinitionStore) ExistsActivityDefinition(context.Context, string, api.ActivityType) (bool, error) {
	if err, exists := m.simulatedErrors["existsActivity"]; exists {
		return false, err
	}
	return m.state["activityExists"].(bool), nil
}

func (m *mockDefinitionStore) StoreOrchestrationDefinition(
	_ context.Context,
	definition *api.OrchestrationDefinition) (*api.OrchestrationDefinition, error) {
	return definition, nil
}

func (m *mockDefinitionStore) StoreActivityDefinition(
	_ context.Context,
	definition *api.ActivityDefinition) (*api.ActivityDefinition, error) {
	return definition, nil
}

func (m *mockDefinitionStore) ActivityDefinitionReferences(ctx context.Context, _ string, activityType api.ActivityType) ([]string, error) {
	if err, exists := m.simulatedErrors["referenced"]; exists {
		return nil, err
	}
	return []string{}, nil
}

func (m *mockDefinitionStore) DeleteActivityDefinition(context.Context, string, api.ActivityType) (bool, error) {
	if err, exists := m.simulatedErrors["deleteActivity"]; exists {
		return false, err
	}
	return m.state["deleteActivityReturned"].(bool), nil
}

func (m *mockDefinitionStore) ListOrchestrationDefinitions(context.Context, string) ([]api.OrchestrationDefinition, error) {
	return nil, nil
}

func (m *mockDefinitionStore) ListActivityDefinitions(context.Context, string) ([]api.ActivityDefinition, error) {
	return nil, nil
}
