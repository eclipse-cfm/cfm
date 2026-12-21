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

// Package definitiontest holds tests that every api.DefinitionStore must pass, so that the stores behave the same way
// when definitions are created through the api.DefinitionManager.
package definitiontest

import (
	"context"
	"errors"
	"testing"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/eclipse-cfm/cfm/pmanager/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Environment is the store under test and the transaction context it works in.
type Environment struct {
	Store      api.DefinitionStore
	TrxContext store.TransactionContext
}

const (
	activityType   = api.ActivityType("test-activity")
	deployType     = model.OrchestrationType("test.deploy")
	disposeType    = model.OrchestrationType("test.dispose")
	missingType    = api.ActivityType("missing-activity")
	firstTemplate  = "template-1"
	secondTemplate = "template-2"
)

// Run runs the tests against the stores that newEnvironment returns. newEnvironment is called once per test and must
// return an empty store.
func Run(t *testing.T, newEnvironment func(t *testing.T) Environment) {
	t.Run("StoreOrchestrationDefinition conflicts with an existing definition", func(t *testing.T) {
		env := newEnvironment(t)
		storeOrchestration := func(description string) error {
			return env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
				_, err := env.Store.StoreOrchestrationDefinition(ctx, orchestrationDefinition(deployType, firstTemplate, description, activityType))
				return err
			})
		}
		require.NoError(t, storeOrchestration("first"))

		err := storeOrchestration("second")

		require.ErrorIs(t, err, types.ErrConflict)
		assert.Equal(t, "first", findOrchestration(t, env, deployType).Description, "an existing definition must not be replaced")
	})

	t.Run("StoreActivityDefinition conflicts with an existing definition", func(t *testing.T) {
		env := newEnvironment(t)
		storeActivity := func(description string) error {
			return env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
				_, err := env.Store.StoreActivityDefinition(ctx, &api.ActivityDefinition{Type: activityType, Description: description})
				return err
			})
		}
		require.NoError(t, storeActivity("first"))

		err := storeActivity("second")

		require.ErrorIs(t, err, types.ErrConflict)
		var found *api.ActivityDefinition
		require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
			var err error
			found, err = env.Store.FindActivityDefinition(ctx, model.DefaultNamespace, activityType)
			return err
		}))
		assert.Equal(t, "first", found.Description, "an existing definition must not be replaced")
	})

	t.Run("CreateActivityDefinition conflicts with an existing definition", func(t *testing.T) {
		env := newEnvironment(t)
		manager := core.NewDefinitionManager(env.TrxContext, env.Store, nil)
		_, err := manager.CreateActivityDefinition(context.Background(), &api.ActivityDefinition{Type: activityType})
		require.NoError(t, err)

		_, err = manager.CreateActivityDefinition(context.Background(), &api.ActivityDefinition{Type: activityType})

		require.ErrorIs(t, err, types.ErrConflict)
	})

	t.Run("CreateOrchestrationDefinitions stores all definitions", func(t *testing.T) {
		env := newEnvironment(t)
		manager := newManagerWithActivity(t, env)

		created, err := manager.CreateOrchestrationDefinitions(context.Background(), template(firstTemplate, "first", activityType))

		require.NoError(t, err)
		assert.Len(t, created, 2)
		assert.True(t, existsOrchestration(t, env, deployType))
		assert.True(t, existsOrchestration(t, env, disposeType))
	})

	t.Run("CreateOrchestrationDefinitions stores nothing if a definition is invalid", func(t *testing.T) {
		env := newEnvironment(t)
		manager := newManagerWithActivity(t, env)
		// the first definition is valid, the second uses an activity type that does not exist
		definitions := []*api.OrchestrationDefinition{
			orchestrationDefinition(deployType, firstTemplate, "first", activityType),
			orchestrationDefinition(disposeType, firstTemplate, "first", missingType),
		}
		definitions[0].CompensationType = disposeType

		_, err := manager.CreateOrchestrationDefinitions(context.Background(), definitions)

		require.Error(t, err)
		assert.True(t, types.IsClientError(err), "a missing activity type is a client error: %v", err)
		assert.False(t, existsOrchestration(t, env, deployType), "no definition of a failed template may be stored")
		assert.False(t, existsOrchestration(t, env, disposeType))
	})

	t.Run("CreateOrchestrationDefinitions conflicts with the definitions of an existing template", func(t *testing.T) {
		env := newEnvironment(t)
		manager := newManagerWithActivity(t, env)
		_, err := manager.CreateOrchestrationDefinitions(context.Background(), template(firstTemplate, "first", activityType))
		require.NoError(t, err)

		_, err = manager.CreateOrchestrationDefinitions(context.Background(), template(firstTemplate, "second", activityType))

		require.ErrorIs(t, err, types.ErrConflict)
		assert.Equal(t, "first", findOrchestration(t, env, deployType).Description, "an existing definition must not be replaced")
		assert.Equal(t, "first", findOrchestration(t, env, disposeType).Description, "an existing definition must not be replaced")
	})

	t.Run("CreateOrchestrationDefinitions stores nothing if one definition exists", func(t *testing.T) {
		env := newEnvironment(t)
		manager := newManagerWithActivity(t, env)
		_, err := manager.CreateOrchestrationDefinitions(context.Background(), []*api.OrchestrationDefinition{
			orchestrationDefinition(disposeType, firstTemplate, "first", activityType),
		})
		require.NoError(t, err)

		// the deploy definition is new, the dispose definition exists
		_, err = manager.CreateOrchestrationDefinitions(context.Background(), template(secondTemplate, "second", activityType))

		require.ErrorIs(t, err, types.ErrConflict)
		assert.False(t, existsOrchestration(t, env, deployType), "no definition of a failed template may be stored")
		assert.Equal(t, firstTemplate, findOrchestration(t, env, disposeType).TemplateRef)
	})
}

