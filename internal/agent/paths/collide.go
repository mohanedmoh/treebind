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
	"strings"
	"unicode"
	"unicode/utf8"
)

// Collisions returns the names that differ only in case among names, which are files as a tree of Git lists them, with
// slashes, and the directories on the way to them: a volume that folds case holds only one of such a pair (docs/adr/0079).
// Each pair is said once, the spelling that came first before the other, at most limit of them, and none is nil. Letters
// fold as Unicode folds them one by one, and a name that is not UTF-8 folds its ASCII letters only.
func Collisions(names []string, limit int) [][2]string {
	// The spelling that each folded name, of a file or a directory, was first seen with.
	seen := make(map[string]string, len(names))
	said := map[string]bool{}
	var found [][2]string
	for _, name := range names {
		for end := 0; end <= len(name) && len(found) < limit; end++ {
			if end < len(name) && name[end] != '/' {
				continue
			}
			prefix := name[:end]
			folded := foldName(prefix)
			first, ok := seen[folded]
			if !ok {
				seen[folded] = prefix
				continue
			}
			if first != prefix {
				if !said[prefix] {
					said[prefix] = true
					found = append(found, [2]string{first, prefix})
				}
				// What is below a directory that collides is not another collision to say.
				break
			}
		}
	}
	return found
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
