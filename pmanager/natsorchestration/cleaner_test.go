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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/natsfixtures"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRetention = 30 * 24 * time.Hour

// The timestamps are days away from the cutoff, since the in-memory index compares them as text
func longAgo() time.Time  { return time.Now().UTC().Add(-2 * testRetention) }
func recently() time.Time { return time.Now().UTC().Add(-testRetention / 2) }

// fakeStates holds the stored orchestrations in memory. The revision of every entry is 7.
type fakeStates struct {
	values    map[string][]byte
	removed   []string
	getErr    error
	removeErr error
	onGet     func(ctx context.Context)
}

func (f *fakeStates) get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if f.onGet != nil {
		f.onGet(ctx)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if f.getErr != nil {
		return nil, f.getErr
	}
	value, ok := f.values[key]
	if !ok {
		return nil, jetstream.ErrKeyNotFound
	}
	return revisionEntry{panicTestEntry: panicTestEntry{value: value}, revision: 7}, nil
}

func (f *fakeStates) remove(_ context.Context, key string, revision uint64) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	if revision != 7 {
		return fmt.Errorf("unexpected revision %d", revision)
	}
	delete(f.values, key)
	f.removed = append(f.removed, key)
	return nil
}

// sortedIndex returns the pages in the order of the entry keys, as the Postgres store does. The order of the in-memory
// store changes with every query.
type sortedIndex struct {
	store.EntityStore[*api.OrchestrationEntry]
	deleteErr error
}

func (s *sortedIndex) FindByPredicatePaginated(ctx context.Context, predicate query.Predicate, opts store.PaginationOptions) iter.Seq2[*api.OrchestrationEntry, error] {
	return func(yield func(*api.OrchestrationEntry, error) bool) {
		var all []*api.OrchestrationEntry
		for entry, err := range s.FindByPredicate(ctx, predicate) {
			if err != nil {
				yield(nil, err)
				return
			}
			all = append(all, entry)
		}
		slices.SortFunc(all, func(a, b *api.OrchestrationEntry) int { return cmp.Compare(a.GetID(), b.GetID()) })
		start := min(opts.Offset, int64(len(all)))
		end := min(start+opts.Limit, int64(len(all)))
		for _, entry := range all[start:end] {
			if !yield(entry, nil) {
				return
			}
		}
	}
}

func (s *sortedIndex) Delete(ctx context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.EntityStore.Delete(ctx, id)
}

type cleanerTest struct {
	cleaner *orchestrationCleaner
	index   *sortedIndex
	states  *fakeStates
}

func newCleanerTest(t *testing.T) *cleanerTest {
	index := &sortedIndex{EntityStore: createTestStore(t)}
	states := &fakeStates{values: map[string][]byte{}}
	return &cleanerTest{
		index:  index,
		states: states,
		cleaner: &orchestrationCleaner{
			index:      index,
			trxContext: store.NoOpTransactionContext{},
			states:     states,
			monitor:    system.NoopMonitor{},
			retention:  testRetention,
		},
	}
}

func cleanerOrchestration(namespace string, id string, state api.OrchestrationState, timestamp time.Time) api.Orchestration {
	orchestration := createWatcherOrchestration(id, "corr-1", state)
	orchestration.Namespace = namespace
	orchestration.StateTimestamp = timestamp
	return orchestration
}

func (c *cleanerTest) addEntry(t *testing.T, orchestration api.Orchestration) string {
	t.Helper()
	entry := convertToEntry(orchestration)
	_, err := c.index.Create(t.Context(), entry)
	require.NoError(t, err)
	return entry.GetID()
}

func (c *cleanerTest) addState(t *testing.T, orchestration api.Orchestration) {
	t.Helper()
	data, err := json.Marshal(orchestration)
	require.NoError(t, err)
	c.states.values[api.OrchestrationKey(orchestration.Namespace, orchestration.ID)] = data
}

// add stores the orchestration and its index entry and returns their key
func (c *cleanerTest) add(t *testing.T, namespace string, id string, state api.OrchestrationState, timestamp time.Time) string {
	t.Helper()
	orchestration := cleanerOrchestration(namespace, id, state, timestamp)
	c.addState(t, orchestration)
	return c.addEntry(t, orchestration)
}

func (c *cleanerTest) run(t *testing.T) (int, error) {
	t.Helper()
	return c.cleaner.removeFinished(t.Context(), time.Now().UTC().Add(-testRetention))
}

func (c *cleanerTest) assertRemoved(t *testing.T, key string) {
	t.Helper()
	assert.NotContains(t, c.states.values, key)
	c.assertIndexed(t, key, false)
}

