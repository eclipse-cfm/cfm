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

package sqlstore

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/sqlstore"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewOrchestrationEntryStore_Creation tests store creation
func TestNewOrchestrationEntryStore_Creation(t *testing.T) {
	estore := newOrchestrationEntryStore()

	require.NotNil(t, estore)
	assert.NotNil(t, estore)
}

// TestNewOrchestrationEntryStore_FindByID_Success tests successful orchestration entry retrieval
func TestNewOrchestrationEntryStore_FindByID_Success(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entry := &api.OrchestrationEntry{
		ID:                "orch-entry-1",
		Version:           1,
		CorrelationID:     "correlation-abc-123",
		DefinitionID:      "def-1",
		State:             api.OrchestrationStateInitialized,
		StateTimestamp:    time.Now(),
		CreatedTimestamp:  time.Now(),
		OrchestrationType: model.OrchestrationType("provision"),
	}

	_, err := testDB.Exec(
		"INSERT INTO orchestration_entries (id, orchestration_id, version, correlation_id, definition_id, state, state_timestamp, created_timestamp, orchestration_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		entry.GetID(),
		entry.ID,
		entry.Version,
		entry.CorrelationID,
		entry.DefinitionID,
		entry.State,
		entry.StateTimestamp,
		entry.CreatedTimestamp,
		entry.OrchestrationType,
	)
	require.NoError(t, err)

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	retrieved, err := estore.FindByID(txCtx, entry.GetID())
	require.NoError(t, err)
	assert.NotNil(t, retrieved)
	assert.Equal(t, "orch-entry-1", retrieved.ID)
	assert.Equal(t, int64(1), retrieved.Version)
	assert.Equal(t, "correlation-abc-123", retrieved.CorrelationID)
	assert.Equal(t, api.OrchestrationStateInitialized, retrieved.State)
}

// TestNewOrchestrationEntryStore_FindByID_NotFound tests orchestration entry not found
func TestNewOrchestrationEntryStore_FindByID_NotFound(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	_, err = estore.FindByID(txCtx, "non-existent")
	require.Error(t, err)
	assert.ErrorAs(t, types.ErrNotFound, &err)
}

// TestNewOrchestrationEntryStore_Create tests creating a new orchestration entry
func TestNewOrchestrationEntryStore_Create(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entry := &api.OrchestrationEntry{
		ID:                "orch-entry-new",
		Version:           1,
		CorrelationID:     "correlation-new-123",
		State:             api.OrchestrationStateRunning,
		StateTimestamp:    time.Now(),
		CreatedTimestamp:  time.Now(),
		OrchestrationType: model.OrchestrationType("provision"),
	}

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	created, err := estore.Create(txCtx, entry)
	require.NoError(t, err)
	assert.Equal(t, "orch-entry-new", created.ID)
	assert.Equal(t, int64(1), created.Version)
	assert.Equal(t, "correlation-new-123", created.CorrelationID)
}

// The revision of an entry is stored and read back, also after an update
func TestNewOrchestrationEntryStore_Revision(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entry := &api.OrchestrationEntry{
		ID:                "orch-entry-revision",
		Version:           1,
		CorrelationID:     "correlation-revision",
		State:             api.OrchestrationStateInitialized,
		StateTimestamp:    time.Now(),
		CreatedTimestamp:  time.Now(),
		OrchestrationType: model.OrchestrationType("provision"),
		Revision:          41,
	}

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	_, err = estore.Create(txCtx, entry)
	require.NoError(t, err)
	found, err := estore.FindByID(txCtx, entry.GetID())
	require.NoError(t, err)
	assert.Equal(t, uint64(41), found.Revision)

	found.State = api.OrchestrationStateRunning
	found.Revision = 42
	require.NoError(t, estore.Update(txCtx, found))
	found, err = estore.FindByID(txCtx, entry.GetID())
	require.NoError(t, err)
	assert.Equal(t, uint64(42), found.Revision)
}

