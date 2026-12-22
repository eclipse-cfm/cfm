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
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/mocks"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// countingProcessor is an api.ActivityProcessor that returns result and counts how often it ran.
type countingProcessor struct {
	result api.ActivityResult
	runs   atomic.Int32
}

func (p *countingProcessor) Process(api.ActivityContext) api.ActivityResult {
	p.runs.Add(1)
	return p.result
}

// finishTestOrchestration returns a running orchestration whose only activity is A1.
func finishTestOrchestration() api.Orchestration {
	return api.Orchestration{
		ID:                "test-finish",
		CorrelationID:     "profile-1",
		OrchestrationType: testOrchestrationType,
		State:             api.OrchestrationStateRunning,
		ProcessingData:    map[string]any{},
		OutputData:        map[string]any{},
		Completed:         map[string]struct{}{},
		Steps: []api.OrchestrationStep{
			{Activities: []api.Activity{{ID: "A1", Type: panicTestActivityType}}},
		},
	}
}

// finishTestResult is what processing one activity message did.
type finishTestResult struct {
	msg       *panicTestMsg
	written   []api.Orchestration
	responses []model.OrchestrationResponse
	err       error
}

// runFinishTest processes the message of activity A1 for the stored orchestration, on its numDelivered-th delivery.
// publishErr, if set, makes publishing the response fail.
func runFinishTest(t *testing.T, orchestration api.Orchestration, processor api.ActivityProcessor, numDelivered uint64, publishErr error) finishTestResult {
	t.Helper()
	serialized, err := json.Marshal(orchestration)
	require.NoError(t, err)

	var result finishTestResult
	mockClient := mocks.NewMockMsgClient(t)
	mockClient.EXPECT().Get(mock.Anything, "default.test-finish").Return(panicTestEntry{value: serialized}, nil)
	mockClient.EXPECT().Update(mock.Anything, "default.test-finish", mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, value []byte, revision uint64) (uint64, error) {
			var o api.Orchestration
			require.NoError(t, json.Unmarshal(value, &o))
			result.written = append(result.written, o)
			return revision + 1, nil
		}).Maybe()
	mockClient.EXPECT().Publish(mock.Anything, natsclient.CFMOrchestrationResponseSubject, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ string, payload []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
			if publishErr != nil {
				return nil, publishErr
			}
			var response model.OrchestrationResponse
			require.NoError(t, json.Unmarshal(payload, &response))
			result.responses = append(result.responses, response)
			return &jetstream.PubAck{}, nil
		}).Maybe()

	executor := &NatsActivityExecutor{
		Client:            mockClient,
		ActivityType:      panicTestActivityType,
		ActivityProcessor: processor,
		Monitor:           system.NoopMonitor{},
	}
	messageBytes, err := json.Marshal(api.ActivityMessage{
		OrchestrationID: "test-finish",
		Activity:        api.Activity{ID: "A1", Type: panicTestActivityType},
	})
	require.NoError(t, err)

	result.msg = &panicTestMsg{data: messageBytes, numDelivered: numDelivered}
	result.err = executor.processMessage(t.Context(), result.msg)
	return result
}

func TestResponseMessageID(t *testing.T) {
	assert.Equal(t, "default.deploy-1:response:success", ResponseMessageID("", "deploy-1", true))
	assert.Equal(t, "second.deploy-1:response:failure", ResponseMessageID("second", "deploy-1", false))
	assert.NotEqual(t, ActivityMessageID("second", "deploy-1", "response"), ResponseMessageID("second", "deploy-1", true))
}

// If the response of a completed orchestration cannot be published, the message must be delivered again, and the
// stored state must say that this message finished the orchestration.
func TestProcessMessage_FailedResponseOfCompletedOrchestrationIsRetried(t *testing.T) {
	processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

	result := runFinishTest(t, finishTestOrchestration(), processor, 1, errors.New("no response from stream"))

	require.ErrorContains(t, result.err, "failed to publish the response of orchestration test-finish")
	require.ErrorContains(t, result.err, "no response from stream")
	assert.True(t, result.msg.naked, "the message must be delivered again")
	assert.False(t, result.msg.acked)
	assert.False(t, result.msg.termed)
	require.NotEmpty(t, result.written)
	last := result.written[len(result.written)-1]
	assert.Equal(t, api.OrchestrationStateCompleted, last.State)
	assert.Equal(t, "A1", last.EngineState.FinishedBy)
}