func (c *cleanerTest) assertKept(t *testing.T, key string) {
	t.Helper()
	assert.Contains(t, c.states.values, key)
	c.assertIndexed(t, key, true)
}

func (c *cleanerTest) assertIndexed(t *testing.T, key string, expected bool) {
	t.Helper()
	exists, err := c.index.Exists(t.Context(), key)
	require.NoError(t, err)
	assert.Equal(t, expected, exists, "index entry of %s", key)
}

func TestCleaner_RemovesOnlyOrchestrationsThatFinishedBeforeTheCutoff(t *testing.T) {
	c := newCleanerTest(t)
	completed := c.add(t, "", "completed", api.OrchestrationStateCompleted, longAgo())
	errored := c.add(t, "", "errored", api.OrchestrationStateErrored, longAgo())
	otherNamespace := c.add(t, "second", "completed", api.OrchestrationStateCompleted, longAgo())
	kept := []string{
		c.add(t, "", "initialized", api.OrchestrationStateInitialized, longAgo()),
		c.add(t, "", "running", api.OrchestrationStateRunning, longAgo()),
		c.add(t, "", "recently-completed", api.OrchestrationStateCompleted, recently()),
		c.add(t, "", "recently-errored", api.OrchestrationStateErrored, recently()),
	}

	removed, err := c.run(t)

	require.NoError(t, err)
	assert.Equal(t, 3, removed)
	for _, key := range []string{completed, errored, otherNamespace} {
		c.assertRemoved(t, key)
	}
	for _, key := range kept {
		c.assertKept(t, key)
	}
}

func TestCleaner_RemovesIndexEntryWithoutState(t *testing.T) {
	c := newCleanerTest(t)
	key := c.addEntry(t, cleanerOrchestration("", "orch-1", api.OrchestrationStateCompleted, longAgo()))

	removed, err := c.run(t)

	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	assert.Empty(t, c.states.removed)
	c.assertIndexed(t, key, false)
}

// The index reports an old, finished orchestration in every case, but the state says something else
func TestCleaner_StateDecides(t *testing.T) {
	tests := []struct {
		name      string
		state     api.OrchestrationState
		timestamp time.Time
	}{
		{"the ID is used by a running orchestration", api.OrchestrationStateRunning, longAgo()},
		{"the ID is used by an orchestration that finished recently", api.OrchestrationStateCompleted, recently()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCleanerTest(t)
			key := c.addEntry(t, cleanerOrchestration("", "orch-1", api.OrchestrationStateCompleted, longAgo()))
			c.addState(t, cleanerOrchestration("", "orch-1", tt.state, tt.timestamp))

			removed, err := c.run(t)

			require.NoError(t, err)
			assert.Zero(t, removed)
			c.assertKept(t, key)
		})
	}
}

func TestCleaner_SkipsStateThatCannotBeRead(t *testing.T) {
	c := newCleanerTest(t)
	broken := c.addEntry(t, cleanerOrchestration("", "broken", api.OrchestrationStateCompleted, longAgo()))
	c.states.values[broken] = []byte("not json")
	valid := c.add(t, "", "valid", api.OrchestrationStateCompleted, longAgo())

	removed, err := c.run(t)

	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	c.assertKept(t, broken)
	c.assertRemoved(t, valid)
}

func TestCleaner_NatsErrorEndsPassAndKeepsIndexEntries(t *testing.T) {
	failures := map[string]func(*fakeStates){
		"reading the state":  func(f *fakeStates) { f.getErr = errors.New("no responders") },
		"removing the state": func(f *fakeStates) { f.removeErr = errors.New("no responders") },
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			c := newCleanerTest(t)
			calls := 0
			c.states.onGet = func(context.Context) { calls++ }
			keys := []string{
				c.add(t, "", "orch-1", api.OrchestrationStateCompleted, longAgo()),
				c.add(t, "", "orch-2", api.OrchestrationStateCompleted, longAgo()),
			}
			fail(c.states)

			removed, err := c.run(t)

			require.ErrorContains(t, err, "no responders")
			assert.Zero(t, removed)
			assert.Equal(t, 1, calls, "the pass should end at the first error")
			for _, key := range keys {
				c.assertKept(t, key)
			}
		})
	}
}

// The index entry is left behind if only the state could be removed. The next pass removes it.
func TestCleaner_NextPassRemovesIndexEntryThatWasLeft(t *testing.T) {
	c := newCleanerTest(t)
	key := c.add(t, "", "orch-1", api.OrchestrationStateCompleted, longAgo())

	c.index.deleteErr = errors.New("database unavailable")
	_, err := c.run(t)
	require.ErrorContains(t, err, "database unavailable")
	c.assertIndexed(t, key, true)

	c.index.deleteErr = nil
	removed, err := c.run(t)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)
	c.assertRemoved(t, key)
}

