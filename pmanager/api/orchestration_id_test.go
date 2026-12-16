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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateOrchestrationID(t *testing.T) {
	// "default." and "-compensation" are taken off the 255 characters of the key
	const maxInDefault = 255 - len("default.") - len("-compensation")

	tests := []struct {
		name         string
		namespace    string
		id           string
		compensation bool
		wantErr      string
	}{
		{name: "short ID", id: "deploy-1"},
		{name: "longest ID in the default namespace", id: strings.Repeat("a", maxInDefault)},
		{name: "too long in the default namespace", id: strings.Repeat("a", maxInDefault+1), wantErr: "at most 234 characters"},
		{name: "empty namespace is the default namespace", namespace: "", id: strings.Repeat("a", maxInDefault+1), wantErr: "at most 234 characters"},
		{name: "longest ID in a short namespace", namespace: "ns", id: strings.Repeat("a", maxInDefault+5)},
		{name: "too long in a short namespace", namespace: "ns", id: strings.Repeat("a", maxInDefault+6), wantErr: "at most 239 characters"},
		{name: "longest compensation ID", id: strings.Repeat("a", maxInDefault) + "-compensation", compensation: true},
		{name: "compensation ID too long", id: strings.Repeat("a", maxInDefault+1) + "-compensation", compensation: true, wantErr: "at most 247 characters"},
		{name: "namespace leaves no room", namespace: strings.Repeat("n", 250), id: "a", wantErr: "namespace is too long"},
		{name: "dot", id: "deploy.1", wantErr: "letters, digits"},
		{name: "wildcard", id: ">", wantErr: "letters, digits"},
		{name: "empty", id: "", wantErr: "letters, digits"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateOrchestrationID(tt.namespace, tt.id, tt.compensation)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// An ID that is accepted leaves room for the key of its compensation
func TestValidateOrchestrationID_CompensationKeyFits(t *testing.T) {
	for _, namespace := range []string{model.DefaultNamespace, "ns", strings.Repeat("n", 100)} {
		id := strings.Repeat("a", MaxOrchestrationKeyLength)
		for ValidateOrchestrationID(namespace, id, false) != nil {
			id = id[1:]
		}

		compensationID := CompensationID(id)
		assert.Len(t, OrchestrationKey(namespace, compensationID), MaxOrchestrationKeyLength)
		assert.NoError(t, ValidateOrchestrationID(namespace, compensationID, true))
	}
}

func TestCompensationID(t *testing.T) {
	assert.Equal(t, "deploy-1-compensation", CompensationID("deploy-1"))
}
