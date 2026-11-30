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

// The rules as the rule file writes them, which rules_gitleaks.go holds (hack/secretrules/generate writes it).

// target is what the regular expressions of an allowlist are matched against.
type target int

const (
	// targetSecret is the secret: the group of the match that the rule names, or the match.
	targetSecret target = iota
	// targetMatch is the whole match.
	targetMatch
	// targetLine is the lines that the match is on, whole.
	targetLine
)

// rule is a rule of the rule file.
type rule struct {
	id string
	// regex is matched against the content, and path against the path of the file. A rule with only a path finds every file
	// of such a path.
	regex, path string
	// secretGroup is the group of the match that is the secret, when it is not zero.
	secretGroup int
	// entropy is the Shannon entropy, in bits a byte, that a secret has to have more than, when it is not zero.
	entropy float64
	// keywords are the texts of which the content has to hold one, in any case of the letters, before the rule is
	// matched. A rule with none is always matched.
	keywords []string
	// allowlists say which matches are not findings.
	allowlists []allowlist
}

// allowlist says which matches are not findings: those that one of its lists takes, or with all, those that each of its
// lists that is not empty takes.
type allowlist struct {
	all    bool
	target target
	// regexes take a match whose target they match, paths one in a file whose path they match, and stopwords one whose
	// secret holds one of them, in any case of the letters.
	regexes, paths, stopwords []string
	// commits take a match in one of these commits. The content that the agent scans is in none.
	commits []string
	// targetRules, for an allowlist that is not of one rule, are the rules that it is for. It is for all when it is
	// empty.
	targetRules []string
}
