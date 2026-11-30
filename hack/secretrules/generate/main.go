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

// Command generate writes the rules of a gitleaks rule file as Go code of package secretscan, so that the agent has
// the rules without a parser of TOML or any other module. It refuses a key of the file that it does not know, so that
// a newer rule file that uses something the matcher does not do is not taken in silently.
//
//	go run ./generate -in ../../third_party/gitleaks/gitleaks.toml -source "gitleaks v8.30.1" \
//	    -out ../../internal/agent/secretscan/rules_gitleaks.go
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type file struct {
	Title      string      `toml:"title"`
	MinVersion string      `toml:"minVersion"`
	Allowlist  *allowlist  `toml:"allowlist"`
	Allowlists []allowlist `toml:"allowlists"`
	Rules      []rule      `toml:"rules"`
}

type rule struct {
	ID          string      `toml:"id"`
	Description string      `toml:"description"`
	Regex       string      `toml:"regex"`
	Path        string      `toml:"path"`
	SecretGroup int         `toml:"secretGroup"`
	Entropy     float64     `toml:"entropy"`
	Keywords    []string    `toml:"keywords"`
	Tags        []string    `toml:"tags"`
	Allowlist   *allowlist  `toml:"allowlist"`
	Allowlists  []allowlist `toml:"allowlists"`
}

type allowlist struct {
	Description string   `toml:"description"`
	Condition   string   `toml:"condition"`
	RegexTarget string   `toml:"regexTarget"`
	Regexes     []string `toml:"regexes"`
	Paths       []string `toml:"paths"`
	Stopwords   []string `toml:"stopwords"`
	Commits     []string `toml:"commits"`
	TargetRules []string `toml:"targetRules"`
}

func main() {
	in := flag.String("in", "", "the gitleaks rule file")
	out := flag.String("out", "", "the Go file to write")
	source := flag.String("source", "", "where the rule file comes from, such as \"gitleaks v8.30.1\"")
	flag.Parse()
	if *in == "" || *out == "" || *source == "" {
		fmt.Fprintln(os.Stderr, "generate: -in, -out and -source are all needed")
		os.Exit(2)
	}
	if err := run(*in, *out, *source); err != nil {
		fmt.Fprintf(os.Stderr, "generate: %v\n", err)
		os.Exit(1)
	}
}

