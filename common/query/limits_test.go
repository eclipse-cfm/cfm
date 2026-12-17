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
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nested wraps a compound predicate in the given number of parentheses.
func nested(levels int, predicate string) string {
	return strings.Repeat("(", levels) + predicate + strings.Repeat(")", levels)
}

// stringOfLength returns a predicate with exactly the given number of characters, padded with the filler.
func stringOfLength(length int, filler string) string {
	const prefix, suffix = "name = '", "'"
	return prefix + strings.Repeat(filler, length-len(prefix)-len(suffix)) + suffix
}

func TestParsePredicate_LengthLimit(t *testing.T) {
	t.Run("a predicate at the limit is parsed", func(t *testing.T) {
		input := stringOfLength(MaxPredicateLength, "a")
		require.Len(t, input, MaxPredicateLength)

		predicate, err := ParsePredicate(input)

		require.NoError(t, err)
		assert.NotNil(t, predicate)
	})

	t.Run("the limit counts characters, not bytes", func(t *testing.T) {
		input := stringOfLength(MaxPredicateLength, "ä")
		require.Equal(t, MaxPredicateLength, utf8.RuneCountInString(input))
		require.Greater(t, len(input), MaxPredicateLength)

		_, err := ParsePredicate(input)

		require.NoError(t, err)
	})

	t.Run("a predicate over the limit is rejected", func(t *testing.T) {
		_, err := ParsePredicate(stringOfLength(MaxPredicateLength+1, "a"))

		require.ErrorIs(t, err, ErrPredicateTooLong)
		assert.EqualError(t, err, "predicate is too long: 4097 characters, the limit is 4096")
	})

	t.Run("many terms over the limit are rejected", func(t *testing.T) {
		_, err := ParsePredicate("a = 1" + strings.Repeat(" AND a = 1", 100_000))

		require.ErrorIs(t, err, ErrPredicateTooLong)
	})
}

func TestParsePredicate_DepthLimit(t *testing.T) {
	const compound = "a = 1 AND b = 2"

	t.Run("a predicate at the limit is parsed", func(t *testing.T) {
		predicate, err := ParsePredicate(nested(MaxPredicateDepth, compound))

		require.NoError(t, err)
		assert.IsType(t, &CompoundPredicate{}, predicate)
	})

	t.Run("a predicate over the limit is rejected", func(t *testing.T) {
		_, err := ParsePredicate(nested(MaxPredicateDepth+1, compound))

		require.ErrorIs(t, err, ErrPredicateTooDeep)
		assert.EqualError(t, err, "predicate is nested too deeply: 33 levels of parentheses, the limit is 32")
	})

	t.Run("an IN list counts as one level", func(t *testing.T) {
		const withList = "a IN (1, 2) AND b = 2"

		_, err := ParsePredicate(nested(MaxPredicateDepth-1, withList))
		require.NoError(t, err)

		_, err = ParsePredicate(nested(MaxPredicateDepth, withList))
		require.ErrorIs(t, err, ErrPredicateTooDeep)
	})

	t.Run("groups next to each other do not add up", func(t *testing.T) {
		assert.Equal(t, 1, nestingDepth(strings.Repeat("(a = 1 AND b = 2) AND ", 100)+"c = 3"))
	})

	t.Run("parentheses in a string value do not count", func(t *testing.T) {
		predicate, err := ParsePredicate("name = '" + strings.Repeat("(", 100) + "'")

		require.NoError(t, err)
		atomic, ok := predicate.(*AtomicPredicate)
		require.True(t, ok)
		assert.Equal(t, strings.Repeat("(", 100), atomic.Value)
	})

	t.Run("unclosed parentheses are rejected", func(t *testing.T) {
		_, err := ParsePredicate(strings.Repeat("(", MaxPredicateDepth+1))

		require.ErrorIs(t, err, ErrPredicateTooDeep)
	})

	t.Run("parentheses after an unclosed quote count", func(t *testing.T) {
		_, err := ParsePredicate("name = '" + strings.Repeat("(", MaxPredicateDepth+1))

		require.ErrorIs(t, err, ErrPredicateTooDeep)
	})
}

