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

// Package secretscan finds what looks like a secret in the content of a file, by the rules of gitleaks (rules_gitleaks.go,
// from third_party/gitleaks), matched by code of its own (docs/adr/0055). A rule finds a secret where:
//
//   - the path of the file matches the path of the rule, when the rule has one. A rule with only a path finds every file of
//     such a path;
//   - the content holds one of the keywords of the rule, in any case of its ASCII letters, when the rule has keywords;
//   - the regular expression of the rule matches. The secret is the group that the rule names, or else the first group that
//     took part in the match, or else the whole match;
//   - the secret has more than the entropy of the rule, when the rule has one: its Shannon entropy in bits a byte;
//   - and no allowlist takes the match. An allowlist of the rule file that is not of one rule is for the rules that it
//     names, or for all. An allowlist takes a match when one of its lists does, or with the condition AND, when each of its
//     lists that is not empty does: a path pattern matches the path of the file, a regular expression matches the secret,
//     the match or the lines of the match (its target), a stopword is in the secret, in any case of its letters. A list of
//     commits takes nothing here: the content is in no commit yet.
//
// The content is read in windows of a bounded size, which overlap by a bounded size too: a match that is not longer than
// the overlap is in a whole window wherever the cuts fall, and a match is reported by the one window that it starts in,
// before the part that the next window has again. A window ends after a line, when it can, so that a match that starts at
// the start of a line sees one. The keywords are looked for in a window, which can make a rule match in a window in which
// a rule file scanned whole would not have matched it. A rule whose every match holds one of its keywords is matched only
// around the places of its keywords (regions.go), which finds what the whole window has and takes a fraction of the time.
//
// A comment that allows a line, as gitleaks reads one, is not honoured: what is allowed is decided by the configuration
// of the Treebind, which the repository cannot change.
//
// What was matched is never kept: a finding is the rule and a SHA-256 of the secret, which tells two findings apart and
// says nothing of the secret to what prints it.
package secretscan

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
)

const (
	// GenericRule is the rule of gitleaks that finds a value that looks random beside a name such as password or key. It
	// is off unless Options.Generic turns it on: it is the broadest rule, finds much that is not a secret, and alone takes
	// about half of the time of a scan.
	GenericRule = "generic-api-key"

	// defaultWindow is the most bytes of content that a scan holds, and defaultOverlap how many of them the next window
	// has again: the longest match that is always found. A private key of 16384 bits takes about 13 KiB.
	defaultWindow  = 1 << 20
	defaultOverlap = 64 << 10

	// maxFindings is the most findings that one scan keeps. More are not kept, and the scan says so (Findings.NotIn).
	maxFindings = 1000
)

// Source is where the rules come from.
const Source = rulesSource

// Options say how a Scanner scans.
type Options struct {
	// Generic turns on GenericRule.
	Generic bool
}

// Scanner holds the rules, ready to match. It does not change once it is made, and can be used by several scans at once.
type Scanner struct {
	rules    []*compiledRule
	keywords *keywordIndex
	// lengths are the lengths of the keywords, by their numbers.
	lengths []int
	// window and overlap are defaultWindow and defaultOverlap, and smaller in a test.
	window, overlap int
	// noRegions matches every rule against the whole window, for a test (regions.go).
	noRegions bool
}

type compiledRule struct {
	id string
	// re is nil for a rule of a path only, and path is nil for a rule of any path.
	re, path *regexp.Regexp
	group    int
	entropy  float64
	// keywords are the numbers of the keywords of the rule in the index, and nil when it has none.
	keywords []int
	// span is the most bytes of a match when every match holds a keyword (regions.go), and -1 when not.
	span int
	// allowlists are those of the rule file that are for this rule, and then its own.
	allowlists []*compiledAllowlist
}

type compiledAllowlist struct {
	all            bool
	target         target
	regexes, paths []*regexp.Regexp
	// stopwords are in lower case.
	stopwords []string
	commits   bool
}