// TestNewOrchestrationEntryStore_SearchByStatePredicate tests filtering by state
func TestNewOrchestrationEntryStore_SearchByStatePredicate(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entries := []*api.OrchestrationEntry{
		{
			ID:                "orch-state-1",
			Version:           1,
			CorrelationID:     "corr-state-001",
			State:             api.OrchestrationStateInitialized,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-state-2",
			Version:           1,
			CorrelationID:     "corr-state-002",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("deprovision"),
		},
		{
			ID:                "orch-state-3",
			Version:           1,
			CorrelationID:     "corr-state-003",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-state-4",
			Version:           1,
			CorrelationID:     "corr-state-004",
			State:             api.OrchestrationStateCompleted,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
	}

	for _, entry := range entries {
		_, err := testDB.Exec(
			"INSERT INTO orchestration_entries (id, orchestration_id, version, correlation_id, definition_id, state, state_timestamp, created_timestamp, orchestration_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
			entry.GetID(),
			entry.ID,
			entry.Version,
			entry.CorrelationID,
			entry.DefinitionID,
			entry.State,
			entry.StateTimestamp,
			entry.CreatedTimestamp,
			entry.OrchestrationType,
		)
		require.NoError(t, err)
	}

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	predicate := query.Eq("state", api.OrchestrationStateRunning)

	count := 0
	for entry, err := range estore.FindByPredicatePaginated(txCtx, predicate, store.PaginationOptions{}) {
		require.NoError(t, err)
		require.NotNil(t, entry)
		count++

		assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	}

	assert.Equal(t, 2, count)
}

// TestNewOrchestrationEntryStore_SearchByCorrelationIDPredicate tests filtering by correlationId
func TestNewOrchestrationEntryStore_SearchByCorrelationIDPredicate(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entries := []*api.OrchestrationEntry{
		{
			ID:                "orch-corr-1",
			Version:           1,
			CorrelationID:     "correlation-001",
			DefinitionID:      "definition-001",
			State:             api.OrchestrationStateInitialized,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-corr-2",
			Version:           1,
			CorrelationID:     "correlation-002",
			DefinitionID:      "definition-002",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-corr-3",
			Version:           1,
			CorrelationID:     "correlation-001",
			DefinitionID:      "definition-001",
			State:             api.OrchestrationStateCompleted,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("deprovision"),
		},
		{
			ID:                "orch-corr-4",
			Version:           1,
			CorrelationID:     "correlation-003",
			DefinitionID:      "definition-003",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
	}

	for _, entry := range entries {
		_, err := testDB.Exec(
			"INSERT INTO orchestration_entries (id, orchestration_id, version, correlation_id, definition_id, state, state_timestamp, created_timestamp, orchestration_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
			entry.GetID(),
			entry.ID,
			entry.Version,
			entry.CorrelationID,
			entry.DefinitionID,
			entry.State,
			entry.StateTimestamp,
			entry.CreatedTimestamp,
			entry.OrchestrationType,
		)
		require.NoError(t, err)
	}

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	predicate := query.Eq("correlationId", "correlation-001")

	count := 0
	for entry, err := range estore.FindByPredicatePaginated(txCtx, predicate, store.PaginationOptions{}) {
		require.NoError(t, err)
		require.NotNil(t, entry)
		count++

		assert.Equal(t, "correlation-001", entry.CorrelationID)
	}

	assert.Equal(t, 2, count)
}

// TestNewOrchestrationEntryStore_SearchByStateAndCorrelationIDPredicate tests filtering with multiple conditions
func TestNewOrchestrationEntryStore_SearchByStateAndCorrelationIDPredicate(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	entries := []*api.OrchestrationEntry{
		{
			ID:                "orch-comb-1",
			Version:           1,
			CorrelationID:     "correlation-combined-1",
			DefinitionID:      "definition-combined-1",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-comb-2",
			Version:           1,
			CorrelationID:     "correlation-combined-1",
			DefinitionID:      "definition-combined-2",
			State:             api.OrchestrationStateCompleted,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
		{
			ID:                "orch-comb-3",
			Version:           1,
			CorrelationID:     "correlation-combined-2",
			DefinitionID:      "definition-combined-2",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("deprovision"),
		},
		{
			ID:                "orch-comb-4",
			Version:           1,
			CorrelationID:     "correlation-combined-1",
			DefinitionID:      "definition-combined-1",
			State:             api.OrchestrationStateInitialized,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: model.OrchestrationType("provision"),
		},
	}

	for _, entry := range entries {
		_, err := testDB.Exec(
			"INSERT INTO orchestration_entries (id, orchestration_id, version, correlation_id, definition_id, state, created_timestamp, state_timestamp, orchestration_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
			entry.GetID(),
			entry.ID,
			entry.Version,
			entry.CorrelationID,
			entry.DefinitionID,
			entry.State,
			entry.StateTimestamp,
			entry.CreatedTimestamp,
			entry.OrchestrationType,
		)
		require.NoError(t, err)
	}

	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	predicate := query.And(
		query.Eq("correlationId", "correlation-combined-1"),
		query.Eq("state", api.OrchestrationStateRunning),
	)

	count := 0
	for entry, err := range estore.FindByPredicatePaginated(txCtx, predicate, store.PaginationOptions{}) {
		require.NoError(t, err)
		require.NotNil(t, entry)
		count++

		assert.Equal(t, "correlation-combined-1", entry.CorrelationID)
		assert.Equal(t, api.OrchestrationStateRunning, entry.State)
	}

	assert.Equal(t, 1, count)
}

// The index stores the longest key and correlation ID that the Provision Manager accepts, and reports longer ones as
// invalid input, which tells the index watcher that the entry can never be stored.
func TestOrchestrationEntryStore_LongestKeyAndCorrelationID(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)
	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	newEntry := func(idLength int, correlationIDLength int) *api.OrchestrationEntry {
		return &api.OrchestrationEntry{
			ID:                strings.Repeat("a", idLength),
			Version:           1,
			CorrelationID:     strings.Repeat("ö", correlationIDLength),
			DefinitionID:      "def-1",
			State:             api.OrchestrationStateRunning,
			StateTimestamp:    time.Now(),
			CreatedTimestamp:  time.Now(),
			OrchestrationType: "provision",
		}
	}
	create := func(entry *api.OrchestrationEntry) error {
		tx, err := testDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		if _, err := estore.Create(context.WithValue(ctx, sqlstore.SQLTransactionKey, tx), entry); err != nil {
			return err
		}
		return tx.Commit()
	}

	// the longest ID of a compensation in the default namespace, see api.ValidateOrchestrationID
	longestID := api.MaxOrchestrationKeyLength - len(api.OrchestrationKey("", ""))
	require.NoError(t, api.ValidateOrchestrationID("", strings.Repeat("a", longestID), true))
	require.NoError(t, model.ValidateCorrelationID(strings.Repeat("ö", model.MaxCorrelationIDLength)))

	longest := newEntry(longestID, model.MaxCorrelationIDLength)
	require.Len(t, longest.GetID(), api.MaxOrchestrationKeyLength)
	require.NoError(t, create(longest))

	for name, entry := range map[string]*api.OrchestrationEntry{
		"key too long":            newEntry(longestID+1, 10),
		"correlation ID too long": newEntry(10, model.MaxCorrelationIDLength+1),
	} {
		err := create(entry)
		require.Error(t, err, name)
		assert.ErrorIs(t, err, types.ErrInvalidInput, name)
	}
}

// The timestamps of an entry are read back as the same instants, whatever their time zone, with the microsecond precision
// of Postgres. The index watcher relies on it to leave out updates that change nothing.
func TestOrchestrationEntryStore_KeepsInstantOfTimestamps(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)
	estore := newOrchestrationEntryStore()
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	created := time.Date(2026, 7, 1, 23, 30, 0, 123456789, time.FixedZone("", 2*60*60))
	entry := &api.OrchestrationEntry{
		ID:               "orch-1",
		State:            api.OrchestrationStateInitialized,
		StateTimestamp:   created,
		CreatedTimestamp: created,
	}
	_, err = estore.Create(txCtx, entry)
	require.NoError(t, err)

	stored, err := estore.FindByID(txCtx, entry.GetID())
	require.NoError(t, err)
	assert.WithinDuration(t, created, stored.StateTimestamp, time.Microsecond)
	assert.WithinDuration(t, created, stored.CreatedTimestamp, time.Microsecond)

	running := time.Date(2026, 7, 1, 23, 30, 5, 987654321, time.FixedZone("", -5*60*60))
	entry.State = api.OrchestrationStateRunning
	entry.StateTimestamp = running
	require.NoError(t, estore.Update(txCtx, entry))

	stored, err = estore.FindByID(txCtx, entry.GetID())
	require.NoError(t, err)
	assert.WithinDuration(t, running, stored.StateTimestamp, time.Microsecond)
	assert.WithinDuration(t, created, stored.CreatedTimestamp, time.Microsecond)
}

func setupOrchestrationEntryTable(t *testing.T, db *sql.DB) {
	err := createOrchestrationEntriesTable(db)
	require.NoError(t, err)
}

func cleanupOrchestrationEntryTestData(t *testing.T, db *sql.DB) {
	_, err := db.Exec("DROP TABLE IF EXISTS orchestration_entries CASCADE")
	require.NoError(t, err)
}

// The clean-up of finished orchestrations selects them in all namespaces by their state and state timestamp
func TestNewOrchestrationEntryStore_SearchFinishedBefore(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	before, after := cutoff.Add(-time.Minute), cutoff.Add(time.Minute)

	estore := newOrchestrationEntryStore()
	ctx := context.Background()
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	for _, entry := range []*api.OrchestrationEntry{
		{ID: "completed-before", State: api.OrchestrationStateCompleted, StateTimestamp: before},
		{ID: "errored-before", State: api.OrchestrationStateErrored, StateTimestamp: before},
		{ID: "completed-before", Namespace: "second", State: api.OrchestrationStateCompleted, StateTimestamp: before},
		{ID: "initialized-before", State: api.OrchestrationStateInitialized, StateTimestamp: before},
		{ID: "running-before", State: api.OrchestrationStateRunning, StateTimestamp: before},
		{ID: "completed-after", State: api.OrchestrationStateCompleted, StateTimestamp: after},
		{ID: "errored-after", State: api.OrchestrationStateErrored, StateTimestamp: after},
	} {
		entry.CreatedTimestamp = before
		_, err := estore.Create(txCtx, entry)
		require.NoError(t, err)
	}

	// the predicate of the cleaner in pmanager/natsorchestration
	predicate := query.And(
		query.In("state", api.OrchestrationStateCompleted, api.OrchestrationStateErrored),
		query.Lt("stateTimestamp", cutoff))

	find := func(options store.PaginationOptions) []string {
		var keys []string
		for entry, err := range estore.FindByPredicatePaginated(txCtx, predicate, options) {
			require.NoError(t, err)
			keys = append(keys, entry.GetID())
		}
		return keys
	}
	assert.Equal(t, []string{"default.completed-before", "default.errored-before", "second.completed-before"},
		find(store.PaginationOptions{Limit: 100}))
	assert.Equal(t, []string{"default.errored-before"}, find(store.PaginationOptions{Limit: 1, Offset: 1}))
}

// The fields that queries commonly filter on are indexed together with the namespace
func TestOrchestrationEntriesTable_IndexesQueryFields(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	rows, err := testDB.Query("SELECT indexdef FROM pg_indexes WHERE tablename = 'orchestration_entries'")
	require.NoError(t, err)
	defer rows.Close()
	var definitions []string
	for rows.Next() {
		var definition string
		require.NoError(t, rows.Scan(&definition))
		definitions = append(definitions, definition)
	}
	require.NoError(t, rows.Err())

	for _, columns := range []string{"(namespace, correlation_id)", "(namespace, definition_id)", "(namespace, state)", "(state_timestamp)"} {
		found := false
		for _, definition := range definitions {
			if strings.HasSuffix(definition, columns) {
				found = true
			}
		}
		assert.True(t, found, "no index on %s in %v", columns, definitions)
	}

	// creating the table again, as on every start, keeps the indexes
	setupOrchestrationEntryTable(t, testDB)
}

// A predicate can name the definition ID as it is named in the API
func TestNewOrchestrationEntryStore_SearchByDefinitionIDPredicate(t *testing.T) {
	setupOrchestrationEntryTable(t, testDB)
	defer cleanupOrchestrationEntryTestData(t, testDB)

	for _, entry := range []*api.OrchestrationEntry{
		{ID: "orch-def-1", Version: 1, CorrelationID: "c1", DefinitionID: "definition-001", StateTimestamp: time.Now(), CreatedTimestamp: time.Now()},
		{ID: "orch-def-2", Version: 1, CorrelationID: "c2", DefinitionID: "definition-002", StateTimestamp: time.Now(), CreatedTimestamp: time.Now()},
	} {
		_, err := testDB.Exec(
			"INSERT INTO orchestration_entries (id, orchestration_id, version, correlation_id, definition_id, state, state_timestamp, created_timestamp, orchestration_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
			entry.GetID(), entry.ID, entry.Version, entry.CorrelationID, entry.DefinitionID, entry.State, entry.StateTimestamp, entry.CreatedTimestamp, entry.OrchestrationType)
		require.NoError(t, err)
	}

	ctx := context.Background()
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	txCtx := context.WithValue(ctx, sqlstore.SQLTransactionKey, tx)

	predicate, err := query.ParsePredicate("definitionId = 'definition-002'")
	require.NoError(t, err)

	var ids []string
	for entry, err := range newOrchestrationEntryStore().FindByPredicatePaginated(txCtx, predicate, store.PaginationOptions{}) {
		require.NoError(t, err)
		ids = append(ids, entry.ID)
	}
	assert.Equal(t, []string{"orch-def-2"}, ids)
}