func TestNestingDepth(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected int
	}{
		{"empty", "", 0},
		{"no parentheses", "a = 1", 0},
		{"one group", "(a = 1 AND b = 2)", 1},
		{"two levels", "((a = 1 AND b = 2))", 2},
		{"IN list", "a IN (1, 2)", 1},
		{"IN list in a group", "(a IN (1, 2) AND b = 2)", 2},
		{"closed and reopened", "(()(", 2},
		{"closing parentheses first", ")))(((", 3},
		{"string value", "a = '((('", 0},
		{"string value followed by a group", "a = '(' AND ((b = 1 AND c = 2))", 2},
		{"escaped quote in a string value", `a = 'x\'((('`, 0},
		{"escaped backslash ends the string value", `a = 'x\\' AND (((`, 3},
		{"two string values", "a = '(' AND b = '(('", 0},
		{"unclosed quote", "a = '(((", 3},
		{"backslash at the end", `a = '(((\`, 3},
		{"line break in a string value", "a = 'x\n((('", 3},
		{"carriage return in a string value", "a = 'x\r((('", 3},
		{"escaped line break in a string value", "a = 'x\\\n((('", 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, nestingDepth(tc.input))
		})
	}
}

// The inputs that used to take minutes or end the process are rejected without being parsed
func TestParsePredicate_ExpensiveInputIsRejectedQuickly(t *testing.T) {
	inputs := map[string]string{
		"100,000 unclosed parentheses": strings.Repeat("(", 100_000),
		"3,400,000 levels of nesting":  nested(3_400_000, "a = 1"),
		"deep nesting within the size": nested(2_000, "a = 1 AND b = 2"),
	}

	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, err := ParsePredicate(input)
			elapsed := time.Since(start)

			require.Error(t, err)
			assert.Less(t, elapsed, time.Second)
		})
	}
}

// ANTLR repairs the input after a syntax error and goes on by default, which makes it recurse deeper than the nesting
func TestParseTree_StopsAtTheFirstSyntaxError(t *testing.T) {
	inputs := map[string]string{
		"empty groups":        strings.Repeat("()", MaxPredicateLength/2),
		"dangling operators":  "a = 1 " + strings.Repeat("AND ", 1000),
		"closing parentheses": strings.Repeat(")", MaxPredicateLength),
	}

	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			tree, listener := parseTree(input)

			assert.Nil(t, tree)
			require.Len(t, listener.GetAllErrors(), 1)

			_, err := ParsePredicate(input)
			assert.EqualError(t, err, "parse error: "+listener.GetError())
		})
	}
}

func TestParsePredicate_LexicalErrors(t *testing.T) {
	invalid := map[string]string{
		"character outside the grammar": "a = 1 # AND b = 2",
		"unclosed string value":         "a = 1 '",
	}
	for name, input := range invalid {
		t.Run(name, func(t *testing.T) {
			predicate, err := ParsePredicate(input)

			require.ErrorContains(t, err, "parse error: line 1:6 token recognition error")
			assert.Nil(t, predicate)
		})
	}

	t.Run("any character is allowed in a string value", func(t *testing.T) {
		predicate, err := ParsePredicate("a = '# (' AND b = 2")

		require.NoError(t, err)
		compound, ok := predicate.(*CompoundPredicate)
		require.True(t, ok)
		require.Len(t, compound.Predicates, 2)
		atomic, ok := compound.Predicates[0].(*AtomicPredicate)
		require.True(t, ok)
		assert.Equal(t, "# (", atomic.Value)
	})
}

// Malformed input that stays within the limits must not be expensive either
func TestParsePredicate_MalformedInputWithinLimitsIsCheap(t *testing.T) {
	open := strings.Repeat("(", MaxPredicateDepth)
	closed := strings.Repeat(")", MaxPredicateDepth)
	// fill repeats the unit after the prefix up to the length limit
	fill := func(prefix, unit string) string {
		return prefix + strings.Repeat(unit, (MaxPredicateLength-len(prefix))/len(unit))
	}
	inputs := map[string]string{
		"unclosed parentheses":            open,
		"unclosed parentheses with terms": fill(open, "a = 1 AND "),
		"empty groups":                    fill("", "()"),
		"groups without content":          fill("", open+closed),
		"parentheses in broken strings":   fill("", "(')\n"),
		"closing parentheses":             fill("", ")"),
		"dangling operators":              fill("a = 1 ", "AND "),
		"terms without operators":         fill("", "a = 1 "),
		"unclosed IN list":                fill("a IN (", "1, "),
		"quotes":                          fill("", "'"),
		"escaped quotes":                  fill("a = '", `\'`),
		"field path":                      fill("a", ".a"),
		"unknown characters":              fill("a = 1 ", "#"),
	}

	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			require.LessOrEqual(t, len(input), MaxPredicateLength)
			require.LessOrEqual(t, nestingDepth(input), MaxPredicateDepth)

			start := time.Now()
			_, err := ParsePredicate(input)
			elapsed := time.Since(start)

			require.Error(t, err)
			assert.Less(t, elapsed, 250*time.Millisecond)
			t.Logf("%d characters parsed in %s", len(input), elapsed)
		})
	}
}
