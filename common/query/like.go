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
	"reflect"
	"strings"
)

// likeEscape is the character that takes the special meaning from the next character of a LIKE pattern.
const likeEscape = '\\'

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// LikePattern returns the LIKE pattern that is equivalent to a string operator and its value, with a backslash as the
// escape character. The value of LIKE and NOT LIKE already is a pattern. The value of the other operators is plain text,
// so its wildcards are escaped.
func LikePattern(op Operator, value any) string {
	text := toString(value)
	switch op {
	case OpContains:
		return "%" + likeEscaper.Replace(text) + "%"
	case OpStartsWith:
		return likeEscaper.Replace(text) + "%"
	case OpEndsWith:
		return "%" + likeEscaper.Replace(text)
	default:
		return text
	}
}

// compareText evaluates LIKE, NOT LIKE, CONTAINS, STARTS_WITH or ENDS_WITH. As in SQL, a comparison with a missing value never matches, not even for
// NOT LIKE.
func compareText(op Operator, fieldValue, compareValue any) bool {
	text, ok := textOf(fieldValue)
	if !ok {
		return false
	}
	operand, ok := textOf(compareValue)
	if !ok {
		return false
	}

	switch op {
	case OpLike:
		return matchesLike(text, operand)
	case OpNotLike:
		return !matchesLike(text, operand)
	case OpContains:
		return strings.Contains(text, operand)
	case OpStartsWith:
		return strings.HasPrefix(text, operand)
	case OpEndsWith:
		return strings.HasSuffix(text, operand)
	default:
		return false
	}
}

// textOf returns the text of a value, or false if the value is nil or a nil pointer.
func textOf(value any) (string, bool) {
	val := reflect.ValueOf(value)
	for val.Kind() == reflect.Pointer {
		val = val.Elem()
	}
	if !val.IsValid() {
		return "", false
	}
	return toString(val.Interface()), true
}

// matchesLike reports whether the whole text matches a LIKE pattern: % stands for any number of characters, _ for
// exactly one, and a backslash makes the next character an ordinary one. The comparison is case-sensitive. These are the
// rules of Postgres.
func matchesLike(text, pattern string) bool {
	chars, patternChars := []rune(text), []rune(pattern)
	pos, patternPos := 0, 0
	// The position after the last %, and the end of the text that this % covers. A mismatch goes back to them.
	afterWildcard, covered := -1, 0

	for pos < len(chars) {
		if patternPos < len(patternChars) {
			switch char := patternChars[patternPos]; char {
			case '%':
				patternPos++
				afterWildcard, covered = patternPos, pos
				continue
			case likeEscape:
				if patternPos+1 < len(patternChars) && patternChars[patternPos+1] == chars[pos] {
					patternPos += 2
					pos++
					continue
				}
			default:
				if char == '_' || char == chars[pos] {
					patternPos++
					pos++
					continue
				}
			}
		}
		if afterWildcard < 0 {
			return false
		}
		covered++
		pos, patternPos = covered, afterWildcard
	}

	for patternPos < len(patternChars) && patternChars[patternPos] == '%' {
		patternPos++
	}
	return patternPos == len(patternChars)
}
