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

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An activity message of an orchestration that has already ended is acknowledged without running the activity, without
// changing the stored state and without publishing a response.
func TestProcessMessage_ActivityOfFinishedOrchestrationIsSkipped(t *testing.T) {
	tests := []struct {
		name         string
		state        api.OrchestrationState
		completed    []string
		numDelivered uint64
	}{
		// A2 runs in parallel with A1 and failed, the message of A1 was already in the stream
		{name: "sibling of failed activity", state: api.OrchestrationStateErrored, numDelivered: 1},
		{name: "sibling of failed activity on final delivery", state: api.OrchestrationStateErrored, numDelivered: natsclient.ActivityMaxDeliver},
		// A completed orchestration must not be marked errored when an old message reaches its final delivery
		{name: "completed activity on final delivery", state: api.OrchestrationStateCompleted, completed: []string{"A1", "A2"},
			numDelivered: natsclient.ActivityMaxDeliver},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orchestration := finishTestOrchestration()
			orchestration.State = tt.state
			orchestration.Steps[0].Activities = append(orchestration.Steps[0].Activities, api.Activity{ID: "A2", Type: panicTestActivityType})
			for _, id := range tt.completed {
				orchestration.Completed[id] = struct{}{}
			}
			orchestration.EngineState.FinishedBy = "A2"
			processor := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}

			result := runFinishTest(t, orchestration, processor, tt.numDelivered, nil)

			require.NoError(t, result.err)
			assert.True(t, result.msg.acked)
			assert.False(t, result.msg.naked)
			assert.False(t, result.msg.termed)
			assert.Zero(t, processor.runs.Load(), "the activity must not run")
			assert.Empty(t, result.written, "the stored state must not change")
			assert.Empty(t, result.responses)
		})
	}
}

// When one of two parallel activities fails, the message of the other one is already in the stream. If it is delivered
// after the orchestration failed, the other activity must not run.
func TestNatsActivityExecutor_SiblingOfFailedActivityDoesNotRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	nt, err := natsfixtures.SetupNatsContainer(ctx, "cfm-finished-sibling-bucket")
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)
	executorCtx, stopExecutors := context.WithCancel(ctx)
	defer stopExecutors()

	stream := natsfixtures.SetupTestStream(t, ctx, nt.Client, testStream)
	msgClient := natsclient.NewMsgClient(nt.Client)

	const failingType = "test-finished-failing"
	const siblingType = "test-finished-sibling"
	const replyTo = "finished-sibling"
	natsfixtures.SetupTestConsumer(t, ctx, stream, failingType)
	siblingConsumer := natsfixtures.SetupTestConsumer(t, ctx, stream, siblingType)
	_, err = natsclient.SetupNamespaceConsumer(ctx, stream, model.DefaultNamespace, replyTo)
	require.NoError(t, err)

	orchestration := api.Orchestration{
		ID:                "finished-sibling",
		CorrelationID:     "profile-1",
		ReplyTo:           replyTo,
		State:             api.OrchestrationStateRunning,
		OrchestrationType: testOrchestrationType,
		ProcessingData:    make(map[string]any),
		OutputData:        make(map[string]any),
		Completed:         make(map[string]struct{}),
		Steps: []api.OrchestrationStep{
			{Activities: []api.Activity{
				{ID: "failing", Type: failingType},
				{ID: "sibling", Type: siblingType},
			}},
		},
	}
	serialized, err := json.Marshal(orchestration)
	require.NoError(t, err)
	_, err = msgClient.Update(ctx, api.OrchestrationKey(orchestration.Namespace, orchestration.ID), serialized, 0)
	require.NoError(t, err)

	failing := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultFatalError, Error: errors.New("activity failed")}}
	require.NoError(t, (&NatsActivityExecutor{
		Client:            msgClient,
		StreamName:        testStream,
		ActivityType:      failingType,
		ActivityProcessor: failing,
		Monitor:           system.NoopMonitor{},
	}).Execute(executorCtx))

	err = EnqueueActivityMessages(ctx, model.DefaultNamespace, orchestration.ID, orchestration.Steps[0].Activities, msgClient)
	require.NoError(t, err)

	// Only the failing activity is consumed until the orchestration has failed
	require.Eventually(t, func() bool {
		stored, _, err := ReadOrchestration(ctx, model.DefaultNamespace, orchestration.ID, msgClient)
		return err == nil && stored.State == api.OrchestrationStateErrored
	}, 10*time.Second, 50*time.Millisecond, "the orchestration must fail")

	// Now the message of the sibling is delivered
	sibling := &countingProcessor{result: api.ActivityResult{Result: api.ActivityResultComplete}}
	require.NoError(t, (&NatsActivityExecutor{
		Client:            msgClient,
		StreamName:        testStream,
		ActivityType:      siblingType,
		ActivityProcessor: sibling,
		Monitor:           system.NoopMonitor{},
	}).Execute(executorCtx))

	require.Eventually(t, func() bool {
		info, err := siblingConsumer.Info(ctx)
		return err == nil && info.Delivered.Consumer >= 1 && info.NumPending == 0 && info.NumAckPending == 0
	}, 10*time.Second, 50*time.Millisecond, "the message of the sibling must be acknowledged")

	assert.EqualValues(t, 1, failing.runs.Load())
	assert.Zero(t, sibling.runs.Load(), "the sibling must not run after the orchestration failed")
	stored, _, err := ReadOrchestration(ctx, model.DefaultNamespace, orchestration.ID, msgClient)
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateErrored, stored.State)
	assert.Equal(t, "failing", stored.EngineState.FinishedBy)
	assert.NotContains(t, stored.Completed, "sibling")
}
