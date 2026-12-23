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
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/memorystore"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/eclipse-cfm/cfm/pmanager/api/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Successfully create a new orchestration entry
func TestOnMessage_CreateNewEntry(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	orch := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	msg := createNatsMsg(t, orch)

	watcher.onMessage(msg.Data, msg)

	ctx := context.Background()
	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.NotNil(t, entry)
	assert.Equal(t, "orch-1", entry.ID)
	assert.Equal(t, "corr-1", entry.CorrelationID)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
}

// Update existing entry with new state
func TestOnMessage_UpdateExistingEntry(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	// Create initial entry
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	entry1 := convertToEntry(orch1)
	_, err := index.Create(ctx, entry1)
	require.NoError(t, err)

	// Update to new state
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateCompleted)
	orch2.StateTimestamp = time.Now()
	msg := createNatsMsg(t, orch2)

	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
}

// An earlier revision of an orchestration that arrives after a later one, as a redelivered update does, does not move
// the entry back to the earlier state
func TestOnMessage_EarlierRevisionAfterLaterRevisionIsIgnored(t *testing.T) {
	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	initialized := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateInitialized)
	running := initialized
	running.State = api.OrchestrationStateRunning
	running.StateTimestamp = initialized.StateTimestamp.Add(time.Second)

	later := createNatsMsg(t, running)
	later.Revision = 8
	earlier := createNatsMsg(t, initialized)
	earlier.Revision = 7

	watcher.onMessage(later.Data, later)
	watcher.onMessage(earlier.Data, earlier)

	entry, err := index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	assert.True(t, entry.StateTimestamp.Equal(running.StateTimestamp))
	assert.Equal(t, uint64(8), entry.Revision)
	assert.Equal(t, 1, earlier.AckCalls, "the earlier revision should be acknowledged, not redelivered")
	assert.Zero(t, earlier.NakCalls)
}

// The same revision delivered again does not change the entry
func TestOnMessage_SameRevisionIsIgnored(t *testing.T) {
	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	running := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	first := createNatsMsg(t, running)
	first.Revision = 3
	watcher.onMessage(first.Data, first)

	// a different state with the same revision cannot come from the bucket; it shows that the revision decides
	changed := running
	changed.State = api.OrchestrationStateInitialized
	changed.StateTimestamp = running.StateTimestamp.Add(time.Second)
	again := createNatsMsg(t, changed)
	again.Revision = 3
	watcher.onMessage(again.Data, again)

	entry, err := index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	assert.Equal(t, uint64(3), entry.Revision)
}

// Revisions that arrive in order are all applied, and the entry records the revision of the last one
func TestOnMessage_LaterRevisionIsApplied(t *testing.T) {
	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	initialized := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateInitialized)
	running := initialized
	running.State = api.OrchestrationStateRunning
	running.StateTimestamp = initialized.StateTimestamp.Add(time.Second)

	earlier := createNatsMsg(t, initialized)
	earlier.Revision = 7
	later := createNatsMsg(t, running)
	later.Revision = 9

	watcher.onMessage(earlier.Data, earlier)
	entry, err := index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, uint64(7), entry.Revision)

	watcher.onMessage(later.Data, later)
	entry, err = index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	assert.Equal(t, uint64(9), entry.Revision)
}

// An entry written before revisions were recorded has no revision. The next update is applied, and records its revision.
func TestOnMessage_EntryWithoutRevisionIsUpdated(t *testing.T) {
	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	initialized := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateInitialized)
	_, err := index.Create(context.Background(), convertToEntry(initialized))
	require.NoError(t, err)

	running := initialized
	running.State = api.OrchestrationStateRunning
	running.StateTimestamp = initialized.StateTimestamp.Add(time.Second)
	msg := createNatsMsg(t, running)
	msg.Revision = 2
	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	assert.Equal(t, uint64(2), entry.Revision)
}

