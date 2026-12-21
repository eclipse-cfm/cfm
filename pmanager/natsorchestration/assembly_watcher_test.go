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
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	aMocks "github.com/eclipse-cfm/cfm/pmanager/api/mocks"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Two PM replicas share the index watcher consumer: every KV update, including those written before any replica was
// running, is handled exactly once across both replicas.
func TestIndexWatcherConsumer_SharedAcrossReplicasAndCatchesUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	const before, after = 5, 20

	// written while no replica is watching
	for i := range before {
		_, err := nt.Client.KVStore.Put(ctx, fmt.Sprintf("orch-before-%d", i), []byte("{}"))
		require.NoError(t, err)
	}

	var mu sync.Mutex
	handled := map[string]int{}
	perReplica := map[string]int{}

	loopCtx, stopLoops := context.WithCancel(ctx)
	defer stopLoops()
	for _, replica := range []string{"pm-0", "pm-1"} {
		consumer, err := SetupIndexWatcherConsumer(ctx, nt.Client, bucket)
		require.NoError(t, err)
		loop := &natsclient.FetchLoop{}
		go func() {
			_ = loop.Run(loopCtx, consumer, system.NoopMonitor{}, func(_ context.Context, msg jetstream.Msg) {
				mu.Lock()
				handled[msg.Subject()]++
				perReplica[replica]++
				mu.Unlock()
				_ = msg.Ack()
			})
		}()
	}

	for i := range after {
		_, err := nt.Client.KVStore.Put(ctx, fmt.Sprintf("orch-after-%d", i), []byte("{}"))
		require.NoError(t, err)
	}

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(handled) == before+after
	}, processTimeout, 50*time.Millisecond, "every KV update should be handled")

	// give a duplicate delivery a chance to show up
	time.Sleep(500 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	for subject, count := range handled {
		assert.Equal(t, 1, count, "update on %s should be handled by exactly one replica", subject)
	}
	assert.Equal(t, before+after, perReplica["pm-0"]+perReplica["pm-1"])
}

// The consumer limits how often an update is delivered, also when it was created by a version that set no limit
func TestIndexWatcherConsumer_LimitsDeliveries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	// the consumer as it was created before the limit was introduced
	stream, err := natsclient.GetExistingStream(ctx, nt.Client, "KV_"+bucket)
	require.NoError(t, err)
	unlimited, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       IndexWatcherConsumer,
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		FilterSubject: "$KV." + bucket + ".>",
	})
	require.NoError(t, err)
	require.NotEqual(t, watcherMaxDeliver, unlimited.CachedInfo().Config.MaxDeliver)

	consumer, err := SetupIndexWatcherConsumer(ctx, nt.Client, bucket)
	require.NoError(t, err)

	info, err := consumer.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, watcherMaxDeliver, info.Config.MaxDeliver)
}

// An update that the index can never store is dropped: it is delivered once, it does not keep a pending slot of the
// consumer, and the updates of other orchestrations are indexed.
func TestIndexWatcher_UpdateThatCannotBeIndexedIsDropped(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	index := &rejectingIndex{EntityStore: createTestStore(t), rejectedID: "poison"}
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &aMocks.MockProvisionManager{}, &aMocks.MockDefinitionManager{})

	for _, id := range []string{"poison", "valid"} {
		data, err := json.Marshal(createWatcherOrchestration(id, "corr-1", api.OrchestrationStateRunning))
		require.NoError(t, err)
		_, err = nt.Client.KVStore.Put(ctx, api.OrchestrationKey("", id), data)
		require.NoError(t, err)
	}

	consumer, err := SetupIndexWatcherConsumer(ctx, nt.Client, bucket)
	require.NoError(t, err)
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	loop := &natsclient.FetchLoop{}
	go func() {
		_ = loop.Run(loopCtx, consumer, system.NoopMonitor{}, func(_ context.Context, msg jetstream.Msg) {
			watcher.onMessage(msg.Data(), msg)
		})
	}()

	require.Eventually(t, func() bool {
		exists, err := index.Exists(ctx, api.OrchestrationKey("", "valid"))
		return err == nil && exists
	}, processTimeout, 50*time.Millisecond, "the valid orchestration should be indexed")

	require.Eventually(t, func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.NumAckPending == 0 && info.NumPending == 0
	}, processTimeout, 50*time.Millisecond, "the dropped update should not keep a pending slot")

	// give a redelivery a chance to show up
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, int32(1), index.rejections.Load(), "the update should be delivered exactly once")
}

