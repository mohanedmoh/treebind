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

import (
	"fmt"
	"math"
)

// keywordIndex finds which of a set of keywords a text holds, ignoring the case of ASCII letters, in one pass over the
// text: an automaton that has a state for every start of a keyword, and a move for every byte from every state (the
// construction of Aho and Corasick), so that the text is read once whatever the number of keywords.
type keywordIndex struct {
	// next is the move from a state for each byte, which is folded to lower case first. State 0 is the start.
	next [][256]uint16
	// ends are the keywords that end at each state, by their number.
	ends  [][]int
	count int
}

// newKeywordIndex builds the index of the keywords, which are in lower case. The number of a keyword is its place in the
// list. It is an error when the keywords need more states than a number of 16 bits names: the moves would wrap around, and
// rules would not be found, without a word.
func newKeywordIndex(keywords []string) (*keywordIndex, error) {
	k := &keywordIndex{next: make([][256]uint16, 1), ends: make([][]int, 1), count: len(keywords)}
	// The trie of the keywords. A move that is still 0 is one that the trie does not have.
	for number, keyword := range keywords {
		state := 0
		for i := 0; i < len(keyword); i++ {
			c := keyword[i]
			if k.next[state][c] == 0 {
				if len(k.next) > math.MaxUint16 {
					return nil, fmt.Errorf("the keywords need more than %d states", math.MaxUint16)
				}
				k.next = append(k.next, [256]uint16{})
				k.ends = append(k.ends, nil)
				k.next[state][c] = uint16(len(k.next) - 1)
			}
			state = int(k.next[state][c])
		}
		k.ends[state] = append(k.ends[state], number)
	}
	// Breadth first, each state gets the longest proper end of its text that is a state of the trie (its fallback), the
	// keywords that end there, and the moves that the trie does not give it, which are those of its fallback.
	fallback := make([]uint16, len(k.next))
	queue := make([]uint16, 0, len(k.next))
	for c := range 256 {
		if s := k.next[0][c]; s != 0 {
			queue = append(queue, s)
		}
	}
	for len(queue) > 0 {
		state := queue[0]
		queue = queue[1:]
		k.ends[state] = append(k.ends[state], k.ends[fallback[state]]...)
		for c := range 256 {
			child := k.next[state][c]
			if child == 0 {
				k.next[state][c] = k.next[fallback[state]][c]
				continue
			}
			fallback[child] = k.next[fallback[state]][c]
			queue = append(queue, child)
		}
	}
	// A move on an upper-case letter is the move on its lower case.
	for state := range k.next {
		for c := byte('A'); c <= 'Z'; c++ {
			k.next[state][c] = k.next[state][c+'a'-'A']
		}
	}
	return k, nil
}

// find puts in h where the keywords end in the text, as many as it keeps of each.
func (k *keywordIndex) find(text []byte, h *hits) {
	h.reset()
	if len(k.next) == 1 {
		return
	}
	state := uint16(0)
	for i, c := range text {
		state = k.next[state][c]
		for _, number := range k.ends[state] {
			if len(h.at[number]) < maxHits {
				h.at[number] = append(h.at[number], i+1)
			} else {
				h.dense[number] = true
			}
		}
	}
}
