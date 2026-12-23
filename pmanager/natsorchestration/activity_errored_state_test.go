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
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/mocks"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// erroredStateTest delivers the message of activity A1 to an executor whose KV store rejects writes while updateErr is
// set. Successful writes are kept, so that a later delivery reads them.
type erroredStateTest struct {
	executor  *NatsActivityExecutor
	message   []byte
	updateErr error
	stored    []byte
	responses []model.OrchestrationResponse
}

func newErroredStateTest(t *testing.T, processor api.ActivityProcessor) *erroredStateTest {
	t.Helper()
	stored, err := json.Marshal(finishTestOrchestration())
	require.NoError(t, err)
	message, err := json.Marshal(api.ActivityMessage{
		OrchestrationID: "test-finish",
		Activity:        api.Activity{ID: "A1", Type: panicTestActivityType},
	})
	require.NoError(t, err)

	test := &erroredStateTest{message: message, stored: stored}
	client := mocks.NewMockMsgClient(t)
	client.EXPECT().Get(mock.Anything, "default.test-finish").
		RunAndReturn(func(context.Context, string) (jetstream.KeyValueEntry, error) {
			return panicTestEntry{value: test.stored}, nil
		})
	client.EXPECT().Update(mock.Anything, "default.test-finish", mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, value []byte, revision uint64) (uint64, error) {
			if test.updateErr != nil {
				return 0, test.updateErr
			}
			test.stored = value
			return revision + 1, nil
		})
	client.EXPECT().Publish(mock.Anything, natsclient.CFMOrchestrationResponseSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, payload []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
			var response model.OrchestrationResponse
			require.NoError(t, json.Unmarshal(payload, &response))
			test.responses = append(test.responses, response)
			return &jetstream.PubAck{}, nil
		}).Maybe()

	test.executor = &NatsActivityExecutor{
		Client:            client,
		ActivityType:      panicTestActivityType,
		ActivityProcessor: processor,
		Monitor:           system.NoopMonitor{},
	}
	return test
}

func (e *erroredStateTest) deliver(t *testing.T, numDelivered uint64) (*panicTestMsg, error) {
	t.Helper()
	msg := &panicTestMsg{data: e.message, numDelivered: numDelivered}
	err := e.executor.processMessage(t.Context(), msg)
	return msg, err
}

func (e *erroredStateTest) storedOrchestration(t *testing.T) api.Orchestration {
	t.Helper()
	var orchestration api.Orchestration
	require.NoError(t, json.Unmarshal(e.stored, &orchestration))
	return orchestration
}

// If the errored state cannot be stored, the failure must not be reported: the message is delivered again, and the
// failure is reported once the state is stored.
func TestProcessMessage_FailureIsReportedOnlyAfterErroredStateIsStored(t *testing.T) {
	tests := []struct {
		name          string
		result        api.ActivityResult
		expectedCause string
	}{
		{
			name:          "fatal error",
			result:        api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")},
			expectedCause: "activity failed",
		},
		{
			name:          "exhausted retries",
			result:        api.ActivityResult{Result: api.ActivityResultRetryError, Error: errors.New("activity failed")},
			expectedCause: "activity A1 failed 1 times: activity failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			processor := &countingProcessor{result: tt.result}
			test := newErroredStateTest(t, processor)
			test.executor.MaxActivityRetries = 1

			test.updateErr = errors.New("kv unavailable")
			msg, err := test.deliver(t, 2)

			require.ErrorContains(t, err, "failed to mark orchestration test-finish as errored")
			require.ErrorContains(t, err, "kv unavailable")
			require.ErrorContains(t, err, "activity failed")
			assert.True(t, msg.naked, "the message must be delivered again")
			assert.Equal(t, 2*time.Second, msg.nakDelay, "the delay must grow with the number of deliveries")
			assert.False(t, msg.acked)
			assert.False(t, msg.termed)
			assert.Empty(t, test.responses, "the failure must not be reported before it is stored")
			assert.Equal(t, api.OrchestrationStateRunning, test.storedOrchestration(t).State)

			test.updateErr = nil
			msg, err = test.deliver(t, 3)

			require.ErrorContains(t, err, "activity failed")
			assert.True(t, msg.acked)
			assert.False(t, msg.naked)
			assert.EqualValues(t, 2, processor.runs.Load())
			stored := test.storedOrchestration(t)
			assert.Equal(t, api.OrchestrationStateErrored, stored.State)
			assert.Equal(t, tt.expectedCause, stored.EngineState.Error)
			assert.Equal(t, "A1", stored.EngineState.FinishedBy)
			require.Len(t, test.responses, 1)
			assert.False(t, test.responses[0].Success)
			assert.Equal(t, "activity A1 of orchestration test-finish failed", test.responses[0].ErrorDetail)
			assert.Equal(t, tt.expectedCause, test.responses[0].ErrorCause)
		})
	}
}

// On the final delivery there is no further retry, so the message is dropped loudly.
func TestProcessMessage_ErroredStateNotStoredOnFinalDelivery(t *testing.T) {
	processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}
	test := newErroredStateTest(t, processor)
	monitor := &severeCountingMonitor{}
	test.executor.Monitor = monitor
	test.updateErr = errors.New("kv unavailable")

	msg, err := test.deliver(t, natsclient.ActivityMaxDeliver)

	require.ErrorContains(t, err, "failed to mark orchestration test-finish as errored")
	assert.True(t, msg.termed, "the message cannot be delivered again, so it is dropped")
	assert.False(t, msg.naked)
	assert.False(t, msg.acked)
	assert.Zero(t, processor.runs.Load())
	assert.Empty(t, test.responses)
	assert.Equal(t, 2, monitor.severe, "giving up on the activity and on storing its failure are both logged as severe")
}