// The entry records the KV revision of the update that wrote it, so that a redelivered earlier update can be told apart
func TestIndexWatcher_EntryRecordsKVRevision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	index := createTestStore(t)
	watcher := createTestWatcher(index, &store.NoOpTransactionContext{}, &aMocks.MockProvisionManager{}, &aMocks.MockDefinitionManager{})

	orchestration := createWatcherOrchestration("orch-1", "corr-1", api.OrchestrationStateInitialized)
	key := api.OrchestrationKey("", orchestration.ID)
	data, err := json.Marshal(orchestration)
	require.NoError(t, err)
	_, err = nt.Client.KVStore.Put(ctx, key, data)
	require.NoError(t, err)

	orchestration.State = api.OrchestrationStateRunning
	orchestration.StateTimestamp = orchestration.StateTimestamp.Add(time.Second)
	data, err = json.Marshal(orchestration)
	require.NoError(t, err)
	revision, err := nt.Client.KVStore.Put(ctx, key, data)
	require.NoError(t, err)

	consumer, err := SetupIndexWatcherConsumer(ctx, nt.Client, bucket)
	require.NoError(t, err)
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	loop := &natsclient.FetchLoop{}
	go func() {
		_ = loop.Run(loopCtx, consumer, system.NoopMonitor{}, func(_ context.Context, msg jetstream.Msg) {
			watcher.onMessage(msg.Data(), msg)
		})
	}()

	require.Eventually(t, func() bool {
		entry, err := index.FindByID(ctx, key)
		return err == nil && entry.Revision == revision
	}, processTimeout, 50*time.Millisecond, "the entry should record the revision of the latest update")

	entry, err := index.FindByID(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, api.OrchestrationStateRunning, entry.State)
}

// An orchestration fails while no watcher is running. The bucket keeps only the latest revision, so the errored state is
// the first one the watcher sees, and the orchestration is still compensated.
func TestIndexWatcher_FailureWhileNotWatchingIsCompensated(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	for _, state := range []api.OrchestrationState{api.OrchestrationStateRunning, api.OrchestrationStateErrored} {
		data, err := json.Marshal(createWatcherOrchestration("orch-1", "corr-1", state))
		require.NoError(t, err)
		_, err = nt.Client.KVStore.Put(ctx, api.OrchestrationKey("", "orch-1"), data)
		require.NoError(t, err)
	}

	started := make(chan string, 10)
	pManager := &aMocks.MockProvisionManager{}
	pManager.On("Start", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		started <- args.Get(1).(*model.OrchestrationManifest).ID
	}).Return(&api.Orchestration{}, nil)
	watcher := createTestWatcher(createTestStore(t), &store.NoOpTransactionContext{}, pManager, definitionManagerWithCompensation("TestType", "test.rollback"))

	consumer, err := SetupIndexWatcherConsumer(ctx, nt.Client, bucket)
	require.NoError(t, err)
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	loop := &natsclient.FetchLoop{}
	go func() {
		_ = loop.Run(loopCtx, consumer, system.NoopMonitor{}, func(_ context.Context, msg jetstream.Msg) {
			watcher.onMessage(msg.Data(), msg)
		})
	}()

	select {
	case id := <-started:
		assert.Equal(t, CompensationID("orch-1"), id)
	case <-ctx.Done():
		t.Fatal("the compensation was not started")
	}
}

// rejectingIndex is an orchestration index that can never store the entry of one orchestration, as a database does for
// a value that is too long for its column.
type rejectingIndex struct {
	store.EntityStore[*api.OrchestrationEntry]
	rejectedID string
	rejections atomic.Int32
}

func (r *rejectingIndex) Create(ctx context.Context, entry *api.OrchestrationEntry) (*api.OrchestrationEntry, error) {
	if entry.ID == r.rejectedID {
		r.rejections.Add(1)
		return nil, fmt.Errorf("failed to create entity: %w", types.ErrInvalidInput)
	}
	return r.EntityStore.Create(ctx, entry)
}
