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

package natsorchestration

import (
	"encoding/json"
	"testing"

	"github.com/eclipse-cfm/cfm/common/mocks"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// A message for an activity that the stored orchestration does not have, or that is of another type than the executor
// runs, is terminated. The mock client has no expectation for an update, so the test also fails if the state is changed.
func TestProcessMessage_TerminatesMessageThatDoesNotMatchOrchestration(t *testing.T) {
	tests := []struct {
		name         string
		activity     api.Activity
		numDelivered uint64
		expectError  string
	}{
		{
			name:         "unknown activity",
			activity:     api.Activity{ID: "X9", Type: panicTestActivityType},
			numDelivered: 1,
			expectError:  `has no activity "X9"`,
		},
		{
			name:         "unknown activity on the final delivery does not fail the orchestration",
			activity:     api.Activity{ID: "X9", Type: panicTestActivityType},
			numDelivered: natsclient.ActivityMaxDeliver,
			expectError:  `has no activity "X9"`,
		},
		{
			name:         "no activity ID",
			activity:     api.Activity{Type: panicTestActivityType},
			numDelivered: 1,
			expectError:  `has no activity ""`,
		},
		{
			name:         "activity of another type, with the type of the executor in the message",
			activity:     api.Activity{ID: "B1", Type: panicTestActivityType},
			numDelivered: 1,
			expectError:  `is of type "other"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serialized, err := json.Marshal(api.Orchestration{
				ID:    "o1",
				State: api.OrchestrationStateRunning,
				Steps: []api.OrchestrationStep{
					{Activities: []api.Activity{{ID: "A1", Type: panicTestActivityType}, {ID: "B1", Type: "other"}}},
				},
			})
			require.NoError(t, err)
			client := mocks.NewMockMsgClient(t)
			client.EXPECT().Get(mock.Anything, "default.o1").Return(panicTestEntry{value: serialized}, nil).Once()

			processor := &discriminatorRecordingProcessor{}
			executor := &NatsActivityExecutor{
				Client:            client,
				ActivityType:      panicTestActivityType,
				ActivityProcessor: processor,
				Monitor:           system.NoopMonitor{},
			}
			data, err := json.Marshal(api.ActivityMessage{OrchestrationID: "o1", Activity: tt.activity})
			require.NoError(t, err)
			msg := &panicTestMsg{data: data, numDelivered: tt.numDelivered}

			err = executor.processMessage(t.Context(), msg)

			require.ErrorContains(t, err, tt.expectError)
			assert.Empty(t, processor.seen, "the activity must not run")
			assert.True(t, msg.termed)
			assert.False(t, msg.acked)
			assert.False(t, msg.naked)
		})
	}
}

// The processor gets the stored activity, whatever type and discriminator the message has. A stored type that differs from
// the type of the executor only in dots and dashes has the same consumer, so its activities run as well.
func TestProcessMessage_RunsStoredActivity(t *testing.T) {
	for _, storedType := range []api.ActivityType{panicTestActivityType, "test-panic-activity"} {
		t.Run(storedType.String(), func(t *testing.T) { testRunsStoredActivity(t, storedType) })
	}
}

func testRunsStoredActivity(t *testing.T, storedType api.ActivityType) {
	serialized, err := json.Marshal(api.Orchestration{
		ID:         "o1",
		State:      api.OrchestrationStateRunning,
		OutputData: map[string]any{},
		Completed:  map[string]struct{}{},
		Steps: []api.OrchestrationStep{
			{Activities: []api.Activity{
				{ID: "A1", Type: storedType, Discriminator: "deploy"},
				{ID: "B1", Type: "other"},
			}},
		},
	})
	require.NoError(t, err)
	client := mocks.NewMockMsgClient(t)
	client.EXPECT().Get(mock.Anything, "default.o1").Return(panicTestEntry{value: serialized}, nil).Once()
	client.EXPECT().Update(mock.Anything, "default.o1", mock.Anything, uint64(1)).Return(uint64(2), nil).Once()

	processor := &discriminatorRecordingProcessor{}
	executor := &NatsActivityExecutor{
		Client:            client,
		ActivityType:      panicTestActivityType,
		ActivityProcessor: processor,
		Monitor:           system.NoopMonitor{},
	}
	data, err := json.Marshal(api.ActivityMessage{
		OrchestrationID: "o1",
		Activity:        api.Activity{ID: "A1", Type: "forged", Discriminator: "dispose"},
	})
	require.NoError(t, err)
	msg := &panicTestMsg{data: data, numDelivered: 1}

	require.NoError(t, executor.processMessage(t.Context(), msg))

	assert.Equal(t, []api.Discriminator{"deploy"}, processor.seen)
	assert.True(t, msg.acked)
}
