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
	"errors"
	"fmt"
	"unicode/utf8"
)

const (
	// MaxPredicateLength is the largest number of characters in a predicate that ParsePredicate accepts.
	MaxPredicateLength = 4096

	// MaxPredicateDepth is the deepest nesting of parentheses that ParsePredicate accepts. The parentheses of an IN
	// list count as one level.
	MaxPredicateDepth = 32
)

var (
	// ErrPredicateTooLong is returned for a predicate with more than MaxPredicateLength characters.
	ErrPredicateTooLong = errors.New("predicate is too long")

	// ErrPredicateTooDeep is returned for a predicate with more than MaxPredicateDepth levels of parentheses.
	ErrPredicateTooDeep = errors.New("predicate is nested too deeply")
)

// checkLimits rejects a predicate that is too expensive to hand to the parser.
//
// The parser recurses once for every level of parentheses. Without a limit, 23,000 unclosed parentheses keep a CPU core
// busy for ten seconds, and a few million levels overflow the stack, which ends the process. The memory the parser
// needs grows with the length of the input, at about 200 bytes per character.
func checkLimits(input string) error {
	if length := utf8.RuneCountInString(input); length > MaxPredicateLength {
		return fmt.Errorf("%w: %d characters, the limit is %d", ErrPredicateTooLong, length, MaxPredicateLength)
	}
	if depth := nestingDepth(input); depth > MaxPredicateDepth {
		return fmt.Errorf("%w: %d levels of parentheses, the limit is %d", ErrPredicateTooDeep, depth, MaxPredicateDepth)
	}
	return nil
}

// nestingDepth returns the deepest nesting of parentheses in input. Parentheses inside a string literal do not count.
//
// The result limits how deep the parser recurses, because ParsePredicate stops at the first error. If the input has no
// lexical error, the parser sees the same parentheses as this function, and it recurses at most as deep as the input is
// nested up to the first syntax error. Input with a lexical error never reaches the parser, so the result does not have
// to be exact for it: a quote that does not start a complete string literal is passed over on its own, and the
// parentheses after it count.
func nestingDepth(input string) int {
	depth, deepest := 0, 0
	for i := 0; i < len(input); i++ {
		switch input[i] {
		case '\'':
			if end := stringLiteralEnd(input, i); end > i {
				i = end
			}
		case '(':
			depth++
			deepest = max(deepest, depth)
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	return deepest
}

// stringLiteralEnd returns the index of the quote that closes the string literal starting at start, or -1 if the
// literal is not closed. It follows the STRING rule in Query.g4: a backslash escapes the character after it, and a
// line break ends the literal without closing it.
func stringLiteralEnd(input string, start int) int {
	for i := start + 1; i < len(input); i++ {
		switch input[i] {
		case '\\':
			i++ // the escaped character
		case '\'':
			return i
		case '\r', '\n':
			return -1
		}
	}
	return -1
}