// Every activity step writes a new revision of the orchestration. A revision that has the state and state timestamp of the
// entry is not written to the index, also when the index has rounded the timestamp to microseconds as Postgres does.
func TestOnMessage_RevisionWithoutStateChangeIsNotWritten(t *testing.T) {
	stateTimestamp := time.Date(2026, 7, 1, 23, 30, 0, 0, time.FixedZone("", 2*60*60))

	for name, nanoseconds := range map[string]time.Duration{
		"whole microseconds":       123456000,
		"nanoseconds rounded down": 123456499,
		"nanoseconds rounded up":   123456789,
	} {
		t.Run(name, func(t *testing.T) {
			index := &postgresTimeIndex{EntityStore: createTestStore(t)}
			watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

			running := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
			running.StateTimestamp = stateTimestamp.Add(nanoseconds)
			for revision := uint64(1); revision <= 4; revision++ {
				msg := createNatsMsg(t, running)
				msg.Revision = revision
				watcher.onMessage(msg.Data, msg)
				assert.Equal(t, 1, msg.AckCalls)
			}
			assert.Equal(t, 1, index.creates)
			assert.Zero(t, index.updates, "a revision that changes nothing should not be written")

			// the next change of the state is still applied
			completed := running
			completed.State = api.OrchestrationStateCompleted
			completed.StateTimestamp = running.StateTimestamp.Add(time.Second)
			msg := createNatsMsg(t, completed)
			msg.Revision = 5
			watcher.onMessage(msg.Data, msg)
			assert.Equal(t, 1, index.updates)

			entry, err := index.FindByID(context.Background(), "default.orch-1")
			require.NoError(t, err)
			assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
			assert.Equal(t, uint64(5), entry.Revision)
		})
	}
}

// Handle malformed JSON gracefully
func TestOnMessage_MalformedJSON(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	msg := NewMockMessage([]byte("invalid json"))

	watcher.onMessage(msg.Data, msg)

	// Should not crash, message handling completed
	ctx := context.Background()
	_, err := index.FindByID(ctx, "")
	// Entry should not exist, error is expected
	assert.Error(t, err)
}

// Don't update if current state equals new state
func TestOnMessage_UpdateWhenStateUnchangedTimestampDifferent(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	// Create initial entry in Running state
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	initialTime := time.Now()
	orch1.StateTimestamp = initialTime
	entry1 := convertToEntry(orch1)
	_, err := index.Create(ctx, entry1)
	require.NoError(t, err)

	// Update with same state but different timestamp
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	orch2.StateTimestamp = time.Now().Add(1 * time.Second)
	msg := createNatsMsg(t, orch2)

	watcher.onMessage(msg.Data, msg)

	// Verify state timestamp didn't change
	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.True(t, entry.StateTimestamp.Equal(orch2.StateTimestamp))
}

// Don't update if already in Completed state
func TestOnMessage_IgnoreUpdatesWhenCompleted(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	// Create entry in Completed state
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateCompleted)
	completedTime := time.Now()
	orch1.StateTimestamp = completedTime
	entry1 := convertToEntry(orch1)
	_, err := index.Create(ctx, entry1)
	require.NoError(t, err)

	// Try to update to Running state (out of order message)
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	orch2.StateTimestamp = time.Now().Add(-10 * time.Second)
	msg := createNatsMsg(t, orch2)

	watcher.onMessage(msg.Data, msg)

	// Verify state remains Completed
	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
}

// Update if new state is Errored and current state is not Errored
func TestOnMessage_ErroredStateUpdate(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.Anything).Return(&api.Orchestration{}, nil)
	manager := mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{}, nil)
	watcher := createTestWatcher(index, trxContext, pManager, &manager)

	ctx := context.Background()

	// Create entry in Running state
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	runningTime := time.Now()
	orch1.StateTimestamp = runningTime
	entry1 := convertToEntry(orch1)
	_, err := index.Create(ctx, entry1)
	require.NoError(t, err)

	// Try to update to Errored state
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateErrored)
	orch2.StateTimestamp = time.Now()
	msg := createNatsMsg(t, orch2)

	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateErrored, entry.State)
}

func TestOnMessage_CompensationReferencesFailedOrchestration(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
		return manifest.OrchestrationType == "test.rollback" &&
			manifest.CorrelationID == "corr-1" &&
			manifest.CompensatedManifestID == "orch-1" &&
			manifest.ID == CompensationID("orch-1")
	})).Return(&api.Orchestration{}, nil).Once()
	manager := definitionManagerWithCompensation("TestType", "test.rollback")
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	msg := failOrchestration(t, index, watcher, createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning))

	pManager.AssertExpectations(t)
	assert.Equal(t, 1, msg.AckCalls)
	assert.Equal(t, 0, msg.NakCalls)
}