// Another replica removed the index entry after this one has read it
func TestCleaner_IndexEntryAlreadyRemoved(t *testing.T) {
	c := newCleanerTest(t)
	key := c.add(t, "", "orch-1", api.OrchestrationStateCompleted, longAgo())
	c.index.deleteErr = types.ErrNotFound

	_, err := c.run(t)

	require.NoError(t, err)
	assert.NotContains(t, c.states.values, key)
}

// Every third orchestration is kept, so a page starts behind the ones that were kept before
func TestCleaner_HandlesAllPages(t *testing.T) {
	c := newCleanerTest(t)
	const total = 3*cleanPageSize + 30
	var kept, finished []string
	for i := range total {
		id := fmt.Sprintf("orch-%04d", i)
		if i%3 == 0 {
			kept = append(kept, c.addEntry(t, cleanerOrchestration("", id, api.OrchestrationStateCompleted, longAgo())))
			c.addState(t, cleanerOrchestration("", id, api.OrchestrationStateRunning, longAgo()))
			continue
		}
		finished = append(finished, c.add(t, "", id, api.OrchestrationStateCompleted, longAgo()))
	}

	removed, err := c.run(t)

	require.NoError(t, err)
	assert.Equal(t, len(finished), removed)
	for _, key := range finished {
		c.assertRemoved(t, key)
	}
	for _, key := range kept {
		c.assertKept(t, key)
	}
}

// A pass ends even if a whole page is kept
func TestCleaner_EndsWhenEverythingIsKept(t *testing.T) {
	c := newCleanerTest(t)
	calls := 0
	c.states.onGet = func(context.Context) { calls++ }
	for i := range 2 * cleanPageSize {
		id := fmt.Sprintf("orch-%04d", i)
		c.addEntry(t, cleanerOrchestration("", id, api.OrchestrationStateCompleted, longAgo()))
		c.addState(t, cleanerOrchestration("", id, api.OrchestrationStateRunning, longAgo()))
	}

	removed, err := c.run(t)

	require.NoError(t, err)
	assert.Zero(t, removed)
	assert.Equal(t, 2*cleanPageSize, calls)
}

// The state is removed from the stream that backs the bucket without leaving a marker, and its ID can be used again
func TestCleaner_RemovesStateFromBucket(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	c := newCleanerTest(t)
	c.cleaner.states = &kvOrchestrationStates{client: nt.Client, bucket: bucket}
	client := natsclient.NewMsgClient(nt.Client)

	old := cleanerOrchestration("", "orch-1", api.OrchestrationStateCompleted, longAgo())
	// the key of the other orchestration starts with the key of the removed one
	other := cleanerOrchestration("", "orch-10", api.OrchestrationStateCompleted, recently())
	oldKey, otherKey := c.addEntry(t, old), c.addEntry(t, other)
	storeOrchestration(t, ctx, client, &old)
	storeOrchestration(t, ctx, client, &other)

	removed, err := c.run(t)
	require.NoError(t, err)
	assert.Equal(t, 1, removed)

	_, err = nt.Client.KVStore.Get(ctx, oldKey)
	require.ErrorIs(t, err, jetstream.ErrKeyNotFound)
	_, err = nt.Client.KVStore.Get(ctx, otherKey)
	require.NoError(t, err)
	stream, err := natsclient.GetExistingStream(ctx, nt.Client, "KV_"+bucket)
	require.NoError(t, err)
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter("$KV."+bucket+".>"))
	require.NoError(t, err)
	assert.Equal(t, map[string]uint64{"$KV." + bucket + "." + otherKey: 1}, info.State.Subjects)

	c.assertIndexed(t, oldKey, false)
	c.assertIndexed(t, otherKey, true)

	// revision 0 only succeeds for a key that does not exist
	storeOrchestration(t, ctx, client, &old)
}

// An update that was written after the state was read is not removed
func TestKVOrchestrationStates_RemoveKeepsNewerRevision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)
	states := &kvOrchestrationStates{client: nt.Client, bucket: bucket}

	read, err := nt.Client.KVStore.Put(ctx, "default.orch-1", []byte("read"))
	require.NoError(t, err)
	newer, err := nt.Client.KVStore.Put(ctx, "default.orch-1", []byte("newer"))
	require.NoError(t, err)

	require.NoError(t, states.remove(ctx, "default.orch-1", read))
	entry, err := states.get(ctx, "default.orch-1")
	require.NoError(t, err)
	assert.Equal(t, "newer", string(entry.Value()))

	require.NoError(t, states.remove(ctx, "default.orch-1", newer))
	_, err = states.get(ctx, "default.orch-1")
	assert.ErrorIs(t, err, jetstream.ErrKeyNotFound)
}

