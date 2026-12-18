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

	"github.com/eclipse-cfm/cfm/common/mocks"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type processorFunc func(ctx api.ActivityContext) api.ActivityResult

func (f processorFunc) Process(ctx api.ActivityContext) api.ActivityResult { return f(ctx) }

// revisionEntry is a panicTestEntry with a revision.
type revisionEntry struct {
	panicTestEntry
	revision uint64
}

func (e revisionEntry) Revision() uint64 { return e.revision }

// Activity B completes while the parallel activity A is running, so the first update of A hits a revision conflict. A
// must then apply only its own changes to the state that B stored, whatever the result of A is.
func TestProcessMessage_ConflictKeepsChangesOfParallelActivity(t *testing.T) {
	results := map[string]api.ActivityResult{
		"complete":    {Result: api.ActivityResultComplete},
		"wait":        {Result: api.ActivityResultWait},
		"schedule":    {Result: api.ActivityResultSchedule},
		"retry error": {Result: api.ActivityResultRetryError, Error: errors.New("not ready")},
		"fatal error": {Result: api.ActivityResultFatalError, Error: errors.New("failed")},
	}
	for name, result := range results {
		t.Run(name, func(t *testing.T) {
			stored := api.Orchestration{
				ID:    "o1",
				State: api.OrchestrationStateRunning,
				ProcessingData: map[string]any{
					"setByB": "old", "deletedByB": "old", "deletedByA": "old", "setByBoth": "old", "deletedByASetByB": "old",
					"nested": map[string]any{"field": "old"},
				},
				OutputData: map[string]any{"setByB": "old"},
				Completed:  map[string]struct{}{},
				Steps: []api.OrchestrationStep{
					{Activities: []api.Activity{{ID: "A", Type: panicTestActivityType}, {ID: "B", Type: "other"}}},
					{Activities: []api.Activity{{ID: "C", Type: "other"}}},
				},
			}
			revision := uint64(1)
			conflicts := 0

			client := mocks.NewMockMsgClient(t)
			client.EXPECT().Get(mock.Anything, "default.o1").RunAndReturn(func(context.Context, string) (jetstream.KeyValueEntry, error) {
				value, err := json.Marshal(stored)
				return revisionEntry{panicTestEntry{value: value}, revision}, err
			})
			client.EXPECT().Update(mock.Anything, "default.o1", mock.Anything, mock.Anything).
				RunAndReturn(func(_ context.Context, _ string, value []byte, last uint64) (uint64, error) {
					if last != revision {
						conflicts++
						return 0, &jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence}
					}
					stored = api.Orchestration{}
					require.NoError(t, json.Unmarshal(value, &stored))
					revision++
					return revision, nil
				})
			client.EXPECT().PublishMsg(mock.Anything, mock.Anything).Return(&jetstream.PubAck{}, nil).Maybe()
			client.EXPECT().Publish(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(&jetstream.PubAck{}, nil).Maybe()

			executor := &NatsActivityExecutor{
				Client:       client,
				ActivityType: panicTestActivityType,
				Monitor:      system.NoopMonitor{},
				ActivityProcessor: processorFunc(func(ctx api.ActivityContext) api.ActivityResult {
					ctx.SetValue("setByA", "A")
					ctx.SetValue("setByBoth", "A")
					ctx.Delete("deletedByA")
					ctx.Delete("deletedByASetByB")
					nested, _ := ctx.Value("nested")
					nested.(map[string]any)["field"] = "A"
					ctx.SetOutputValue("setByA", "A")

					// B completes while A is running
					stored.ProcessingData["setByB"] = "B"
					stored.ProcessingData["setByBoth"] = "B"
					stored.ProcessingData["deletedByASetByB"] = "B"
					delete(stored.ProcessingData, "deletedByB")
					stored.OutputData["setByB"] = "B"
					stored.Completed["B"] = struct{}{}
					revision++
					return result
				}),
			}
			data, err := json.Marshal(api.ActivityMessage{OrchestrationID: "o1", Activity: stored.Steps[0].Activities[0]})
			require.NoError(t, err)

			err = executor.processMessage(t.Context(), &panicTestMsg{data: data, numDelivered: 1})

			if result.Error == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, result.Error)
			}
			assert.Equal(t, 1, conflicts)
			assert.Equal(t, map[string]any{
				"setByA": "A", "setByB": "B", "setByBoth": "A", "nested": map[string]any{"field": "A"},
			}, stored.ProcessingData)
			assert.Equal(t, map[string]any{"setByA": "A", "setByB": "B"}, stored.OutputData)
			assert.Contains(t, stored.Completed, "B")
		})
	}
}

func TestDataSnapshot_Changes(t *testing.T) {
	data := map[string]any{"same": "x", "sameWhenStored": float64(1), "changed": "old", "deleted": "x", "unserializable": nil}
	snapshot := snapshotData(data)

	data["sameWhenStored"] = 1
	data["changed"] = "new"
	data["added"] = nil
	data["unserializable"] = func() {}
	delete(data, "deleted")

	changes := snapshot.changes(data)

	assert.Len(t, changes.set, 3)
	assert.Equal(t, "new", changes.set["changed"])
	assert.Contains(t, changes.set, "added")
	assert.Contains(t, changes.set, "unserializable", "storing the value must report the error")
	assert.Equal(t, []string{"deleted"}, changes.deleted)
}

func TestActivityChanges_ApplyToNilData(t *testing.T) {
	changes := activityChanges{processing: dataChanges{set: map[string]any{"key": "value"}, deleted: []string{"other"}}}
	orchestration := api.Orchestration{}

	changes.applyTo(&orchestration)

	assert.Equal(t, map[string]any{"key": "value"}, orchestration.ProcessingData)
	assert.Equal(t, map[string]any{}, orchestration.OutputData)
}
