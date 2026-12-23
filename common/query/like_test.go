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

package query

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMatchesLike(t *testing.T) {
	tests := []struct {
		text, pattern string
		want          bool
	}{
		{"alice", "alice", true},
		{"alice", "lic", false},
		{"alice", "Alice", false},
		{"alice", "al%", true},
		{"alice", "%ce", true},
		{"alice", "%lic%", true},
		{"alice", "a%i%e", true},
		{"alice", "a%x%e", false},
		{"alice", "al_ce", true},
		{"alice", "al_e", false},
		{"alice", "alice_", false},
		{"alice", "alice%", true},
		{"abab", "%ab", true},
		{"aab", "%_b", true},
		{"", "", true},
		{"", "%", true},
		{"", "_", false},
		{"alice", "", false},
		{"grün", "gr_n", true},
		{"line\nbreak", "line%break", true},
		{"100%", `100\%`, true},
		{"1000", `100\%`, false},
		{"100%", `%\%`, true},
		{"a_b", `a\_b`, true},
		{"axb", `a\_b`, false},
		{`a\b`, `a\\b`, true},
		{"abc", `a\bc`, true},
		{`abc\`, `abc\`, false}, // Postgres rejects a pattern that ends with the escape character
	}
	for _, tc := range tests {
		t.Run(tc.text+" LIKE "+tc.pattern, func(t *testing.T) {
			assert.Equal(t, tc.want, matchesLike(tc.text, tc.pattern))
		})
	}
}

func TestLikePattern(t *testing.T) {
	const value = `50%_a\b`

	assert.Equal(t, value, LikePattern(OpLike, value))
	assert.Equal(t, value, LikePattern(OpNotLike, value))
	assert.Equal(t, `%50\%\_a\\b%`, LikePattern(OpContains, value))
	assert.Equal(t, `50\%\_a\\b%`, LikePattern(OpStartsWith, value))
	assert.Equal(t, `%50\%\_a\\b`, LikePattern(OpEndsWith, value))
	assert.Equal(t, "%5%", LikePattern(OpContains, int64(5)))

	// the pattern matches the text it was made from, and does not treat its characters as wildcards
	for _, op := range []Operator{OpContains, OpStartsWith, OpEndsWith} {
		assert.True(t, matchesLike(value, LikePattern(op, value)), op)
		assert.False(t, matchesLike(strings.ReplaceAll(value, "_", "x"), LikePattern(op, value)), op)
	}
}

func TestCompareValues_StringOperatorsWithMissingValues(t *testing.T) {
	var missing *string
	text := "alice"

	for _, op := range []Operator{OpLike, OpNotLike, OpContains, OpStartsWith, OpEndsWith} {
		assert.False(t, CompareValues(op, nil, "nil"), op)
		assert.False(t, CompareValues(op, missing, "nil"), op)
		assert.False(t, CompareValues(op, "<nil>", nil), op)
	}
	assert.True(t, CompareValues(OpContains, &text, "lic"))
}