func TestProcessMessage_FailedResponseOfErroredOrchestrationIsRetried(t *testing.T) {
	processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")}}

	result := runFinishTest(t, finishTestOrchestration(), processor, 1, errors.New("no response from stream"))

	require.ErrorContains(t, result.err, "failed to publish the response of orchestration test-finish")
	assert.True(t, result.msg.naked, "the message must be delivered again")
	assert.False(t, result.msg.acked)
	assert.False(t, result.msg.termed)
	require.Len(t, result.written, 1)
	assert.Equal(t, api.OrchestrationStateErrored, result.written[0].State)
	assert.Equal(t, "activity failed", result.written[0].EngineState.Error)
	assert.Equal(t, "A1", result.written[0].EngineState.FinishedBy)
}

// A redelivery of the message that finished an orchestration publishes the response again, from the stored state and
// without running the activity.
func TestProcessMessage_RedeliveryOfFinishingMessagePublishesResponseAgain(t *testing.T) {
	t.Run("completed orchestration", func(t *testing.T) {
		orchestration := finishTestOrchestration()
		orchestration.State = api.OrchestrationStateCompleted
		orchestration.Completed["A1"] = struct{}{}
		orchestration.OutputData["bucketName"] = "bucket-acme"
		orchestration.EngineState.FinishedBy = "A1"
		processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

		result := runFinishTest(t, orchestration, processor, 2, nil)

		require.NoError(t, result.err)
		assert.True(t, result.msg.acked)
		assert.Zero(t, processor.runs.Load(), "the activity must not run again")
		assert.Empty(t, result.written, "the stored state must not change")
		require.Len(t, result.responses, 1)
		response := result.responses[0]
		assert.True(t, response.Success)
		assert.Empty(t, response.ErrorDetail)
		assert.Empty(t, response.ErrorCause)
		assert.Equal(t, "test-finish", response.ManifestID)
		assert.Equal(t, "profile-1", response.CorrelationID)
		assert.Equal(t, testOrchestrationType, response.OrchestrationType)
		assert.Equal(t, map[string]any{"bucketName": "bucket-acme"}, response.Properties)
	})

	t.Run("errored orchestration", func(t *testing.T) {
		orchestration := finishTestOrchestration()
		orchestration.State = api.OrchestrationStateErrored
		orchestration.EngineState.Error = "activity failed"
		orchestration.EngineState.FinishedBy = "A1"
		processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

		result := runFinishTest(t, orchestration, processor, 2, nil)

		require.NoError(t, result.err)
		assert.True(t, result.msg.acked)
		assert.Zero(t, processor.runs.Load(), "the failed activity must not run again")
		assert.Empty(t, result.written, "the stored state must not change")
		require.Len(t, result.responses, 1)
		response := result.responses[0]
		assert.False(t, response.Success)
		assert.Equal(t, "activity A1 of orchestration test-finish failed", response.ErrorDetail)
		assert.Equal(t, "activity failed", response.ErrorCause)
		assert.Equal(t, "test-finish", response.ManifestID)
		assert.Equal(t, "profile-1", response.CorrelationID)
	})
}

// As long as the response cannot be published, the message is retried. On its final delivery it is dropped, and a
// completed orchestration stays completed.
func TestProcessMessage_RedeliveryRetriesFailedResponse(t *testing.T) {
	orchestration := finishTestOrchestration()
	orchestration.State = api.OrchestrationStateCompleted
	orchestration.Completed["A1"] = struct{}{}
	orchestration.EngineState.FinishedBy = "A1"

	t.Run("earlier delivery", func(t *testing.T) {
		processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

		result := runFinishTest(t, orchestration, processor, 2, errors.New("no response from stream"))

		require.ErrorContains(t, result.err, "failed to publish the response of orchestration test-finish")
		assert.True(t, result.msg.naked, "the message must be delivered again")
		assert.False(t, result.msg.acked)
		assert.False(t, result.msg.termed)
		assert.Zero(t, processor.runs.Load())
		assert.Empty(t, result.written)
	})

	t.Run("final delivery", func(t *testing.T) {
		processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

		result := runFinishTest(t, orchestration, processor, natsclient.ActivityMaxDeliver, errors.New("no response from stream"))

		require.ErrorContains(t, result.err, "failed to publish the response of orchestration test-finish")
		assert.True(t, result.msg.termed, "the message cannot be delivered again, so it is dropped")
		assert.False(t, result.msg.naked)
		assert.False(t, result.msg.acked)
		assert.Zero(t, processor.runs.Load())
		assert.Empty(t, result.written, "a completed orchestration must not be marked errored")
	})
}

