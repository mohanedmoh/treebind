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
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The findings of gitleaks itself on the corpus are in testdata/gitleaks-golden.json, made once by hack/secretrules/golden,
// which imports gitleaks, so that the agent does not. make secret-golden makes them again: it writes the corpus with
// -corpus and has the tool scan it.

var corpusDir = flag.String("corpus", "", "write the corpus of TestGitleaksAgreement to this directory and compare nothing")

// golden is the file that hack/secretrules/golden writes.
type golden struct {
	// Source is the release of gitleaks, and Corpus the digest of the corpus that it scanned.
	Source, Corpus string
	// All are the findings with every rule, and Default those without GenericRule.
	All, Default []goldenFinding
}

// goldenFinding is a finding as both sides give it: the file, the rule, the line that the match starts on (from 1), and
// the first 8 bytes of the SHA-256 of the secret, in hexadecimal. The secret itself is in neither.
type goldenFinding struct {
	File        string `json:"file"`
	Rule        string `json:"rule"`
	Line        int    `json:"line"`
	Fingerprint string `json:"fingerprint"`
}

func (g goldenFinding) String() string {
	return fmt.Sprintf("%s:%d %s %s", g.File, g.Line, g.Rule, g.Fingerprint)
}

func TestGitleaksAgreement(t *testing.T) {
	c := buildCorpus()
	digest := c.digest()
	if *corpusDir != "" {
		for p, content := range c {
			name := filepath.Join(*corpusDir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Skipf("wrote the corpus of %d files, of the digest %x, to %s", len(c), digest, *corpusDir)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "gitleaks-golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want golden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if want.Corpus != hex.EncodeToString(digest[:]) {
		t.Fatalf("the corpus is not the one that the golden findings are of: run make secret-golden")
	}
	if want.Source != Source {
		t.Fatalf("the golden findings are of %s and the rules of %s: run make secret-golden", want.Source, Source)
	}
	for _, mode := range []struct {
		name    string
		generic bool
		want    []goldenFinding
	}{{"default", false, want.Default}, {"with " + GenericRule, true, want.All}} {
		t.Run(mode.name, func(t *testing.T) {
			s := newScanner(t, Options{Generic: mode.generic})
			got := findingsOf(s, c)
			missed, extra := difference(mode.want, got), difference(got, mode.want)
			for _, f := range missed {
				t.Errorf("gitleaks finds %s, and the matcher does not", f)
			}
			for _, f := range extra {
				t.Errorf("the matcher finds %s, and gitleaks does not", f)
			}
			rules := map[string]bool{}
			for _, f := range got {
				rules[f.Rule] = true
			}
			t.Logf("%d findings of %d rules in %d files; gitleaks has %d", len(got), len(rules), len(c), len(mode.want))
		})
	}
}

// TestTheCorpusExercisesTheRules holds that the generated text finds nearly every rule in its own file, so that the
// agreement is not that of two matchers that find nothing.
func TestTheCorpusExercisesTheRules(t *testing.T) {
	c := buildCorpus()
	s := newScanner(t, Options{Generic: true})
	found := map[string]bool{}
	for _, f := range findingsOf(s, c) {
		if strings.TrimSuffix(strings.TrimPrefix(f.File, "rules/"), filepath.Ext(f.File)) == f.Rule || pathOfRule[f.Rule] == f.File {
			found[f.Rule] = true
		}
	}
	var none []string
	for _, r := range generatedRules {
		if !found[r.id] {
			none = append(none, r.id)
		}
	}
	t.Logf("%d of %d rules find their own text; not: %s", len(generatedRules)-len(none), len(generatedRules), strings.Join(none, ", "))
	if len(none) > len(generatedRules)/20 {
		t.Errorf("%d rules find nothing in their own text, more than one in twenty: %s", len(none), strings.Join(none, ", "))
	}
}

// findingsOf scans each file of the corpus whole, in the order of the paths.
func findingsOf(s *Scanner, c corpus) []goldenFinding {
	var all []goldenFinding
	for _, p := range slices.Sorted(maps.Keys(c)) {
		content := []byte(c[p])
		f := s.File(p)
		f.found = func(rule string, start, _ int64, secret []byte) {
			sum := sha256.Sum256(secret)
			all = append(all, goldenFinding{File: p, Rule: rule, Line: 1 + bytes.Count(content[:start], []byte("\n")), Fingerprint: hex.EncodeToString(sum[:8])})
		}
		_, _ = f.Write(content)
		f.Close()
	}
	sortFindings(all)
	return all
}

func sortFindings(list []goldenFinding) {
	slices.SortFunc(list, func(a, b goldenFinding) int {
		return strings.Compare(fmt.Sprintf("%s\x00%08d\x00%s\x00%s", a.File, a.Line, a.Rule, a.Fingerprint),
			fmt.Sprintf("%s\x00%08d\x00%s\x00%s", b.File, b.Line, b.Rule, b.Fingerprint))
	})
}

// difference is what a has more of than b, counting each finding as often as it is there.
func difference(a, b []goldenFinding) []goldenFinding {
	left := map[goldenFinding]int{}
	for _, f := range b {
		left[f]++
	}
	var more []goldenFinding
	for _, f := range a {
		if left[f] > 0 {
			left[f]--
			continue
		}
		more = append(more, f)
	}
	return more
}
