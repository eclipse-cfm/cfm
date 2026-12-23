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
	"fmt"
	"time"

	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/spf13/viper"
)

const (
	// RetentionKey is the configuration key of the time after which a finished orchestration is removed, for example
	// "720h". The value "0" keeps finished orchestrations forever.
	RetentionKey = "orchestration.retention"

	// DefaultRetention is how long a finished orchestration is kept if RetentionKey is not set.
	DefaultRetention = 30 * 24 * time.Hour

	// cleanInterval is the time between two passes of the cleaner.
	cleanInterval = time.Hour

	// cleanPageSize is how many index entries the cleaner reads at once.
	cleanPageSize = 100
)

// retentionFromConfig returns the retention configured under RetentionKey, or DefaultRetention if the key is not set. Zero
// switches the clean-up off. A value that is not a duration is an error, so that a typo does not switch it off as well.
func retentionFromConfig(config *viper.Viper) (time.Duration, error) {
	if !config.IsSet(RetentionKey) {
		return DefaultRetention, nil
	}
	retention, err := time.ParseDuration(config.GetString(RetentionKey))
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", RetentionKey, err)
	}
	if retention < 0 {
		return 0, fmt.Errorf("invalid %s: must not be negative", RetentionKey)
	}
	return retention, nil
}

// orchestrationStates gives the cleaner access to the stored orchestrations. It is kept apart from natsclient.MsgClient,
// which other components implement.
type orchestrationStates interface {
	// get returns the entry of the key, or jetstream.ErrKeyNotFound if there is none
	get(ctx context.Context, key string) (jetstream.KeyValueEntry, error)
	// remove removes the entry of the key up to and including the given revision
	remove(ctx context.Context, key string, revision uint64) error
}

// kvOrchestrationStates accesses the orchestrations in the KV bucket.
type kvOrchestrationStates struct {
	client *natsclient.NatsClient
	bucket string
}

func (s *kvOrchestrationStates) get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	return s.client.KVStore.Get(ctx, key)
}

// remove purges the subject of the key from the stream that backs the bucket. Deleting or purging the key through the KV
// API would leave a marker message for every key, so the bucket would still grow.
func (s *kvOrchestrationStates) remove(ctx context.Context, key string, revision uint64) error {
	stream, err := natsclient.GetExistingStream(ctx, s.client, "KV_"+s.bucket)
	if err != nil {
		return err
	}
	// the sequence itself is not purged, only the messages before it
	return stream.Purge(ctx,
		jetstream.WithPurgeSubject("$KV."+s.bucket+"."+key),
		jetstream.WithPurgeSequence(revision+1))
}

// orchestrationCleaner removes the orchestrations of all namespaces that have been completed or errored for longer than the
// retention, both their state in the KV bucket and their entry in the index.
//
// The two are removed together. The state de-duplicates manifests, so once it is gone an orchestration with the same ID can
// be started. An index entry in a terminal state that outlives it would hide the new orchestration, see skipUpdate.
//
// Every PM replica runs a cleaner. Their passes may overlap, so an orchestration that is already gone is not an error.
type orchestrationCleaner struct {
	index      store.EntityStore[*api.OrchestrationEntry]
	trxContext store.TransactionContext
	states     orchestrationStates
	monitor    system.LogMonitor
	retention  time.Duration

	cancel context.CancelFunc
	done   chan struct{} // closed when the last pass has ended
}