func run(in, out, source string) error {
	raw, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var f file
	meta, err := toml.Decode(string(raw), &f)
	if err != nil {
		return fmt.Errorf("%s: %w", in, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, key := range undecoded {
			keys[i] = key.String()
		}
		return fmt.Errorf("%s has keys that the matcher does not know: %s", in, strings.Join(keys, ", "))
	}
	if err := check(f); err != nil {
		return fmt.Errorf("%s: %w", in, err)
	}
	sum := sha256.Sum256(raw)
	code, err := render(f, source, hex.EncodeToString(sum[:]))
	if err != nil {
		return err
	}
	return os.WriteFile(out, code, 0o644)
}

// check refuses what the matcher has no meaning for.
func check(f file) error {
	var problems []error
	seen := map[string]bool{}
	for _, r := range f.Rules {
		switch {
		case r.ID == "":
			problems = append(problems, errors.New("a rule has no id"))
		case seen[r.ID]:
			problems = append(problems, fmt.Errorf("the rule %s is there twice", r.ID))
		case r.Regex == "" && r.Path == "":
			problems = append(problems, fmt.Errorf("the rule %s has neither a regex nor a path", r.ID))
		case r.SecretGroup < 0:
			problems = append(problems, fmt.Errorf("the rule %s has a negative secretGroup", r.ID))
		}
		seen[r.ID] = true
		for _, a := range allowlistsOf(r.Allowlist, r.Allowlists) {
			if len(a.TargetRules) > 0 {
				problems = append(problems, fmt.Errorf("an allowlist of the rule %s has targetRules", r.ID))
			}
			problems = append(problems, checkAllowlist(a))
		}
	}
	for _, a := range allowlistsOf(f.Allowlist, f.Allowlists) {
		problems = append(problems, checkAllowlist(a))
		for _, target := range a.TargetRules {
			if !seen[target] {
				problems = append(problems, fmt.Errorf("a global allowlist targets the rule %s, which is not there", target))
			}
		}
	}
	return errors.Join(problems...)
}

func checkAllowlist(a allowlist) error {
	switch strings.ToUpper(a.Condition) {
	case "", "OR", "AND":
	default:
		return fmt.Errorf("an allowlist has the condition %q", a.Condition)
	}
	switch a.RegexTarget {
	case "", "secret", "match", "line":
	default:
		return fmt.Errorf("an allowlist has the regexTarget %q", a.RegexTarget)
	}
	return nil
}

func allowlistsOf(one *allowlist, many []allowlist) []allowlist {
	if one != nil {
		return append([]allowlist{*one}, many...)
	}
	return many
}

func render(f file, source, sum string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`/*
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

// Code generated by hack/secretrules/generate from third_party/gitleaks/gitleaks.toml. DO NOT EDIT.
//
`)
	fmt.Fprintf(&b, `// The rules, their regular expressions, keywords and allowlists are those of %s
// (https://github.com/gitleaks/gitleaks), Copyright (c) 2019 Zachary Rice, under the MIT licence in
// third_party/gitleaks/LICENSE.

package secretscan

// rulesSource is where the rules come from.
const rulesSource = %q

// rulesSHA256 is the SHA-256 of the rule file that this was generated from.
const rulesSHA256 = %q

// generatedAllowlists are the allowlists of the rule file that are not of one rule.
var generatedAllowlists = []allowlist{
`, source, source, sum)
	for _, a := range allowlistsOf(f.Allowlist, f.Allowlists) {
		writeAllowlist(&b, a)
	}
	b.WriteString("}\n\n// generatedRules are the rules of the rule file, in its order.\nvar generatedRules = []rule{\n")
	for _, r := range f.Rules {
		b.WriteString("{\n")
		fmt.Fprintf(&b, "id: %s,\n", literal(r.ID))
		if r.Regex != "" {
			text := literal(r.Regex)
			// A rule that is a literal token matches its own text, and the file would be a finding of every scanner: the
			// text is written in two pieces.
			if regexp.MustCompile(r.Regex).MatchString(r.Regex) {
				half := len(r.Regex) / 2
				text = literal(r.Regex[:half]) + " + " + literal(r.Regex[half:])
			}
			fmt.Fprintf(&b, "regex: %s,\n", text)
		}
		if r.Path != "" {
			fmt.Fprintf(&b, "path: %s,\n", literal(r.Path))
		}
		if r.SecretGroup != 0 {
			fmt.Fprintf(&b, "secretGroup: %d,\n", r.SecretGroup)
		}
		if r.Entropy != 0 {
			fmt.Fprintf(&b, "entropy: %s,\n", strconv.FormatFloat(r.Entropy, 'g', -1, 64))
		}
		writeList(&b, "keywords", r.Keywords)
		if lists := allowlistsOf(r.Allowlist, r.Allowlists); len(lists) > 0 {
			b.WriteString("allowlists: []allowlist{\n")
			for _, a := range lists {
				writeAllowlist(&b, a)
			}
			b.WriteString("},\n")
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	return format.Source(b.Bytes())
}

func writeAllowlist(b *bytes.Buffer, a allowlist) {
	b.WriteString("{\n")
	if strings.EqualFold(a.Condition, "AND") {
		b.WriteString("all: true,\n")
	}
	if a.RegexTarget != "" && a.RegexTarget != "secret" {
		fmt.Fprintf(b, "target: target%s,\n", strings.ToUpper(a.RegexTarget[:1])+a.RegexTarget[1:])
	}
	writeList(b, "regexes", a.Regexes)
	writeList(b, "paths", a.Paths)
	writeList(b, "stopwords", a.Stopwords)
	writeList(b, "commits", a.Commits)
	writeList(b, "targetRules", a.TargetRules)
	b.WriteString("},\n")
}

func writeList(b *bytes.Buffer, name string, values []string) {
	if len(values) == 0 {
		return
	}
	fmt.Fprintf(b, "%s: []string{\n", name)
	for _, v := range values {
		fmt.Fprintf(b, "%s,\n", literal(v))
	}
	b.WriteString("},\n")
}

// literal is a Go string literal of s: a raw one when it can be, so that a regular expression reads as in the rule
// file.
func literal(s string) string {
	control := func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }
	if !strings.ContainsAny(s, "`\r") && !slices.ContainsFunc([]rune(s), control) {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}