// Only the message that finished the orchestration publishes the response again. Another message of a finished
// orchestration, or one of an orchestration that an earlier version finished, is acknowledged as before.
func TestProcessMessage_OtherMessagesOfFinishedOrchestrationPublishNothing(t *testing.T) {
	tests := []struct {
		name       string
		finishedBy string
	}{
		{name: "finished by another activity", finishedBy: "A2"},
		{name: "finishing activity not recorded", finishedBy: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orchestration := finishTestOrchestration()
			orchestration.State = api.OrchestrationStateCompleted
			orchestration.Steps[0].Activities = append(orchestration.Steps[0].Activities, api.Activity{ID: "A2", Type: panicTestActivityType})
			orchestration.Completed["A1"] = struct{}{}
			orchestration.Completed["A2"] = struct{}{}
			orchestration.EngineState.FinishedBy = tt.finishedBy
			processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

			result := runFinishTest(t, orchestration, processor, 2, nil)

			require.NoError(t, result.err)
			assert.True(t, result.msg.acked)
			assert.Zero(t, processor.runs.Load())
			assert.Empty(t, result.written)
			assert.Empty(t, result.responses)
		})
	}
}

// flakyResponseClient is a natsclient.MsgClient whose first publishes of an orchestration response fail. With delivered
// set, a failing publish still reaches the stream, as when only the confirmation of the publish is lost.
type flakyResponseClient struct {
	natsclient.MsgClient
	subject   string
	failures  atomic.Int32
	delivered bool
}

