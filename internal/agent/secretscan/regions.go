/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package secretscan

// A rule whose keyword is in a window is matched against the whole window, and most rules cost the time of a few hundred
// nanoseconds a byte to do that: a window of random text in which one keyword appears once takes a second for each such
// rule. Most rules cannot match anywhere else than around a keyword: every text that their regular expression matches holds
// one of their keywords, and is not longer than a bound. Such a rule is matched only in the regions of the window around the
// places of its keywords, which hold every match that the whole window has.
//
// A region begins at a newline or the start of the window and ends after a newline or at the end of it, so that what a match
// sees before and after it, for \b and the like, is what it sees in the whole window. A rule whose keywords are in too many
// places, or in a line too long for that, is matched against the whole window.

import (
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxHits is how many places of a keyword a window keeps. A keyword that is in more is dense, and its rules are matched
	// against the whole window.
	maxHits = 64
	// lineReach is how far a region is moved to begin and end at a line.
	lineReach = 4 << 10
	// maxStrings and maxStringLength bound the texts that requires works out for a part of an expression.
	maxStrings      = 64
	maxStringLength = 256
)

// hits are where the keywords end in a window.
type hits struct {
	// at are the ends of each keyword, by its number, and dense the keywords that are in more than maxHits places.
	at    [][]int
	dense []bool
}

func newHits(keywords int) *hits {
	return &hits{at: make([][]int, keywords), dense: make([]bool, keywords)}
}

func (h *hits) reset() {
	for i := range h.at {
		h.at[i] = h.at[i][:0]
	}
	clear(h.dense)
}

func (h *hits) present(k int) bool { return h.dense[k] || len(h.at[k]) > 0 }

// regionsOf are the regions of the window in which every match of the rule is, in order and apart, and false when the
// rule is to be matched against the whole window.
func regionsOf(r *compiledRule, h *hits, lengths []int, window []byte) ([][2]int, bool) {
	if r.span < 0 {
		return nil, false
	}
	var spans [][2]int
	for _, k := range r.keywords {
		if h.dense[k] {
			return nil, false
		}
		for _, end := range h.at[k] {
			// A match that holds the keyword from end-length to end starts at most span before its end, and ends at most
			// span after its start.
			spans = append(spans, [2]int{max(0, end-r.span), min(len(window), end-lengths[k]+r.span)})
		}
	}
	for i := range spans {
		from, onLine := lineBefore(window, spans[i][0])
		to, afterLine := lineAfter(window, spans[i][1])
		if !onLine || !afterLine {
			// A region cut inside a line makes \b, ^ and the like see an edge of the text where the whole window has more.
			return nil, false
		}
		spans[i] = [2]int{from, to}
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	merged := spans[:0]
	covered := 0
	for _, s := range spans {
		if n := len(merged); n > 0 && s[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], s[1])
			continue
		}
		merged = append(merged, s)
	}
	for _, s := range merged {
		covered += s[1] - s[0]
	}
	if covered > len(window)/2 {
		return nil, false
	}
	return merged, true
}

// lineBefore is the newline at or before i, when there is one within lineReach, or the start of the window, and false when
// there is neither: a region that begins there begins inside a line.
func lineBefore(window []byte, i int) (int, bool) {
	from := max(0, i-lineReach)
	for j := i - 1; j >= from; j-- {
		if window[j] == '\n' {
			return j, true
		}
	}
	return 0, from == 0
}

// lineAfter is the place after the newline at or after i, when there is one within lineReach, or the end of the window, and
// false when there is neither: a region that ends there ends inside a line.
func lineAfter(window []byte, i int) (int, bool) {
	to := min(len(window), i+lineReach)
	for j := i; j < to; j++ {
		if window[j] == '\n' {
			return j + 1, true
		}
	}
	return len(window), to == len(window)
}

// span is the most bytes that the expression matches, or -1 when there is no bound.
func span(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		n := 0
		for _, c := range re.Rune {
			n += runeBytes(c, re.Flags&syntax.FoldCase != 0)
		}
		return n
	case syntax.OpCharClass:
		if len(re.Rune) == 0 {
			return 0
		}
		return utf8.RuneLen(min(re.Rune[len(re.Rune)-1], unicode.MaxRune))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return utf8.UTFMax
	case syntax.OpCapture, syntax.OpQuest:
		return span(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus, syntax.OpRepeat:
		sub := span(re.Sub[0])
		switch {
		case sub == 0:
			return 0
		case sub < 0 || re.Op != syntax.OpRepeat || re.Max < 0:
			return -1
		}
		return sub * re.Max
	case syntax.OpConcat:
		n := 0
		for _, sub := range re.Sub {
			s := span(sub)
			if s < 0 {
				return -1
			}
			n += s
		}
		return n
	case syntax.OpAlternate:
		n := 0
		for _, sub := range re.Sub {
			s := span(sub)
			if s < 0 {
				return -1
			}
			n = max(n, s)
		}
		return n
	}
	return 0
}