// New compiles the rules.
func New(o Options) (*Scanner, error) {
	global := make([]*compiledAllowlist, len(generatedAllowlists))
	for i, a := range generatedAllowlists {
		compiled, err := compileAllowlist(a)
		if err != nil {
			return nil, fmt.Errorf("secretscan: an allowlist of the rule file: %w", err)
		}
		global[i] = compiled
	}
	s := &Scanner{window: defaultWindow, overlap: defaultOverlap}
	var keywords []string
	numbers := map[string]int{}
	for _, r := range generatedRules {
		if r.id == GenericRule && !o.Generic {
			continue
		}
		compiled, err := compileRule(r)
		if err != nil {
			return nil, fmt.Errorf("secretscan: the rule %s: %w", r.id, err)
		}
		for i, a := range generatedAllowlists {
			if len(a.targetRules) == 0 || slices.Contains(a.targetRules, r.id) {
				compiled.allowlists = append(compiled.allowlists, global[i])
			}
		}
		own := compiled.allowlists
		for _, a := range r.allowlists {
			list, err := compileAllowlist(a)
			if err != nil {
				return nil, fmt.Errorf("secretscan: an allowlist of the rule %s: %w", r.id, err)
			}
			own = append(own, list)
		}
		compiled.allowlists = own
		for _, keyword := range r.keywords {
			keyword = strings.ToLower(keyword)
			number, known := numbers[keyword]
			if !known {
				number = len(keywords)
				numbers[keyword] = number
				keywords = append(keywords, keyword)
			}
			compiled.keywords = append(compiled.keywords, number)
		}
		s.rules = append(s.rules, compiled)
	}
	index, err := newKeywordIndex(keywords)
	if err != nil {
		return nil, fmt.Errorf("secretscan: the keywords of the rule file: %w", err)
	}
	s.keywords = index
	for _, keyword := range keywords {
		s.lengths = append(s.lengths, len(keyword))
	}
	return s, nil
}