func TestRetentionFromConfig(t *testing.T) {
	tests := []struct {
		name     string
		value    any // nil if the key is not set
		expected time.Duration
		err      string
	}{
		{name: "not set", expected: 720 * time.Hour},
		{name: "a duration", value: "36h", expected: 36 * time.Hour},
		{name: "zero", value: "0", expected: 0},
		{name: "zero as a number", value: 0, expected: 0},
		{name: "negative", value: "-1h", err: "invalid orchestration.retention: must not be negative"},
		{name: "not a duration", value: "30d", err: "invalid orchestration.retention"},
		{name: "a number without a unit", value: "720", err: "invalid orchestration.retention"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := viper.New()
			if tt.value != nil {
				config.Set(RetentionKey, tt.value)
			}

			retention, err := retentionFromConfig(config)

			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, retention)
		})
	}
}

// An invalid retention fails the start before the assembly connects to NATS
func TestOrchestratorAssembly_InvalidRetentionFailsInit(t *testing.T) {
	config := viper.New()
	config.Set(RetentionKey, "30 days")
	assembly := NewOrchestratorServiceAssembly(natsclient.ClientConfig{}, testStream)

	err := assembly.Init(&system.InitContext{StartContext: system.StartContext{
		Registry: system.NewServiceRegistry(), LogMonitor: system.NoopMonitor{}, Config: config}})

	require.ErrorContains(t, err, "invalid orchestration.retention")
}

// The first pass runs right after the start. Finalize cancels it and waits for its end.
func TestOrchestratorAssembly_FinalizeStopsRunningCleaner(t *testing.T) {
	c := newCleanerTest(t)
	key := c.add(t, "", "orch-1", api.OrchestrationStateCompleted, longAgo())
	running := make(chan struct{})
	ended := false
	c.states.onGet = func(ctx context.Context) {
		close(running)
		<-ctx.Done()
		ended = true
	}
	assembly := &natsOrchestratorServiceAssembly{cleaner: c.cleaner}
	c.cleaner.start()
	select {
	case <-running:
	case <-time.After(processTimeout):
		t.Fatal("the first pass did not start")
	}

	require.NoError(t, assembly.Finalize())

	assert.True(t, ended, "Finalize should wait for the running pass")
	c.assertKept(t, key)
}

func TestOrchestratorAssembly_FinalizeWithoutStart(t *testing.T) {
	assert.NoError(t, (&natsOrchestratorServiceAssembly{}).Finalize())
}

func TestOrchestratorAssembly_ZeroRetentionStartsNoCleaner(t *testing.T) {
	assembly := &natsOrchestratorServiceAssembly{retention: 0}

	require.NoError(t, assembly.Start(&system.StartContext{Registry: system.NewServiceRegistry()}))

	assert.Nil(t, assembly.cleaner)
	assert.NoError(t, assembly.Finalize())
}

func TestOrchestratorAssembly_StartRunsCleaner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	const bucket = "cfm-bucket"
	nt, err := natsfixtures.SetupNatsContainer(ctx, bucket)
	require.NoError(t, err)
	defer natsfixtures.TeardownNatsContainer(ctx, nt)

	c := newCleanerTest(t)
	orchestration := cleanerOrchestration("", "orch-1", api.OrchestrationStateErrored, longAgo())
	key := c.addEntry(t, orchestration)
	storeOrchestration(t, ctx, natsclient.NewMsgClient(nt.Client), &orchestration)

	registry := system.NewServiceRegistry()
	registry.Register(api.OrchestrationIndexKey, store.EntityStore[*api.OrchestrationEntry](c.index))
	registry.Register(store.TransactionContextKey, store.TransactionContext(store.NoOpTransactionContext{}))
	assembly := &natsOrchestratorServiceAssembly{
		clientConfig: natsclient.ClientConfig{Bucket: bucket},
		natsClient:   nt.Client,
		retention:    testRetention,
	}

	require.NoError(t, assembly.Start(&system.StartContext{Registry: registry, LogMonitor: system.NoopMonitor{}}))

	require.Eventually(t, func() bool {
		exists, err := c.index.Exists(ctx, key)
		return err == nil && !exists
	}, processTimeout, 20*time.Millisecond, "the first pass should run right after the start")
	require.NoError(t, assembly.Finalize())
	_, err = nt.Client.KVStore.Get(ctx, key)
	assert.ErrorIs(t, err, jetstream.ErrKeyNotFound)
}
