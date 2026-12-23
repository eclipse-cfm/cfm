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

// Package orchestrationtest holds tests that every store of api.OrchestrationEntry must pass, so that the query endpoint
// returns the same orchestrations no matter which store the server uses.
package orchestrationtest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Environment is the store under test and the transaction context it works in.
type Environment struct {
	Store      store.EntityStore[*api.OrchestrationEntry]
	TrxContext store.TransactionContext
}

// RunQueryTests runs the tests against the store that newEnvironment returns, which must be empty.
func RunQueryTests(t *testing.T, newEnvironment func(t *testing.T) Environment) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	entries := []*api.OrchestrationEntry{
		{
			ID: "o1", Namespace: "team-a", CorrelationID: "corr-1", DefinitionID: "deploy", OrchestrationType: "deploy",
			State: api.OrchestrationStateCompleted, CreatedTimestamp: created, StateTimestamp: created.AddDate(0, 0, 1),
		},
		{
			ID: "o2", Namespace: "team-a", CorrelationID: "corr-2", DefinitionID: "dispose", OrchestrationType: "dispose",
			State: api.OrchestrationStateCompleted, CreatedTimestamp: created, StateTimestamp: created.AddDate(0, 0, 1),
		},
		{
			ID: "o3", Namespace: "team-b", CorrelationID: "other", DefinitionID: "deploy", OrchestrationType: "deploy",
			State: api.OrchestrationStateErrored, CreatedTimestamp: created.AddDate(1, 0, 0), StateTimestamp: created.AddDate(1, 0, 1),
		},
	}
	tests := []struct {
		predicate string
		want      []string
	}{
		{"state = 2 OR state = 3 AND orchestrationType = 'dispose'", []string{"o1", "o2"}},
		{"(state = 2 OR state = 3) AND orchestrationType = 'deploy'", []string{"o1", "o3"}},

		// every field that the API returns, by its JSON name
		{"id = 'o1'", []string{"o1"}},
		{"namespace = 'team-b'", []string{"o3"}},
		{"correlationId = 'corr-2'", []string{"o2"}},
		{"definitionId = 'deploy'", []string{"o1", "o3"}},
		{"orchestrationType = 'dispose'", []string{"o2"}},
		{"state = 3", []string{"o3"}},
		{"createdTimestamp > '2026-06-01'", []string{"o3"}},
		{"stateTimestamp < '2026-06-01'", []string{"o1", "o2"}},

		// the names of the Go fields, and any other case
		{"ID = 'o1'", []string{"o1"}},
		{"CorrelationID = 'corr-2'", []string{"o2"}},
		{"DefinitionID = 'deploy'", []string{"o1", "o3"}},
		{"OrchestrationType = 'dispose'", []string{"o2"}},
		{"StateTimestamp < '2026-06-01'", []string{"o1", "o2"}},
		{"orchestrationtype = 'dispose'", []string{"o2"}},

		{"correlationId STARTS_WITH 'corr-'", []string{"o1", "o2"}},
		{"orchestrationType CONTAINS 'pl'", []string{"o1", "o3"}},
		{"definitionId ENDS_WITH 'pose'", []string{"o2"}},
		{"correlationId LIKE 'corr'", nil},
		{"correlationId NOT LIKE 'corr%'", []string{"o3"}},
	}

	env := newEnvironment(t)
	require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
		for _, entry := range entries {
			if _, err := env.Store.Create(ctx, entry); err != nil {
				return err
			}
		}
		return nil
	}))

	for _, tc := range tests {
		t.Run(tc.predicate, func(t *testing.T) {
			predicate, err := query.ParsePredicate(tc.predicate)
			require.NoError(t, err)

			var found []string
			require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
				for entry, err := range env.Store.FindByPredicate(ctx, predicate) {
					if err != nil {
						return err
					}
					found = append(found, entry.ID)
				}
				return nil
			}))

			slices.Sort(found)
			assert.Equal(t, tc.want, found)
		})
	}
}