// An orchestration that is first seen as errored is indexed and compensated, and only once if the update is repeated
func TestOnMessage_FirstSeenErrored_StartsCompensation(t *testing.T) {
	index := createTestStore(t)
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
		return manifest.OrchestrationType == "test.rollback" &&
			manifest.CorrelationID == "corr-1" &&
			manifest.CompensatedManifestID == "orch-1" &&
			manifest.ID == CompensationID("orch-1")
	})).Return(&api.Orchestration{}, nil).Once()
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, pManager, definitionManagerWithCompensation("TestType", "test.rollback"))

	msg := createNatsMsg(t, createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateErrored))
	watcher.onMessage(msg.Data, msg)
	watcher.onMessage(msg.Data, msg)

	pManager.AssertNumberOfCalls(t, "Start", 1)
	entry, err := index.FindByID(t.Context(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateErrored, entry.State)
	assert.Equal(t, 2, msg.AckCalls)
	assert.Equal(t, 0, msg.NakCalls)
}

// An orchestration that is first seen as errored is only indexed if its definition declares no compensation type
func TestOnMessage_FirstSeenErrored_NoCompensationWithoutCompensationType(t *testing.T) {
	index := createTestStore(t)
	pManager := &mocks.MockProvisionManager{}
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: "TestType", TemplateRef: "template-1"},
	}, nil).Once()
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, pManager, manager)

	msg := createNatsMsg(t, createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateErrored))
	watcher.onMessage(msg.Data, msg)

	pManager.AssertNotCalled(t, "Start", mock.Anything, mock.Anything)
	manager.AssertExpectations(t)
	_, err := index.FindByID(t.Context(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, 1, msg.AckCalls)
}

// The compensation reports to the initiator of the failed orchestration
func TestOnMessage_CompensationUsesReplyToOfFailedOrchestration(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
		return manifest.CompensatedManifestID == "orch-1" && manifest.ReplyTo == "second-manager-response"
	})).Return(&api.Orchestration{}, nil)
	manager := definitionManagerWithCompensation("TestType", "test.rollback")
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	orch := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	orch.ReplyTo = "second-manager-response"
	failOrchestration(t, index, watcher, orch)

	pManager.AssertExpectations(t)
}

// Nobody waits for the response of the compensation if nobody waits for the response of the failed orchestration
func TestOnMessage_CompensationInheritsNoResponse(t *testing.T) {
	for _, noResponse := range []bool{true, false} {
		t.Run(strconv.FormatBool(noResponse), func(t *testing.T) {
			pManager := &mocks.MockProvisionManager{}
			pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
				return manifest.CompensatedManifestID == "orch-1" && manifest.NoResponse == noResponse
			})).Return(&api.Orchestration{}, nil).Once()
			index := createTestStore(t)
			watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, pManager, definitionManagerWithCompensation("TestType", "test.rollback"))

			orch := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
			orch.NoResponse = noResponse
			failOrchestration(t, index, watcher, orch)

			pManager.AssertExpectations(t)
		})
	}
}

// The compensation runs in the namespace of the failed orchestration, with the definitions of that namespace
func TestOnMessage_CompensationUsesNamespaceOfFailedOrchestration(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
		return manifest.CompensatedManifestID == "orch-1" && manifest.Namespace == "second"
	})).Return(&api.Orchestration{}, nil).Once()
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, "second", mock.Anything).Return([]api.OrchestrationDefinition{
		{Namespace: "second", Type: "TestType", TemplateRef: "template-1", CompensationType: "test.rollback"},
	}, nil).Once()
	manager.On("QueryOrchestrationDefinitions", mock.Anything, "second", mock.Anything).Return([]api.OrchestrationDefinition{
		{Namespace: "second", Type: "test.rollback", TemplateRef: "template-1"},
	}, nil).Once()
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	orch := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	orch.Namespace = "second"
	msg := failOrchestration(t, index, watcher, orch)

	pManager.AssertExpectations(t)
	manager.AssertExpectations(t)
	assert.Equal(t, 1, msg.AckCalls)
}