func newManagerWithActivity(t *testing.T, env Environment) api.DefinitionManager {
	t.Helper()
	manager := core.NewDefinitionManager(env.TrxContext, env.Store, nil)
	_, err := manager.CreateActivityDefinition(context.Background(), &api.ActivityDefinition{Type: activityType})
	require.NoError(t, err)
	return manager
}

// template returns the definitions of a template whose deploy type is compensated by its dispose type
func template(templateRef string, description string, activity api.ActivityType) []*api.OrchestrationDefinition {
	deploy := orchestrationDefinition(deployType, templateRef, description, activity)
	deploy.CompensationType = disposeType
	return []*api.OrchestrationDefinition{deploy, orchestrationDefinition(disposeType, templateRef, description, activity)}
}

func orchestrationDefinition(
	orchestrationType model.OrchestrationType,
	templateRef string,
	description string,
	activity api.ActivityType) *api.OrchestrationDefinition {
	return &api.OrchestrationDefinition{
		Type:        orchestrationType,
		TemplateRef: templateRef,
		Description: description,
		Active:      true,
		Activities:  []api.Activity{{ID: "a1", Type: activity}},
	}
}

func existsOrchestration(t *testing.T, env Environment, orchestrationType model.OrchestrationType) bool {
	t.Helper()
	var exists bool
	require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
		var err error
		exists, err = env.Store.ExistsOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationType)
		return err
	}))
	return exists
}

func findOrchestration(t *testing.T, env Environment, orchestrationType model.OrchestrationType) *api.OrchestrationDefinition {
	t.Helper()
	var found *api.OrchestrationDefinition
	err := env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
		var err error
		found, err = env.Store.FindOrchestrationDefinition(ctx, model.DefaultNamespace, orchestrationType)
		return err
	})
	if errors.Is(err, types.ErrNotFound) {
		require.Failf(t, "definition not found", "orchestration definition %s", orchestrationType)
	}
	require.NoError(t, err)
	return found
}
