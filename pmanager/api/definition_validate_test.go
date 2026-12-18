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

package api

import (
	"strings"
	"testing"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrchestrationDefinition_Validate(t *testing.T) {
	single := []Activity{{ID: "a", Type: "test"}}
	tests := []struct {
		name       string
		namespace  string
		orchType   string
		activities []Activity
		wantMsg    string
	}{
		{name: "single activity", orchType: "test.deploy", activities: single},
		{
			name:     "diamond, dependencies declared before the activity",
			orchType: "test.deploy",
			activities: []Activity{
				{ID: "d", Type: "test", DependsOn: []string{"b", "c"}},
				{ID: "b", Type: "test", DependsOn: []string{"a"}},
				{ID: "c", Type: "test", DependsOn: []string{"a"}},
				{ID: "a", Type: "test"},
			},
		},
		{name: "empty type", activities: single, wantMsg: "invalid orchestration type"},
		{name: "type with invalid characters", orchType: "test/deploy", activities: single, wantMsg: "invalid orchestration type"},
		// the key is "default/" followed by the type
		{name: "longest type in the default namespace", orchType: strings.Repeat("a", 247), activities: single},
		{name: "type too long in the default namespace", orchType: strings.Repeat("a", 248), activities: single, wantMsg: "at most 247 characters"},
		{name: "longest type in a longer namespace", namespace: "longer-namespace", orchType: strings.Repeat("a", 238), activities: single},
		{name: "type too long in a longer namespace", namespace: "longer-namespace", orchType: strings.Repeat("a", 239), activities: single, wantMsg: "at most 238 characters"},
		{name: "namespace leaves no room for a type", namespace: strings.Repeat("n", 300), orchType: "a", activities: single, wantMsg: "at most 0 characters"},
		{name: "no activities", orchType: "test.deploy", wantMsg: "at least one activity"},
		{name: "activity without ID", orchType: "test.deploy", activities: []Activity{{Type: "test"}}, wantMsg: "must have an ID"},
		{name: "duplicate activity ID", orchType: "test.deploy", activities: []Activity{{ID: "a", Type: "test"}, {ID: "a", Type: "other"}}, wantMsg: "duplicate activity ID: a"},
		{name: "unknown dependency", orchType: "test.deploy", activities: []Activity{{ID: "a", Type: "test", DependsOn: []string{"b"}}}, wantMsg: "dependency not found: b"},
		{name: "self dependency", orchType: "test.deploy", activities: []Activity{{ID: "a", Type: "test", DependsOn: []string{"a"}}}, wantMsg: "cycle detected"},
		{
			name:     "cycle",
			orchType: "test.deploy",
			activities: []Activity{
				{ID: "a", Type: "test", DependsOn: []string{"b"}},
				{ID: "b", Type: "test", DependsOn: []string{"a"}},
			},
			wantMsg: "cycle detected",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			definition := OrchestrationDefinition{Namespace: tt.namespace, Type: model.OrchestrationType(tt.orchType), Activities: tt.activities}

			err := definition.Validate()

			if tt.wantMsg == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, types.IsClientError(err))
			assert.Contains(t, err.Error(), tt.wantMsg)
		})
	}
}