// The index entry carries the namespace of the orchestration, and an orchestration without one is in the default
// namespace
func TestOnMessage_EntryNamespace(t *testing.T) {
	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	// the same orchestration ID in two namespaces makes two entries
	second := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	second.Namespace = "second"
	msg := createNatsMsg(t, second)
	watcher.onMessage(msg.Data, msg)
	legacy := createWatcherOrchestration("orch-1", "corr-2", api.OrchestrationStateRunning)
	msg = createNatsMsg(t, legacy)
	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(context.Background(), "second.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "second", entry.Namespace)
	assert.Equal(t, "orch-1", entry.ID)
	assert.Equal(t, "corr-1", entry.CorrelationID)
	entry, err = index.FindByID(context.Background(), "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, model.DefaultNamespace, entry.Namespace)
	assert.Equal(t, "corr-2", entry.CorrelationID)
}

// A failed orchestration whose definition declares no compensation type is not compensated
func TestOnMessage_NoCompensationWithoutCompensationType(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: "TestType", TemplateRef: "template-1"},
	}, nil).Once()
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	msg := failOrchestration(t, index, watcher, createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning))

	pManager.AssertNotCalled(t, "Start", mock.Anything, mock.Anything)
	manager.AssertExpectations(t)
	assert.Equal(t, 1, msg.AckCalls)
	assert.Equal(t, 0, msg.NakCalls)
}

// A failed orchestration is not compensated if its template contains no definition of the declared compensation type
func TestOnMessage_NoCompensationWhenCompensationDefinitionMissing(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: "TestType", TemplateRef: "template-1", CompensationType: "test.rollback"},
	}, nil).Once()
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{}, nil).Once()
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	msg := failOrchestration(t, index, watcher, createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning))

	pManager.AssertNotCalled(t, "Start", mock.Anything, mock.Anything)
	assert.Equal(t, 1, msg.AckCalls)
}

// A failed compensation orchestration is not compensated again unless its own definition declares a compensation type
func TestOnMessage_FailedCompensationNotCompensatedWithoutCompensationType(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: "test.rollback", TemplateRef: "template-1"},
	}, nil).Once()
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	compensation := createWatcherOrchestration(CompensationID("orch-1"), "corr-1", api.OrchestrationStateRunning)
	compensation.OrchestrationType = "test.rollback"
	compensation.DefinitionID = "test.rollback"
	msg := failOrchestration(t, index, watcher, compensation)

	pManager.AssertNotCalled(t, "Start", mock.Anything, mock.Anything)
	assert.Equal(t, 1, msg.AckCalls)
}

// A failed compensation orchestration is compensated when its own definition declares a compensation type
func TestOnMessage_FailedCompensationCompensatedWithCompensationType(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.MatchedBy(func(manifest *model.OrchestrationManifest) bool {
		return manifest.OrchestrationType == "test.cleanup" &&
			manifest.ID == CompensationID(CompensationID("orch-1")) &&
			manifest.CompensatedManifestID == CompensationID("orch-1")
	})).Return(&api.Orchestration{}, nil).Once()
	manager := definitionManagerWithCompensation("test.rollback", "test.cleanup")
	watcher := createTestWatcher(index, trxContext, pManager, manager)

	compensation := createWatcherOrchestration(CompensationID("orch-1"), "corr-1", api.OrchestrationStateRunning)
	compensation.OrchestrationType = "test.rollback"
	compensation.DefinitionID = "test.rollback"
	failOrchestration(t, index, watcher, compensation)

	pManager.AssertExpectations(t)
}

// Compensation should fail if there are too many compensation orchestration defs
func TestOnMessage_ErrorWhenTooManyCompensationOrchs(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	pManager := &mocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.Anything).Return(&api.Orchestration{}, nil)
	manager := mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{},
		{},
	}, nil)
	watcher := createTestWatcher(index, trxContext, pManager, &manager)

	ctx := context.Background()

	// Create entry in Running state
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	runningTime := time.Now()
	orch1.StateTimestamp = runningTime
	entry1 := convertToEntry(orch1)
	_, err := index.Create(ctx, entry1)
	require.NoError(t, err)

	// Try to update to Errored state
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateErrored)
	orch2.StateTimestamp = time.Now()
	msg := createNatsMsg(t, orch2)

	watcher.onMessage(msg.Data, msg)

	// The no-op transaction context does not roll back, so the index keeps the update, but the message is rejected
	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateErrored, entry.State)
	assert.Equal(t, 1, msg.NakCalls, "the update should be redelivered when the compensation cannot be started")
	assert.Equal(t, 0, msg.AckCalls)
}

