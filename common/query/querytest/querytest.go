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

// Package querytest holds query tests that every store.EntityStore must pass, so that a predicate selects the same
// entities no matter which store it runs against.
package querytest

import (
	"context"
	"slices"
	"testing"

	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Entity has a field for each way a store can keep a value: as a column of its own or, for the fields after Active, as
// a JSON document.
type Entity struct {
	ID          string `json:"id"`
	Version     int64  `json:"version"`
	DisplayName string `json:"displayName"`
	// Category has a JSON name that differs from the Go name
	Category string              `json:"kind"`
	Size     int64               `json:"size"`
	Active   bool                `json:"active"`
	Labels   map[string]string   `json:"labels"`
	Parts    []Part              `json:"parts"`
	Tags     []string            `json:"tags"`
	Roles    map[string][]string `json:"roles"`
}

// Part is an element of an array of objects.
type Part struct {
	Name   string `json:"name"`
	Vendor Vendor `json:"vendor"`
}

// Vendor is an object in an element of an array.
type Vendor struct {
	Country string `json:"country"`
}

func (e *Entity) GetID() string     { return e.ID }
func (e *Entity) GetVersion() int64 { return e.Version }
func (e *Entity) IncrementVersion() { e.Version++ }

// Environment is the store under test and the transaction context it works in.
type Environment struct {
	Store      store.EntityStore[*Entity]
	TrxContext store.TransactionContext
}

func entities() []*Entity {
	return []*Entity{
		{
			ID: "e1", DisplayName: "alpha", Category: "x", Size: 1, Active: true,
			Labels: map[string]string{"region": "eu-west", "note": "100%"},
			Parts:  []Part{{Name: "engine", Vendor: Vendor{Country: "AT"}}, {Name: "wheel", Vendor: Vendor{Country: "DE"}}},
			Tags:   []string{"new", "fast"},
			Roles:  map[string][]string{"ds1": {"admin", "reader"}},
		},
		{
			ID: "e2", DisplayName: "alphabet", Category: "y", Size: 2,
			Labels: map[string]string{"region": "eu-east", "note": "1000"},
			Parts:  []Part{{Name: "door", Vendor: Vendor{Country: "DE"}}},
			Tags:   []string{"old"},
			Roles:  map[string][]string{"ds1": {"reader"}},
		},
		{
			ID: "e3", DisplayName: "50%_off", Category: "x", Size: 3, Active: true,
			Labels: map[string]string{"region": "us-east"},
			Parts:  []Part{},
			Tags:   []string{},
			Roles:  map[string][]string{},
		},
		{
			ID: "e4", DisplayName: "50 is off", Category: "y", Size: 23,
			Labels: map[string]string{},
			Parts:  []Part{{Name: "engine", Vendor: Vendor{Country: "US"}}},
			Tags:   []string{"fast_lane"},
			Roles:  map[string][]string{"ds2": {"admin"}},
		},
	}
}

// Run runs the tests against the store that newEnvironment returns, which must be empty.
func Run(t *testing.T, newEnvironment func(t *testing.T) Environment) {
	tests := []struct {
		predicate string
		want      []string
	}{
		// precedence
		{"size = 1 OR size = 2 AND kind = 'x'", []string{"e1"}},
		{"size = 1 OR (size = 2 AND kind = 'x')", []string{"e1"}},
		{"(size = 1 OR size = 2) AND kind = 'y'", []string{"e2"}},
		{"kind = 'y' AND size = 2 OR size = 3", []string{"e2", "e3"}},
		{"kind = 'x' AND (size = 2 OR size = 3)", []string{"e3"}},
		{"(kind = 'x' AND size = 1) OR (kind = 'y' AND size = 23)", []string{"e1", "e4"}},

		// field names: the JSON name in any case
		{"displayName = 'alpha'", []string{"e1"}},
		{"DisplayName = 'alpha'", []string{"e1"}},
		{"displayname = 'alpha'", []string{"e1"}},
		{"kind = 'x'", []string{"e1", "e3"}},
		{"KIND = 'x'", []string{"e1", "e3"}},
		{"Labels.region = 'eu-west'", []string{"e1"}},
		{"parts.vendor.country = 'DE'", []string{"e1", "e2"}},

		// string operators on a text column
		{"displayName LIKE 'alpha'", []string{"e1"}},
		{"displayName LIKE 'lpha'", nil},
		{"displayName LIKE 'ALPHA'", nil},
		{"displayName LIKE 'alpha%'", []string{"e1", "e2"}},
		{"displayName LIKE '%bet'", []string{"e2"}},
		{"displayName LIKE 'a_pha'", []string{"e1"}},
		{"displayName LIKE '50%off'", []string{"e3", "e4"}},
		{`displayName LIKE '50\%%'`, []string{"e3"}},
		{"displayName NOT LIKE 'alpha%'", []string{"e3", "e4"}},
		{"displayName CONTAINS 'pha'", []string{"e1", "e2"}},
		{"displayName CONTAINS '%'", []string{"e3"}},
		{"displayName CONTAINS '_'", []string{"e3"}},
		{"displayName STARTS_WITH 'alpha'", []string{"e1", "e2"}},
		{"displayName STARTS_WITH '50%'", []string{"e3"}},
		{"displayName ENDS_WITH 'off'", []string{"e3", "e4"}},
		{"displayName ENDS_WITH '_off'", []string{"e3"}},
		{"displayName LIKE NULL", nil},
		{"displayName NOT LIKE NULL", nil},
		{"displayName CONTAINS NULL", nil},

		// string operators on columns that are not text
		{"size CONTAINS '2'", []string{"e2", "e4"}},
		{"size STARTS_WITH 2", []string{"e2", "e4"}},
		{"active LIKE 'tr%'", []string{"e1", "e3"}},

		// string operators on a JSON object; a missing key never matches
		{"labels.region LIKE 'eu-%'", []string{"e1", "e2"}},
		{"labels.region NOT LIKE 'eu-%'", []string{"e3"}},
		{"labels.region CONTAINS 'east'", []string{"e2", "e3"}},
		{"labels.region STARTS_WITH 'us'", []string{"e3"}},
		{"labels.region ENDS_WITH 'west'", []string{"e1"}},
		{"labels.note CONTAINS '0%'", []string{"e1"}},

		// string operators on arrays: one element has to match
		{"parts.name LIKE 'eng%'", []string{"e1", "e4"}},
		{"parts.name NOT LIKE 'eng%'", []string{"e1", "e2"}},
		{"parts.name CONTAINS 'oo'", []string{"e2"}},
		{"parts.vendor.country STARTS_WITH 'D'", []string{"e1", "e2"}},
		{"tags CONTAINS 'fast'", []string{"e1", "e4"}},
		{"tags LIKE 'fast'", []string{"e1"}},
		{"tags STARTS_WITH 'fast_'", []string{"e4"}},
		{"tags ENDS_WITH 'ld'", []string{"e2"}},
		{"tags NOT LIKE 'fast%'", []string{"e1", "e2"}},
		{"roles.ds1 STARTS_WITH 'adm'", []string{"e1"}},
		{"roles.ds1 CONTAINS 'read'", []string{"e1", "e2"}},

		{"true", []string{"e1", "e2", "e3", "e4"}},
	}

	env := newEnvironment(t)
	require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
		for _, entity := range entities() {
			if _, err := env.Store.Create(ctx, entity); err != nil {
				return err
			}
		}
		return nil
	}))

	for _, tc := range tests {
		t.Run(tc.predicate, func(t *testing.T) {
			predicate, err := query.ParsePredicate(tc.predicate)
			require.NoError(t, err)

			var found []string
			var count int64
			require.NoError(t, env.TrxContext.Execute(context.Background(), func(ctx context.Context) error {
				for entity, err := range env.Store.FindByPredicate(ctx, predicate) {
					if err != nil {
						return err
					}
					found = append(found, entity.ID)
				}
				var err error
				count, err = env.Store.CountByPredicate(ctx, predicate)
				return err
			}))

			slices.Sort(found)
			assert.Equal(t, tc.want, found)
			assert.EqualValues(t, len(tc.want), count)
		})
	}
}
