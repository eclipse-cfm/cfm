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

package natsorchestration

import (
	"context"
	"fmt"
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

// TestExecuteOrchestration_ParallelActivitiesOneFailsFirst verifies orchestration with parallel activities where one fails first.
// The orchestration should be in the errored state, i.e. the successful process should not change from an errored state.
func TestExecuteOrchestration_ParallelActivitiesOneFailsFirst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	nt, err := natsfixtures.SetupNatsContainer(ctx, "cfm-durable-activity-bucket")
	require.NoError(t, err)

	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	stream := natsfixtures.SetupTestStream(t, ctx, nt.Client, "cfm-activity")
	natsfixtures.SetupTestConsumer(t, ctx, stream, "test.fail.activity")
	natsfixtures.SetupTestConsumer(t, ctx, stream, "test.succeed.activity")

	// Create an orchestration with two parallel activities
	orchestration := api.Orchestration{
		ID:    "test-parallel-fail-succeed",
		State: api.OrchestrationStateRunning,
		Steps: []api.OrchestrationStep{
			{
				Activities: []api.Activity{
					{ID: "A1", Type: "test.fail.activity"},
					{ID: "A2", Type: "test.succeed.activity"},
				},
			},
		},
		Completed: make(map[string]struct{}),
	}

	adapter := natsclient.NewMsgClient(nt.Client)

	// Both activities have to run, and the failing one has to finish first. The failing activity waits until the other one
	// has started, because an activity is skipped if its orchestration is already errored when its message arrives.
	succeedStarted := make(chan struct{})
	failFinished := make(chan struct{})
	succeedFinished := make(chan struct{})
	waitFor := func(signal <-chan struct{}) {
		select {
		case <-signal:
		case <-ctx.Done():
		}
	}

	// Failing activity processor
	failProcessor := TestActivityProcessor{
		onProcess: func(id string) {
			waitFor(succeedStarted)
			close(failFinished)
		},
	}

	// Succeeding activity processor
	succeedProcessor := TestActivityProcessor{
		onProcess: func(id string) {
			close(succeedStarted)
			waitFor(failFinished)
			close(succeedFinished)
		},
	}

	noOpMonitor := system.NoopMonitor{}

	// Create executor for failing activity
	failExecutor := NatsActivityExecutor{
		Client:       adapter,
		StreamName:   "cfm-activity",
		ActivityType: "test.fail.activity",
		ActivityProcessor: FailingActivityProcessor{
			testProcessor: failProcessor,
		},
		Monitor: noOpMonitor,
	}

	// Create executor for succeeding activity
	succeedExecutor := NatsActivityExecutor{
		Client:            adapter,
		StreamName:        "cfm-activity",
		ActivityType:      "test.succeed.activity",
		ActivityProcessor: succeedProcessor,
		Monitor:           noOpMonitor,
	}

	// Start both executors
	err = failExecutor.Execute(ctx)
	require.NoError(t, err)

	err = succeedExecutor.Execute(ctx)
	require.NoError(t, err)

	// Start orchestration
	orchestrator := NatsOrchestrator{Client: adapter}
	err = orchestrator.Execute(ctx, &orchestration)
	require.NoError(t, err)

	// Wait for both activities to complete. The succeeding activity finishes last.
	select {
	case <-succeedFinished:
	case <-ctx.Done():
		t.Fatal("Timeout waiting for both activities to run")
	}

	// Verify orchestration is in an error state
	var finalOrchestration api.Orchestration
	timeout := time.After(3 * time.Second)
outerLoop:
	for {
		select {
		case <-timeout:
			t.Fatalf("Timeout waiting for activity A2 to complete after 3 seconds")
		default:
			finalOrchestration, _, err = ReadOrchestration(ctx, model.DefaultNamespace, orchestration.ID, adapter)
			require.NoError(t, err)
			if _, found := finalOrchestration.Completed["A2"]; found {
				break outerLoop
			}
		}
	}

	// A2 may record its completion before A1 records the failure, since nothing orders the two updates
	assert.Eventually(t, func() bool {
		finalOrchestration, _, err = ReadOrchestration(ctx, model.DefaultNamespace, orchestration.ID, adapter)
		return err == nil && finalOrchestration.State == api.OrchestrationStateErrored
	}, 3*time.Second, 10*time.Millisecond, "Orchestration should be in error state after activity failure")
	_, a2Completed := finalOrchestration.Completed["A2"]
	assert.True(t, a2Completed, "the failure must not drop the completion of A2")
}

// FailingActivityProcessor wraps a TestActivityProcessor and always returns an error
type FailingActivityProcessor struct {
	DefaultTestProcessor
	testProcessor TestActivityProcessor
}

func (f FailingActivityProcessor) Process(ctx api.ActivityContext) api.ActivityResult {
	// Execute the test processor logic first (for timing coordination)
	if f.testProcessor.onProcess != nil {
		f.testProcessor.onProcess(ctx.ID())
	}

	// Always return error result
	return api.ActivityResult{
		Result: api.ActivityResultFatalError,
		Error:  fmt.Errorf("simulated activity failure for %s", ctx.ID()),
	}
}