func compileRule(r rule) (*compiledRule, error) {
	c := &compiledRule{id: r.id, group: r.secretGroup, entropy: r.entropy, span: -1}
	var err error
	if r.regex != "" {
		if c.re, err = regexp.Compile(r.regex); err != nil {
			return nil, err
		}
		parsed, err := syntax.Parse(r.regex, syntax.Perl)
		if err != nil {
			return nil, err
		}
		keywords := make([]string, len(r.keywords))
		for i, keyword := range r.keywords {
			keywords[i] = strings.ToLower(keyword)
		}
		if requires(parsed, keywords) {
			c.span = span(parsed)
		}
		if c.group > c.re.NumSubexp() {
			return nil, fmt.Errorf("the secret group %d is not a group of the regular expression", c.group)
		}
	}
	if r.path != "" {
		if c.path, err = regexp.Compile(r.path); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func compileAllowlist(a allowlist) (*compiledAllowlist, error) {
	c := &compiledAllowlist{all: a.all, target: a.target, commits: len(a.commits) > 0}
	for _, list := range []struct {
		from []string
		to   *[]*regexp.Regexp
	}{{a.regexes, &c.regexes}, {a.paths, &c.paths}} {
		for _, expression := range list.from {
			re, err := regexp.Compile(expression)
			if err != nil {
				return nil, err
			}
			*list.to = append(*list.to, re)
		}
	}
	for _, stopword := range a.stopwords {
		c.stopwords = append(c.stopwords, strings.ToLower(stopword))
	}
	return c, nil
}

// File begins the scan of the content of the file at path, which is relative to the synced directory and has slashes.
// The content is written to it, and Close returns what it found.
func (s *Scanner) File(path string) *File {
	f := &File{s: s, path: path, hits: newHits(s.keywords.count)}
	for _, r := range s.rules {
		if r.path != nil && !r.path.MatchString(path) {
			continue
		}
		if r.re == nil {
			f.byPath = append(f.byPath, r)
			continue
		}
		f.rules = append(f.rules, r)
	}
	return f
}

// File is the scan of one content. It is not safe for concurrent use.
type File struct {
	s    *Scanner
	path string
	// rules are the rules of a regular expression that a file of the path can match, and byPath those of a path only that
	// it matches.
	rules, byPath []*compiledRule
	// buf is the window that is being filled, and base where it starts in the content.
	buf  []byte
	base int64
	// hits are where the keywords of the window are.
	hits   *hits
	result Findings
	// found, when it is set, is told of each finding, with where it is in the content: it is for the tests.
	found func(rule string, start, end int64, secret []byte)
}

// Write takes the next bytes of the content. It never fails.
func (f *File) Write(p []byte) (int, error) {
	written := len(p)
	for len(p) > 0 {
		n := min(f.s.window-len(f.buf), len(p))
		f.buf = append(f.buf, p[:n]...)
		p = p[n:]
		if len(f.buf) == f.s.window {
			f.next()
		}
	}
	return written, nil
}

// Close scans what is left, and returns what the whole content holds. The File is not to be used after it.
func (f *File) Close() Findings {
	f.match(len(f.buf))
	for _, r := range f.byPath {
		if !f.allowed(r, nil, nil, nil) {
			f.add(r, 0, 0, nil)
		}
	}
	f.buf = nil
	return f.result
}

// next scans a full window as far as where the next one begins, and makes the window that.
func (f *File) next() {
	start := len(f.buf) - f.s.overlap
	// The next window begins at the start of a line when one begins in the overlap that is before the start.
	if line := bytes.LastIndexByte(f.buf[max(0, start-f.s.overlap):start], '\n'); line >= 0 {
		start = max(0, start-f.s.overlap) + line + 1
	}
	f.match(start)
	f.base += int64(start)
	f.buf = f.buf[:copy(f.buf, f.buf[start:])]
}

// match finds the matches of the window that start before limit.
func (f *File) match(limit int) {
	window := f.buf
	if len(window) == 0 {
		return
	}
	f.s.keywords.find(window, f.hits)
	// A finding of GenericRule is not one when another rule found the same secret on the same line: the other says better
	// what it is. The lines are told apart by where they start in the window.
	type place struct {
		line   int
		secret string
	}
	var generic [][]int
	var genericRule *compiledRule
	others := map[place]bool{}
	for _, r := range f.rules {
		if !r.triggered(f.hits) {
			continue
		}
		for _, m := range f.matches(r, window) {
			if m[0] >= limit {
				break
			}
			secret := r.secretOf(window, m)
			if r.entropy > 0 && entropy(secret) <= r.entropy {
				continue
			}
			if f.allowed(r, secret, window[m[0]:m[1]], func() []byte { return lineOf(window, m[0], m[1]) }) {
				continue
			}
			if r.id == GenericRule {
				generic, genericRule = append(generic, m), r
				continue
			}
			others[place{lineStart(window, m[0]), string(secret)}] = true
			f.add(r, f.base+int64(m[0]), f.base+int64(m[1]), secret)
		}
	}
	for _, m := range generic {
		secret := genericRule.secretOf(window, m)
		if !others[place{lineStart(window, m[0]), string(secret)}] {
			f.add(genericRule, f.base+int64(m[0]), f.base+int64(m[1]), secret)
		}
	}
}

// lineStart is where the line of the byte at i starts in the window.
func lineStart(window []byte, i int) int { return bytes.LastIndexByte(window[:i], '\n') + 1 }

func (r *compiledRule) triggered(h *hits) bool {
	if r.keywords == nil {
		return true
	}
	return slices.ContainsFunc(r.keywords, h.present)
}

// matches are the matches of the rule in the window, in order: in the regions around its keywords when it has them, else
// in the whole window. The places are in the window.
func (f *File) matches(r *compiledRule, window []byte) [][]int {
	regions, ok := regionsOf(r, f.hits, f.s.lengths, window)
	if !ok || f.s.noRegions {
		return r.re.FindAllSubmatchIndex(window, -1)
	}
	var all [][]int
	for _, region := range regions {
		for _, m := range r.re.FindAllSubmatchIndex(window[region[0]:region[1]], -1) {
			for i := range m {
				if m[i] >= 0 {
					m[i] += region[0]
				}
			}
			all = append(all, m)
		}
	}
	return all
}

// secretOf is the secret of a match: the group of the rule, or else the first group that took part, or else the match.
func (r *compiledRule) secretOf(window []byte, m []int) []byte {
	if r.group > 0 {
		if m[2*r.group] >= 0 {
			return window[m[2*r.group]:m[2*r.group+1]]
		}
		return window[m[0]:m[1]]
	}
	for g := 2; g+1 < len(m); g += 2 {
		if m[g] >= 0 {
			return window[m[g]:m[g+1]]
		}
	}
	return window[m[0]:m[1]]
}

// lineOf is the lines of the window that the bytes from start to end are on, whole.
func lineOf(window []byte, start, end int) []byte {
	from := bytes.LastIndexByte(window[:start], '\n') + 1
	to := len(window)
	if i := bytes.IndexByte(window[end:], '\n'); i >= 0 {
		to = end + i
	}
	return window[from:to]
}

// allowed says whether an allowlist of the rule takes the match. line is called only when it is needed.
func (f *File) allowed(r *compiledRule, secret, match []byte, line func() []byte) bool {
	for _, a := range r.allowlists {
		if a.takes(f.path, secret, match, line) {
			return true
		}
	}
	return false
}

func (a *compiledAllowlist) takes(path string, secret, match []byte, line func() []byte) bool {
	var checks []func() bool
	if a.commits {
		checks = append(checks, func() bool { return false })
	}
	if len(a.paths) > 0 {
		checks = append(checks, func() bool { return anyMatch(a.paths, []byte(path)) })
	}
	if len(a.regexes) > 0 {
		checks = append(checks, func() bool {
			switch a.target {
			case targetSecret:
				return anyMatch(a.regexes, secret)
			case targetMatch:
				return anyMatch(a.regexes, match)
			}
			if line == nil {
				return anyMatch(a.regexes, nil)
			}
			return anyMatch(a.regexes, line())
		})
	}
	if len(a.stopwords) > 0 {
		checks = append(checks, func() bool {
			lower := bytes.ToLower(secret)
			return slices.ContainsFunc(a.stopwords, func(stopword string) bool { return bytes.Contains(lower, []byte(stopword)) })
		})
	}
	if len(checks) == 0 {
		return false
	}
	for _, check := range checks {
		if check() != a.all {
			return !a.all
		}
	}
	return a.all
}

func anyMatch(list []*regexp.Regexp, text []byte) bool {
	return slices.ContainsFunc(list, func(re *regexp.Regexp) bool { return re.Match(text) })
}

func (f *File) add(r *compiledRule, start, end int64, secret []byte) {
	if f.found != nil {
		f.found(r.id, start, end, secret)
	}
	k := key{rule: r.id, sum: sha256.Sum256(secret)}
	if f.result.keys == nil {
		f.result.keys = map[key]struct{}{}
	}
	if _, ok := f.result.keys[k]; ok {
		return
	}
	if len(f.result.keys) >= maxFindings {
		f.result.over = true
		return
	}
	f.result.keys[k] = struct{}{}
}

// entropy is the Shannon entropy of the bytes, in bits a byte.
func entropy(b []byte) float64 {
	if len(b) == 0 {
		return 0
	}
	var counts [256]int
	for _, c := range b {
		counts[c]++
	}
	var h float64
	for _, n := range counts {
		if n > 0 {
			p := float64(n) / float64(len(b))
			h -= p * math.Log2(p)
		}
	}
	return h
}

// Findings is what a scan found: for each finding the rule and a SHA-256 of the secret, and never the text.
type Findings struct {
	keys map[key]struct{}
	// over says that there were more findings than were kept.
	over bool
}

type key struct {
	rule string
	sum  [sha256.Size]byte
}

// Empty says whether nothing was found.
func (f Findings) Empty() bool { return len(f.keys) == 0 && !f.over }

// Rules are the rules that found something, in order, each once.
func (f Findings) Rules() []string {
	rules := map[string]bool{}
	for k := range f.keys {
		rules[k.rule] = true
	}
	return slices.Sorted(maps.Keys(rules))
}

// NotIn is the findings that old does not have: the same rule with the same secret is the same finding wherever it is.
// Findings that were not all kept are new as a whole, because what was not kept cannot be told apart.
func (f Findings) NotIn(old Findings) Findings {
	if f.over {
		return f
	}
	fresh := Findings{}
	for k := range f.keys {
		if _, ok := old.keys[k]; !ok {
			if fresh.keys == nil {
				fresh.keys = map[key]struct{}{}
			}
			fresh.keys[k] = struct{}{}
		}
	}
	return fresh
}

// String names the rules, so that printing findings shows nothing else.
func (f Findings) String() string { return strings.Join(f.Rules(), ", ") }

// GoString is String, for %#v.
func (f Findings) GoString() string { return "secretscan.Findings{" + f.String() + "}" }