// runeBytes is the most bytes of the rune, and of each rune that it matches with the case folded.
func runeBytes(c rune, fold bool) int {
	n := utf8.RuneLen(c)
	if fold {
		for f := unicode.SimpleFold(c); f != c; f = unicode.SimpleFold(f) {
			n = max(n, utf8.RuneLen(f))
		}
	}
	return n
}

// requires says whether every text that the expression matches holds one of the keywords, which are in lower case, in
// the way that the keywords are looked for: with the ASCII letters of the text in lower case.
func requires(re *syntax.Regexp, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	if texts, ok := stringsOf(re); ok {
		return holdAll(texts, keywords)
	}
	switch re.Op {
	case syntax.OpCapture, syntax.OpPlus:
		return requires(re.Sub[0], keywords)
	case syntax.OpRepeat:
		return re.Min > 0 && requires(re.Sub[0], keywords)
	case syntax.OpAlternate:
		for _, sub := range re.Sub {
			if !requires(sub, keywords) {
				return false
			}
		}
		return true
	case syntax.OpConcat:
		// One part that holds a keyword, or a run of parts with few texts whose texts together all hold one.
		for i, sub := range re.Sub {
			if requires(sub, keywords) {
				return true
			}
			texts := []string{""}
			for _, next := range re.Sub[i:] {
				more, ok := stringsOf(next)
				if !ok {
					break
				}
				if texts, ok = product(texts, more); !ok {
					break
				}
				if holdAll(texts, keywords) {
					return true
				}
			}
		}
	}
	return false
}

// stringsOf are all the texts that the expression matches, with the ASCII letters in lower case, when they are few and
// short.
func stringsOf(re *syntax.Regexp) ([]string, bool) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}, true
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 && slices.ContainsFunc(re.Rune, func(c rune) bool { return c >= utf8.RuneSelf }) {
			return nil, false
		}
		return []string{lowerASCII(string(re.Rune))}, true
	case syntax.OpCharClass:
		var texts []string
		for i := 0; i+1 < len(re.Rune); i += 2 {
			if re.Rune[i+1] >= utf8.RuneSelf || len(texts)+int(re.Rune[i+1]-re.Rune[i]) >= maxStrings {
				return nil, false
			}
			for c := re.Rune[i]; c <= re.Rune[i+1]; c++ {
				if text := lowerASCII(string(c)); !slices.Contains(texts, text) {
					texts = append(texts, text)
				}
			}
		}
		return texts, true
	case syntax.OpCapture:
		return stringsOf(re.Sub[0])
	case syntax.OpQuest:
		texts, ok := stringsOf(re.Sub[0])
		return append(texts, ""), ok
	case syntax.OpRepeat:
		if re.Max < 0 || re.Max > 4 {
			return nil, false
		}
		one, ok := stringsOf(re.Sub[0])
		if !ok {
			return nil, false
		}
		var texts []string
		times := []string{""}
		for n := 0; n <= re.Max; n++ {
			if n >= re.Min {
				texts = append(texts, times...)
			}
			if times, ok = product(times, one); !ok {
				return nil, false
			}
		}
		return texts, len(texts) <= maxStrings
	case syntax.OpConcat:
		texts := []string{""}
		for _, sub := range re.Sub {
			more, ok := stringsOf(sub)
			if !ok {
				return nil, false
			}
			if texts, ok = product(texts, more); !ok {
				return nil, false
			}
		}
		return texts, true
	case syntax.OpAlternate:
		var texts []string
		for _, sub := range re.Sub {
			more, ok := stringsOf(sub)
			if !ok || len(texts)+len(more) > maxStrings {
				return nil, false
			}
			texts = append(texts, more...)
		}
		return texts, true
	}
	return nil, false
}

func product(a, b []string) ([]string, bool) {
	if len(a)*len(b) > maxStrings {
		return nil, false
	}
	out := make([]string, 0, len(a)*len(b))
	for _, x := range a {
		for _, y := range b {
			if len(x)+len(y) > maxStringLength {
				return nil, false
			}
			out = append(out, x+y)
		}
	}
	return out, true
}

func holdAll(texts, keywords []string) bool {
	for _, text := range texts {
		if !slices.ContainsFunc(keywords, func(k string) bool { return strings.Contains(text, k) }) {
			return false
		}
	}
	return true
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