// Create multiple independent entries
func TestOnMessage_CreateMultipleEntries(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	msg1 := createNatsMsg(t, orch1)
	watcher.onMessage(msg1.Data, msg1)

	orch2 := createWatcherOrchestration("orch-2", "corr-2", api.OrchestrationStateRunning)
	msg2 := createNatsMsg(t, orch2)
	watcher.onMessage(msg2.Data, msg2)

	orch3 := createWatcherOrchestration("orch-3", "corr-3", api.OrchestrationStateRunning)
	msg3 := createNatsMsg(t, orch3)
	watcher.onMessage(msg3.Data, msg3)

	// Verify all entries exist
	entry1, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "corr-1", entry1.CorrelationID)

	entry2, err := index.FindByID(ctx, "default.orch-2")
	require.NoError(t, err)
	assert.Equal(t, "corr-2", entry2.CorrelationID)

	entry3, err := index.FindByID(ctx, "default.orch-3")
	require.NoError(t, err)
	assert.Equal(t, "corr-3", entry3.CorrelationID)
}

// Entry has correct metadata after creation
func TestOnMessage_CorrectMetadataAfterCreate(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	now := time.Now()
	orch := api.Orchestration{
		ID:                "orch-1",
		CorrelationID:     "corr-1",
		State:             api.OrchestrationStateRunning,
		StateTimestamp:    now,
		CreatedTimestamp:  now.Add(-1 * time.Minute),
		OrchestrationType: "TestWorkflow",
		Steps:             []api.OrchestrationStep{},
		ProcessingData:    map[string]any{"key": "value"},
		OutputData:        map[string]any{},
		Completed:         map[string]struct{}{},
	}
	msg := createNatsMsg(t, orch)

	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "orch-1", entry.ID)
	assert.Equal(t, "corr-1", entry.CorrelationID)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	assert.Equal(t, now.Unix(), entry.StateTimestamp.Unix())
	assert.Equal(t, now.Add(-1*time.Minute).Unix(), entry.CreatedTimestamp.Unix())
	assert.Equal(t, model.OrchestrationType("TestWorkflow"), entry.OrchestrationType)
}

// Transition from Initialized to Running to Completed
func TestOnMessage_StateTransitionSequence(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	// Step 1: Create in Initialized state
	orch1 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateInitialized)
	msg1 := createNatsMsg(t, orch1)
	watcher.onMessage(msg1.Data, msg1)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateInitialized, entry.State)

	// Step 2: Transition to Running
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	orch2.StateTimestamp = time.Now().Add(1 * time.Second)
	msg2 := createNatsMsg(t, orch2)
	watcher.onMessage(msg2.Data, msg2)

	entry, err = index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)

	// Step 3: Transition to Completed
	orch3 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateCompleted)
	orch3.StateTimestamp = time.Now().Add(2 * time.Second)
	msg3 := createNatsMsg(t, orch3)
	watcher.onMessage(msg3.Data, msg3)

	entry, err = index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
}

// Multiple state transitions for same orchestration
func TestOnMessage_MultipleUpdatesToSameEntry(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	baseTime := time.Now()

	// Multiple state changes
	states := []api.OrchestrationState{
		api.OrchestrationStateInitialized,
		api.OrchestrationStateRunning,
		api.OrchestrationStateCompleted,
	}

	for i, state := range states {
		orch := createWatcherOrchestration("orch-1", "corr-1", state)
		orch.StateTimestamp = baseTime.Add(time.Duration(i) * time.Second)
		msg := createNatsMsg(t, orch)
		watcher.onMessage(msg.Data, msg)
	}

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
}

// Correlation ID is preserved
func TestOnMessage_CorrelationIDPreserved(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	orch := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateRunning)
	msg := createNatsMsg(t, orch)
	watcher.onMessage(msg.Data, msg)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "corr-1", entry.CorrelationID)
}

