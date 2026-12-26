package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// fuzzyMatch is taken from github.com/sahilm/fuzzy v0.1.3, reduced to what
// the picker uses. That code is under this license:
//
// The MIT License (MIT)
//
// Copyright (c) 2017 Sahil Muthoo
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

const (
	firstCharBonus      = 10
	afterSeparatorBonus = 20
	camelCaseBonus      = 20
	adjacentBonus       = 5
	leadingPenalty      = -5 // for each character before the first match
	maxLeadingPenalty   = -15
)

// fuzzyMatch tells whether s has the characters of pattern in that order,
// in either case, with their byte offsets and a score to compare matches by.
// Of several places for a character the best one before the next is taken,
// not the first. Neither string may contain NUL.
func fuzzyMatch(pattern, s string) (at []int, score int, ok bool) {
	want := []rune(pattern)
	best, bestAt := -1, -1
	adjacent := 0 // grows with every match next to the one before
	var last rune
	lastAt := 0
	for i, r := range s {
		size := utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size = utf8.DecodeRuneInString(s[i:])
		}
		if equalFold(r, want[len(at)]) {
			n := 0
			if i == 0 {
				n += firstCharBonus
			}
			if unicode.IsLower(last) && unicode.IsUpper(r) {
				n += camelCaseBonus
			}
			if i > 0 && strings.ContainsRune(`/-_ .\`, last) {
				n += afterSeparatorBonus
			}
			if len(at) > 0 && at[len(at)-1] == lastAt {
				bonus := adjacent*2 + adjacentBonus
				n += bonus
				adjacent += bonus
			}
			if n > best {
				best, bestAt = n, i
			}
		}
		// settled once the next character wanted follows, or s ends
		next, _ := utf8.DecodeRuneInString(s[i+size:])
		end := i+size == len(s)
		if bestAt >= 0 && (end || len(at)+1 < len(want) && equalFold(want[len(at)+1], next)) {
			if len(at) == 0 {
				best += max(bestAt*leadingPenalty, maxLeadingPenalty)
			}
			score += best
			at = append(at, bestAt)
			best, bestAt = -1, -1
		}
		last, lastAt = r, i
	}
	if len(at) < len(want) {
		return nil, 0, false
	}
	// and one less for each character that didn't match
	return at, score + len(at) - len(s), true
}

func equalFold(a, b rune) bool {
	return a == b || strings.EqualFold(string(a), string(b))
}
