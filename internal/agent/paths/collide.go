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

package paths

import (
	"hash/maphash"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Collisions returns the names that differ only in case among the names that list gives to each, which are files as a tree of
// Git lists them, with slashes, and the directories on the way to them: a volume that folds case holds only one of such a pair
// (docs/adr/0079). Each pair is said once, the spelling that came first before the other, at most limit of them, and none is
// nil. Letters fold as Unicode folds them one by one, and a name that is not UTF-8 folds its ASCII letters only.
//
// It holds a hash of each name and not the name, so that the names of a large tree fit in the memory of the agent, and calls
// list once more when there is such a pair, to find how the two are spelled.
func Collisions(list func(each func(name string) error) error, limit int) ([][2]string, error) {
	seed := maphash.MakeSeed()
	// The hash of the spelling that each folded name was first seen with, by the hash of the folded name.
	seen := map[uint64]uint64{}
	// The folded names that have two spellings, by their hash, in the order that they were found.
	var twice []uint64
	found := map[uint64]*[2]string{}
	err := list(func(name string) error {
		for prefix := range namesOf(name) {
			folded, spelled := maphash.String(seed, foldName(prefix)), maphash.String(seed, prefix)
			first, ok := seen[folded]
			if !ok {
				seen[folded] = spelled
				continue
			}
			if first != spelled {
				if found[folded] == nil && len(twice) < limit {
					twice, found[folded] = append(twice, folded), &[2]string{}
				}
				// What is below a directory that collides is not another collision to say.
				break
			}
		}
		return nil
	})
	if err != nil || len(twice) == 0 {
		return nil, err
	}
	err = list(func(name string) error {
		for prefix := range namesOf(name) {
			pair := found[maphash.String(seed, foldName(prefix))]
			switch {
			case pair == nil || prefix == pair[0] || pair[1] != "":
			case pair[0] == "":
				pair[0] = strings.Clone(prefix)
			default:
				pair[1] = strings.Clone(prefix)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	for _, folded := range twice {
		// Two folded names with one hash are one entry here, and not a pair.
		if pair := *found[folded]; pair[1] != "" && foldName(pair[0]) == foldName(pair[1]) {
			pairs = append(pairs, pair)
		}
	}
	return pairs, nil
}

// namesOf are the directories on the way to the file of the name, from the top, and the name.
func namesOf(name string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for end := range len(name) {
			if name[end] == '/' && !yield(name[:end]) {
				return
			}
		}
		yield(name)
	}
}

// foldName is the name that two names that differ only in case have in common.
func foldName(name string) string {
	if !utf8.ValidString(name) {
		return foldASCII(name)
	}
	return strings.Map(foldRune, name)
}

// foldRune is the least of the letters that Unicode holds to be the same letter in another case.
func foldRune(r rune) rune {
	least := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		least = min(least, next)
	}
	return least
}