// Verify entry properties preserved across updates
func TestOnMessage_EntryPropertiesPreserved(t *testing.T) {
	index := createTestStore(t)
	trxContext := &store.NoOpTransactionContext{}
	watcher := createTestWatcher(index, trxContext, &mocks.MockProvisionManager{}, &mocks.MockDefinitionManager{})

	ctx := context.Background()

	createdTime := time.Now().Add(-10 * time.Minute)

	orch1 := api.Orchestration{
		ID:                "orch-1",
		CorrelationID:     "corr-1",
		State:             api.OrchestrationStateRunning,
		StateTimestamp:    time.Now(),
		CreatedTimestamp:  createdTime,
		OrchestrationType: "MyWorkflow",
		Steps:             []api.OrchestrationStep{},
		ProcessingData:    map[string]any{},
		OutputData:        map[string]any{},
		Completed:         map[string]struct{}{},
	}
	msg1 := createNatsMsg(t, orch1)
	watcher.onMessage(msg1.Data, msg1)

	// Update with different state
	orch2 := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateCompleted)
	orch2.CreatedTimestamp = createdTime
	orch2.OrchestrationType = "MyWorkflow"
	msg2 := createNatsMsg(t, orch2)
	watcher.onMessage(msg2.Data, msg2)

	entry, err := index.FindByID(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "corr-1", entry.CorrelationID)
	assert.Equal(t, model.OrchestrationType("MyWorkflow"), entry.OrchestrationType)
	assert.Equal(t, createdTime.Unix(), entry.CreatedTimestamp.Unix())
	assert.Equal(t, api.OrchestrationStateCompleted, entry.State)
}

// postgresTimeIndex is an index that counts its writes and keeps the state timestamp as Postgres does: in UTC and rounded
// to microseconds
type postgresTimeIndex struct {
	store.EntityStore[*api.OrchestrationEntry]
	creates int
	updates int
}

func (i *postgresTimeIndex) Create(ctx context.Context, entry *api.OrchestrationEntry) (*api.OrchestrationEntry, error) {
	i.creates++
	entry.StateTimestamp = entry.StateTimestamp.UTC().Round(time.Microsecond)
	return i.EntityStore.Create(ctx, entry)
}

func (i *postgresTimeIndex) Update(ctx context.Context, entry *api.OrchestrationEntry) error {
	i.updates++
	entry.StateTimestamp = entry.StateTimestamp.UTC().Round(time.Microsecond)
	return i.EntityStore.Update(ctx, entry)
}

func createTestStore(t *testing.T) store.EntityStore[*api.OrchestrationEntry] {
	return memorystore.NewInMemoryEntityStore[*api.OrchestrationEntry]()
}

func createTestWatcher(index store.EntityStore[*api.OrchestrationEntry], trxContext store.TransactionContext, manager api.ProvisionManager, definitionManager api.DefinitionManager) *OrchestrationIndexWatcher {
	return &OrchestrationIndexWatcher{
		index:             index,
		trxContext:        trxContext,
		monitor:           system.NoopMonitor{},
		provisionManager:  manager,
		definitionManager: definitionManager,
	}
}

func createWatcherOrchestration(id, correlationID string, state api.OrchestrationState) api.Orchestration {
	return api.Orchestration{
		ID:                id,
		CorrelationID:     correlationID,
		State:             state,
		StateTimestamp:    time.Now(),
		CreatedTimestamp:  time.Now().Add(-5 * time.Minute),
		OrchestrationType: "TestType",
		DefinitionID:      "TestType",
		Steps:             []api.OrchestrationStep{},
		ProcessingData:    map[string]any{},
		OutputData:        map[string]any{},
		Completed:         map[string]struct{}{},
	}
}

// definitionManagerWithCompensation returns a definition manager that first returns the definition of the failed
// orchestration, which declares the given compensation type, and then the compensation definition of the same template
func definitionManagerWithCompensation(orchestrationType, compensationType model.OrchestrationType) *mocks.MockDefinitionManager {
	manager := &mocks.MockDefinitionManager{}
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: orchestrationType, TemplateRef: "template-1", CompensationType: compensationType},
	}, nil).Once()
	manager.On("QueryOrchestrationDefinitions", mock.Anything, model.DefaultNamespace, mock.Anything).Return([]api.OrchestrationDefinition{
		{Type: compensationType, TemplateRef: "template-1"},
	}, nil).Once()
	return manager
}

// failOrchestration indexes the given orchestration and then delivers an update that moves it to the errored state
func failOrchestration(t *testing.T, index store.EntityStore[*api.OrchestrationEntry], watcher *OrchestrationIndexWatcher, orch api.Orchestration) *MockMessage {
	_, err := index.Create(context.Background(), convertToEntry(orch))
	require.NoError(t, err)

	orch.State = api.OrchestrationStateErrored
	orch.StateTimestamp = time.Now().Add(time.Second)
	msg := createNatsMsg(t, orch)
	watcher.onMessage(msg.Data, msg)
	return msg
}

func createNatsMsg(t *testing.T, orch api.Orchestration) *MockMessage {
	data, err := json.Marshal(orch)
	require.NoError(t, err)
	return NewMockMessage(data)
}
