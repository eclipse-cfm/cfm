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
	"bytes"
	"encoding/json"

	"github.com/eclipse-cfm/cfm/pmanager/api"
)

// activityChanges holds what one run of an activity changed in the data of its orchestration. Only these changes are
// written back, so that an activity does not undo what a parallel activity stored after this one was started. The zero
// value changes nothing.
type activityChanges struct {
	processing dataChanges
	output     dataChanges
}

// applyTo applies the changes to the orchestration. Applying them more than once has the same result.
func (c activityChanges) applyTo(o *api.Orchestration) {
	o.ProcessingData = c.processing.applyTo(o.ProcessingData)
	o.OutputData = c.output.applyTo(o.OutputData)
}

// dataChanges holds the keys of a data map that were set, with their new values, and those that were deleted.
type dataChanges struct {
	set     map[string]any
	deleted []string
}

func (c dataChanges) applyTo(data map[string]any) map[string]any {
	if data == nil {
		data = make(map[string]any, len(c.set))
	}
	for key, value := range c.set {
		data[key] = value
	}
	for _, key := range c.deleted {
		delete(data, key)
	}
	return data
}

// dataSnapshot holds the serialized values of a data map. Comparing serialized values also finds a change made inside a
// nested value, and compares values the way they are stored, whatever their Go type.
type dataSnapshot map[string][]byte

func snapshotData(data map[string]any) dataSnapshot {
	snapshot := make(dataSnapshot, len(data))
	for key, value := range data {
		// The data was read from JSON, so it can be serialized. If not, the value is nil and counts as changed.
		snapshot[key], _ = json.Marshal(value)
	}
	return snapshot
}

// changes returns how data differs from the snapshot.
func (s dataSnapshot) changes(data map[string]any) dataChanges {
	changes := dataChanges{set: make(map[string]any)}
	for key, value := range data {
		before, existed := s[key]
		// A value that cannot be serialized counts as changed, so that storing it reports the error
		after, err := json.Marshal(value)
		if !existed || err != nil || !bytes.Equal(before, after) {
			changes.set[key] = value
		}
	}
	for key := range s {
		if _, exists := data[key]; !exists {
			changes.deleted = append(changes.deleted, key)
		}
	}
	return changes
}