func (c *flakyResponseClient) Publish(ctx context.Context, subject string, payload []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if subject != c.subject || c.failures.Add(-1) < 0 {
		return c.MsgClient.Publish(ctx, subject, payload, opts...)
	}
	if c.delivered {
		if _, err := c.MsgClient.Publish(ctx, subject, payload, opts...); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("publish failed")
}

// fetchResponses returns the responses that arrive at the consumer within wait, at most limit, and acknowledges them.
func fetchResponses(t *testing.T, consumer jetstream.Consumer, limit int, wait time.Duration) []jetstream.Msg {
	t.Helper()
	var messages []jetstream.Msg
	deadline := time.Now().Add(wait)
	for len(messages) < limit {
		remaining := time.Until(deadline)
		if remaining < 100*time.Millisecond {
			break
		}
		batch, err := consumer.Fetch(limit-len(messages), jetstream.FetchMaxWait(remaining))
		require.NoError(t, err)
		for msg := range batch.Messages() {
			require.NoError(t, msg.Ack())
			messages = append(messages, msg)
		}
	}
	return messages
}

// The initiator receives the response exactly once when publishing it fails the first time, whether the failed publish
// was lost or reached the stream, and the activity runs only once.
func TestNatsActivityExecutor_ResponseIsPublishedAgainAfterFailedPublish(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	nt, err := natsfixtures.SetupNatsContainer(ctx, "cfm-response-retry-bucket")
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	stream := natsfixtures.SetupTestStream(t, ctx, nt.Client, testStream)
	msgClient := natsclient.NewMsgClient(nt.Client)

	tests := []struct {
		name      string
		result    api.ActivityResult
		delivered bool
		state     api.OrchestrationState
	}{
		{name: "completed-lost", result: api.ActivityResult{Result: api.ActivityResultComplete}, state: api.OrchestrationStateCompleted},
		{name: "completed-delivered", result: api.ActivityResult{Result: api.ActivityResultComplete}, delivered: true, state: api.OrchestrationStateCompleted},
		{name: "errored-lost", result: api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")}, state: api.OrchestrationStateErrored},
		{name: "errored-delivered", result: api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")}, delivered: true, state: api.OrchestrationStateErrored},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			executorCtx, stopExecutor := context.WithCancel(ctx)
			defer stopExecutor()

			activityType := "test-response-retry-" + tt.name
			replyTo := "response-retry-" + tt.name
			natsfixtures.SetupTestConsumer(t, ctx, stream, activityType)
			responseConsumer, err := natsclient.SetupNamespaceConsumer(ctx, stream, model.DefaultNamespace, replyTo)
			require.NoError(t, err)

			orchestration := api.Orchestration{
				ID:                "response-retry-" + tt.name,
				CorrelationID:     "profile-1",
				ReplyTo:           replyTo,
				State:             api.OrchestrationStateRunning,
				OrchestrationType: testOrchestrationType,
				ProcessingData:    make(map[string]any),
				OutputData:        make(map[string]any),
				Completed:         make(map[string]struct{}),
				Steps: []api.OrchestrationStep{
					{Activities: []api.Activity{{ID: "A1", Type: api.ActivityType(activityType)}}},
				},
			}
			serialized, err := json.Marshal(orchestration)
			require.NoError(t, err)
			_, err = msgClient.Update(ctx, api.OrchestrationKey(orchestration.Namespace, orchestration.ID), serialized, 0)
			require.NoError(t, err)

			client := &flakyResponseClient{
				MsgClient: msgClient,
				subject:   natsclient.ResponseSubject(model.DefaultNamespace, replyTo),
				delivered: tt.delivered,
			}
			client.failures.Store(1)
			processor := &countingProcessor{result: tt.result}
			executor := &NatsActivityExecutor{
				Client:            client,
				StreamName:        testStream,
				ActivityType:      activityType,
				ActivityProcessor: processor,
				Monitor:           system.NoopMonitor{},
			}
			require.NoError(t, executor.Execute(executorCtx))

			err = EnqueueActivityMessages(ctx, model.DefaultNamespace, orchestration.ID, orchestration.Steps[0].Activities, msgClient)
			require.NoError(t, err)

			// The failed publish is retried after the first retry delay of one second
			messages := fetchResponses(t, responseConsumer, 1, 10*time.Second)
			require.Len(t, messages, 1, "the response must be published again")
			success := tt.state == api.OrchestrationStateCompleted
			assert.Equal(t, ResponseMessageID(model.DefaultNamespace, orchestration.ID, success), messages[0].Headers().Get(jetstream.MsgIDHeader))
			var response model.OrchestrationResponse
			require.NoError(t, json.Unmarshal(messages[0].Data(), &response))
			assert.Equal(t, orchestration.ID, response.ManifestID)
			assert.Equal(t, "profile-1", response.CorrelationID)
			assert.Equal(t, success, response.Success)
			if !success {
				assert.Equal(t, "activity A1 of orchestration "+orchestration.ID+" failed", response.ErrorDetail)
				assert.Equal(t, "activity failed", response.ErrorCause)
			}

			assert.Empty(t, fetchResponses(t, responseConsumer, 1, 3*time.Second), "the response must not be delivered twice")
			assert.EqualValues(t, 1, processor.runs.Load(), "the activity must run only once")
			assert.LessOrEqual(t, client.failures.Load(), int32(-1), "the response must have been published a second time")

			stored, _, err := ReadOrchestration(ctx, model.DefaultNamespace, orchestration.ID, msgClient)
			require.NoError(t, err)
			assert.Equal(t, tt.state, stored.State)
			assert.Equal(t, "A1", stored.EngineState.FinishedBy)
		})
	}
}

// An orchestration whose initiator did not ask for a response finishes without publishing one, and its message is
// acknowledged. That also holds when the message that finished it is delivered again.
func TestProcessMessage_NoResponseIsPublishedIfNotWanted(t *testing.T) {
	tests := []struct {
		name   string
		result api.ActivityResult
		state  api.OrchestrationState
	}{
		{"completed", api.ActivityResult{Result: api.ActivityResultComplete}, api.OrchestrationStateCompleted},
		{"errored", api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")}, api.OrchestrationStateErrored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orchestration := finishTestOrchestration()
			orchestration.NoResponse = true

			first := runFinishTest(t, orchestration, &countingProcessor{result: tt.result}, 1, nil)

			assert.Empty(t, first.responses)
			assert.True(t, first.msg.acked)
			require.NotEmpty(t, first.written)
			finished := first.written[len(first.written)-1]
			assert.Equal(t, tt.state, finished.State)
			assert.True(t, finished.NoResponse, "the stored orchestration should keep the setting")

			again := runFinishTest(t, finished, &countingProcessor{result: tt.result}, 2, nil)

			require.NoError(t, again.err)
			assert.Empty(t, again.responses)
			assert.True(t, again.msg.acked)
		})
	}
}
