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

// Command golden scans the corpus of the test of package secretscan with gitleaks itself, used as a library, and writes
// what it finds, for the test to compare the matcher of the agent with. It is run once for every release of the rules
// (make secret-golden), and never by the agent or its tests: the agent does not link gitleaks.
//
// It writes the file, the rule, the line and the SHA-256 of the secret of each finding: never a secret.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
)

type finding struct {
	File        string `json:"file"`
	Rule        string `json:"rule"`
	Line        int    `json:"line"`
	Fingerprint string `json:"fingerprint"`
}

type golden struct {
	Source  string    `json:"Source"`
	Corpus  string    `json:"Corpus"`
	All     []finding `json:"All"`
	Default []finding `json:"Default"`
}

func main() {
	corpus := flag.String("corpus", "", "the directory that the test wrote the corpus to")
	rules := flag.String("rules", "", "the gitleaks rule file")
	source := flag.String("source", "", "the release of gitleaks, such as \"gitleaks v8.30.1\"")
	out := flag.String("out", "", "the file to write")
	flag.Parse()
	if *corpus == "" || *rules == "" || *source == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "golden: -corpus, -rules, -source and -out are all needed")
		os.Exit(2)
	}
	if err := run(*corpus, *rules, *source, *out); err != nil {
		fmt.Fprintf(os.Stderr, "golden: %v\n", err)
		os.Exit(1)
	}
}

func run(dir, rules, source, out string) error {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = content
		return nil
	})
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("%s holds no file", dir)
	}
	all, err := detector(rules, nil)
	if err != nil {
		return err
	}
	withoutGeneric, err := detector(rules, []string{"generic-api-key"})
	if err != nil {
		return err
	}
	result := golden{Source: source, Corpus: digest(files), All: scan(all, files), Default: scan(withoutGeneric, files)}
	encoded, err := encode(result)
	if err != nil {
		return err
	}
	return os.WriteFile(out, encoded, 0o644)
}

// encode writes the golden file with a finding on each line, so that a change of the findings is a change of lines.
func encode(g golden) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "{\n  \"Source\": %q,\n  \"Corpus\": %q,\n", g.Source, g.Corpus)
	for i, list := range []struct {
		name     string
		findings []finding
	}{{"All", g.All}, {"Default", g.Default}} {
		fmt.Fprintf(&b, "  %q: [\n", list.name)
		for j, f := range list.findings {
			line, err := json.Marshal(f)
			if err != nil {
				return nil, err
			}
			b.WriteString("    ")
			b.Write(line)
			if j < len(list.findings)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString("  ]")
		if i == 0 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

// detector is a detector of the rule file, without the disabled rules, which are taken out as a configuration that
// extends the file does it. gitleaks:allow comments are not honoured, as the agent does not honour them.
func detector(rules string, disabled []string) (*detect.Detector, error) {
	text, err := os.ReadFile(rules)
	if err != nil {
		return nil, err
	}
	if len(disabled) > 0 {
		abs, err := filepath.Abs(rules)
		if err != nil {
			return nil, err
		}
		quoted := make([]string, len(disabled))
		for i, id := range disabled {
			quoted[i] = fmt.Sprintf("%q", id)
		}
		text = fmt.Appendf(nil, "[extend]\npath = %q\ndisabledRules = [%s]\n", abs, strings.Join(quoted, ", "))
	}
	v := viper.New()
	v.SetConfigType("toml")
	if err := v.ReadConfig(bytes.NewReader(text)); err != nil {
		return nil, err
	}
	var vc config.ViperConfig
	if err := v.Unmarshal(&vc); err != nil {
		return nil, err
	}
	cfg, err := vc.Translate()
	if err != nil {
		return nil, err
	}
	d := detect.NewDetector(cfg)
	d.IgnoreGitleaksAllow = true
	return d, nil
}

func scan(d *detect.Detector, files map[string][]byte) []finding {
	var found []finding
	for _, name := range slices.Sorted(maps.Keys(files)) {
		// Detect takes this type in v8, which v9 replaces.
		fragment := detect.Fragment{Raw: string(files[name]), FilePath: name} //nolint:staticcheck
		for _, f := range d.Detect(fragment) {
			found = append(found, finding{File: name, Rule: f.RuleID, Line: f.StartLine + 1, Fingerprint: fingerprint(f.Secret)})
		}
	}
	slices.SortFunc(found, func(a, b finding) int {
		return strings.Compare(fmt.Sprintf("%s\x00%08d\x00%s\x00%s", a.File, a.Line, a.Rule, a.Fingerprint),
			fmt.Sprintf("%s\x00%08d\x00%s\x00%s", b.File, b.Line, b.Rule, b.Fingerprint))
	})
	return found
}

// fingerprint is the start of the SHA-256 of a secret, which tells secrets apart and gives none away.
func fingerprint(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}

// digest is the digest of the corpus as the test computes it.
func digest(files map[string][]byte) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(name)))
		h.Write(n[:])
		h.Write([]byte(name))
		binary.BigEndian.PutUint64(n[:], uint64(len(files[name])))
		h.Write(n[:])
		h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}