// start runs a pass now and then every cleanInterval, until stop is called.
func (c *orchestrationCleaner) start() {
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		ticker := time.NewTicker(cleanInterval)
		defer ticker.Stop()
		for {
			c.clean(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// stop cancels the running pass and waits up to timeout until it has ended. The next pass, also that of another replica,
// removes what is left. It does nothing if the cleaner was not started.
func (c *orchestrationCleaner) stop(timeout time.Duration) error {
	if c == nil || c.cancel == nil {
		return nil
	}
	c.cancel()
	select {
	case <-c.done:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("orchestration clean-up did not end within %s", timeout)
	}
}

// clean runs one pass and logs its outcome. A pass that failed is not repeated before the next interval.
func (c *orchestrationCleaner) clean(ctx context.Context) {
	removed, err := c.removeFinished(ctx, time.Now().UTC().Add(-c.retention))
	if removed > 0 {
		c.monitor.Infof("Removed %d orchestrations that finished more than %s ago", removed, c.retention)
	}
	if err != nil && ctx.Err() == nil {
		c.monitor.Warnf("Failed to remove finished orchestrations, retrying in %s: %v", cleanInterval, err)
	}
}

// removeFinished removes the orchestrations that finished before the cutoff and returns how many it removed. It stops at
// the first error of NATS or of the index.
func (c *orchestrationCleaner) removeFinished(ctx context.Context, cutoff time.Time) (int, error) {
	removed := 0
	skipped := int64(0)
	for {
		// The removed entries are gone from the result, so only the skipped ones have to be passed over
		page, err := c.findFinished(ctx, cutoff, skipped)
		if err != nil {
			return removed, fmt.Errorf("failed to query finished orchestrations: %w", err)
		}
		for _, entry := range page {
			ok, err := c.remove(ctx, entry.GetID(), cutoff)
			if err != nil {
				return removed, fmt.Errorf("failed to remove orchestration %s: %w", entry.GetID(), err)
			}
			if ok {
				removed++
			} else {
				skipped++
			}
		}
		if len(page) < cleanPageSize {
			return removed, nil
		}
	}
}

// finishedBefore selects the index entries of the orchestrations of all namespaces that finished before the cutoff.
func finishedBefore(cutoff time.Time) query.Predicate {
	return query.And(
		query.In("state", api.OrchestrationStateCompleted, api.OrchestrationStateErrored),
		query.Lt("stateTimestamp", cutoff))
}

// findFinished returns a page of index entries. The transaction ends before the entries are handled, so that no database
// connection is held while waiting for NATS.
func (c *orchestrationCleaner) findFinished(ctx context.Context, cutoff time.Time, offset int64) ([]*api.OrchestrationEntry, error) {
	var page []*api.OrchestrationEntry
	err := c.trxContext.Execute(ctx, func(ctx context.Context) error {
		options := store.PaginationOptions{Offset: offset, Limit: cleanPageSize}
		for entry, err := range c.index.FindByPredicatePaginated(ctx, finishedBefore(cutoff), options) {
			if err != nil {
				return err
			}
			page = append(page, entry)
		}
		return nil
	})
	return page, err
}

// remove removes the state and the index entry of an orchestration that the index reports as finished before the cutoff.
// It returns false if the orchestration is kept.
//
// The state decides, not the index entry. The ID may have been used again for an orchestration that is not indexed yet, and
// entries that an earlier version indexed hold their timestamps in its local time, so they can be off by some hours.
func (c *orchestrationCleaner) remove(ctx context.Context, key string, cutoff time.Time) (bool, error) {
	state, err := c.states.get(ctx, key)
	if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
		return false, fmt.Errorf("failed to read its state: %w", err)
	}
	if err == nil {
		var orchestration api.Orchestration
		if err := json.Unmarshal(state.Value(), &orchestration); err != nil {
			c.monitor.Warnf("Not removing orchestration %s, its state cannot be read: %v", key, err)
			return false, nil
		}
		finished := orchestration.State == api.OrchestrationStateCompleted || orchestration.State == api.OrchestrationStateErrored
		if !finished || !orchestration.StateTimestamp.Before(cutoff) {
			return false, nil
		}
		if err := c.states.remove(ctx, key, state.Revision()); err != nil {
			return false, fmt.Errorf("failed to remove its state: %w", err)
		}
	}

	// The state is removed first: if this fails, the entry is found again by the next pass
	err = c.trxContext.Execute(ctx, func(ctx context.Context) error {
		return c.index.Delete(ctx, key)
	})
	if err != nil && !errors.Is(err, types.ErrNotFound) {
		return false, fmt.Errorf("failed to remove its index entry: %w", err)
	}
	return true, nil
}
