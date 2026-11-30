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
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

// The secrets of the tests are made when they run, from pieces and a random source with a fixed seed, so that no file of
// the repository holds a string that looks like a credential: GitHub refuses a push of one, and scanners report it.

const (
	ruleGitHubPAT  = "github-pat"
	rulePrivateKey = "private-key"

	alnum  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	base64 = alnum + "+/"
)

// random is n bytes of the alphabet, from a source of the seed.
func random(seed uint64, n int, alphabet string) string {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// githubToken is a token of the form of a GitHub personal access token.
func githubToken(seed uint64) string { return "gh" + "p_" + random(seed, 36, alnum) }

// privateKey is a key of the form of a PEM private key of lines base64 lines.
func privateKey(seed uint64, lines int) string {
	var b strings.Builder
	b.WriteString("-----" + "BEGIN RSA PRIVATE" + " KEY-----\n")
	for i := range lines {
		b.WriteString(random(seed+uint64(i), 64, base64) + "\n")
	}
	b.WriteString("-----" + "END RSA PRIVATE" + " KEY-----\n")
	return b.String()
}

func newScanner(t *testing.T, o Options) *Scanner {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// scanOf scans the content as the file of the path, written in pieces of the size.
func scanOf(t *testing.T, s *Scanner, path, content string, piece int) Findings {
	t.Helper()
	f := s.File(path)
	for rest := []byte(content); len(rest) > 0; {
		n := min(piece, len(rest))
		written, err := f.Write(rest[:n])
		if err != nil || written != n {
			t.Fatalf("Write = %d, %v; want %d, nil", written, err, n)
		}
		rest = rest[n:]
	}
	return f.Close()
}

func TestTheRulesAreThoseOfTheVendoredRuleFile(t *testing.T) {
	raw, err := os.ReadFile("../../../third_party/gitleaks/gitleaks.toml")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != rulesSHA256 {
		t.Errorf("third_party/gitleaks/gitleaks.toml has the SHA-256 %s, and the rules were generated from %s: run make secret-rules", got, rulesSHA256)
	}
	if _, err := os.Stat("../../../third_party/gitleaks/LICENSE"); err != nil {
		t.Errorf("the licence of the rules is not beside them: %v", err)
	}
}

func TestEveryRuleCompiles(t *testing.T) {
	s := newScanner(t, Options{Generic: true})
	if got, want := len(s.rules), len(generatedRules); got != want {
		t.Errorf("%d rules with the generic one, want all %d", got, want)
	}
	s = newScanner(t, Options{})
	if got, want := len(s.rules), len(generatedRules)-1; got != want {
		t.Errorf("%d rules by default, want %d: all but %s", got, want, GenericRule)
	}
	for _, r := range s.rules {
		if r.id == GenericRule {
			t.Errorf("%s is on by default", GenericRule)
		}
	}
}

func TestFindings(t *testing.T) {
	token := githubToken(1)
	pem := privateKey(2, 25)
	generic := `db_password = "` + random(3, 20, alnum) + `7"` + "\n"
	cases := []struct {
		name, path, content string
		generic             bool
		want                []string
	}{
		{name: "a token on its own", path: "config/app.yaml", content: "token: " + token + "\n", want: []string{ruleGitHubPAT}},
		{name: "a keyword in upper case", path: "a.env", content: "ADAFRUIT_KEY=" + random(4, 32, "abcdefghijklmnopqrstuvwxyz0123456789") + "\n",
			want: []string{"adafruit-api-key"}},
		{name: "a token of low entropy", path: "a.txt", content: "gh" + "p_" + strings.Repeat("ab", 18) + "\n"},
		{name: "a token below an allowlisted path", path: "web/node_modules/x/index.js", content: token},
		{name: "a token in go.sum", path: "go.sum", content: token},
		{name: "a private key", path: "keys/id_rsa", content: pem, want: []string{rulePrivateKey}},
		{name: "a private key among other lines", path: "notes.md", content: "# keys\n\n" + pem + "\nmore\n", want: []string{rulePrivateKey}},
		{name: "a file of a path that a rule finds", path: "certs/client.p12", content: "binary", want: []string{"pkcs12-file"}},
		{name: "two rules in one file", path: "x.env", content: token + "\n" + pem, want: []string{ruleGitHubPAT, rulePrivateKey}},
		{name: "a password, by default", path: "app.ini", content: generic},
		{name: "a password, with the generic rule", path: "app.ini", content: generic, generic: true, want: []string{GenericRule}},
		{name: "an inline allow comment is not honoured", path: "a.go", content: "x := \"" + token + "\" // gitleaks:allow\n", want: []string{ruleGitHubPAT}},
		{name: "nothing", path: "README.md", content: "# Hello\n\nNothing to see.\n"},
		{name: "empty", path: "empty"},
		{name: "a NUL among the bytes", path: "blob.dat", content: "\x00\x01" + token + "\x00", want: []string{ruleGitHubPAT}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newScanner(t, Options{Generic: tc.generic})
			for _, piece := range []int{1, 7, 4096, 1 << 20} {
				got := scanOf(t, s, tc.path, tc.content, piece)
				if !slices.Equal(got.Rules(), tc.want) {
					t.Errorf("written in pieces of %d: rules %q, want %q", piece, got.Rules(), tc.want)
				}
				if got.Empty() != (len(tc.want) == 0) {
					t.Errorf("written in pieces of %d: Empty() = %v with the rules %q", piece, got.Empty(), got.Rules())
				}
			}
		})
	}
}

// TestPiecesOfTheContent holds that a match is found wherever the windows of the scan cut the content, also one of many
// lines, and that a match is found once.
func TestPiecesOfTheContent(t *testing.T) {
	s := newScanner(t, Options{})
	s.window, s.overlap = 4096, 1024
	pem := privateKey(5, 12) // about 800 bytes, less than the overlap
	token := githubToken(6)
	filler := strings.Repeat(random(7, 63, "abcdefghij klmnop")+"\n", 200)
	for cut := 0; cut < 5000; cut += 37 {
		content := filler[:cut] + pem + filler[:cut%97] + token + "\n" + filler
		var count int
		f := s.File("a.txt")
		f.found = func(rule string, start, _ int64, _ []byte) {
			count++
			if rule == rulePrivateKey && start != int64(cut) {
				t.Errorf("cut %d: the key is found at %d", cut, start)
			}
		}
		_, _ = f.Write([]byte(content))
		if got := f.Close().Rules(); !slices.Equal(got, []string{ruleGitHubPAT, rulePrivateKey}) {
			t.Fatalf("cut %d: rules %q", cut, got)
		}
		if count != 2 {
			t.Fatalf("cut %d: %d matches, want 2", cut, count)
		}
	}
}

func TestNewFindingsAreThoseThatTheOldContentLacks(t *testing.T) {
	s := newScanner(t, Options{})
	one, two := githubToken(10), githubToken(11)
	pem := privateKey(12, 10)
	old := scanOf(t, s, "a.yaml", "a: "+one+"\n"+pem, 4096)
	cases := []struct {
		name, content string
		want          []string
	}{
		{name: "the same", content: "a: " + one + "\n" + pem},
		{name: "moved to another line", content: "\n\nb: c\na: " + one + "\n\n" + pem},
		{name: "a second token", content: "a: " + one + "\nb: " + two + "\n" + pem, want: []string{ruleGitHubPAT}},
		{name: "another key", content: "a: " + one + "\n" + privateKey(13, 10), want: []string{rulePrivateKey}},
		{name: "fewer", content: "a: " + one},
		{name: "none", content: "a: b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scanOf(t, s, "a.yaml", tc.content, 4096).NotIn(old)
			if !slices.Equal(got.Rules(), tc.want) {
				t.Errorf("new rules %q, want %q", got.Rules(), tc.want)
			}
		})
	}
	if got := scanOf(t, s, "a.yaml", "a: "+two, 4096).NotIn(Findings{}); !slices.Equal(got.Rules(), []string{ruleGitHubPAT}) {
		t.Errorf("against nothing: %q", got.Rules())
	}
	if got := scanOf(t, s, "b.p12", "x", 4096).NotIn(scanOf(t, s, "b.p12", "y", 4096)); !got.Empty() {
		t.Errorf("a file that a rule finds by its path is not new when the old one was found too: %q", got.Rules())
	}
}

// TestManyFindingsAreBounded holds that a file with very many secrets takes a bounded memory for them, and that what was
// not kept counts as new.
func TestManyFindingsAreBounded(t *testing.T) {
	s := newScanner(t, Options{})
	var b strings.Builder
	for i := range maxFindings + 10 {
		b.WriteString(githubToken(uint64(100+i)) + "\n")
	}
	found := scanOf(t, s, "many.txt", b.String(), 1<<16)
	if len(found.keys) > maxFindings {
		t.Errorf("%d findings kept, want at most %d", len(found.keys), maxFindings)
	}
	if found.NotIn(found).Empty() {
		t.Errorf("findings that were not all kept are not new against themselves, and should be: what was not kept is unknown")
	}
}

// TestNoMatchedTextIsHeld holds that findings say nothing of what was matched, whatever prints them.
func TestNoMatchedTextIsHeld(t *testing.T) {
	s := newScanner(t, Options{})
	token := githubToken(20)
	found := scanOf(t, s, "a.txt", token, 4096)
	for _, shown := range []string{fmt.Sprint(found), fmt.Sprintf("%+v", found), fmt.Sprintf("%#v", found)} {
		if strings.Contains(shown, token) || strings.Contains(shown, token[4:]) {
			t.Errorf("printed findings hold the token: %s", shown)
		}
	}
}

func TestKeywordIndex(t *testing.T) {
	k := newKeywordIndex([]string{"he", "she", "his", "hers", "ghp_", "s."})
	cases := map[string][]bool{
		"":           {false, false, false, false, false, false},
		"USHERS":     {true, true, false, true, false, false},
		"this.ghp_x": {false, false, true, false, true, true},
		"Ghp_":       {false, false, false, false, true, false},
		"g h p _":    {false, false, false, false, false, false},
	}
	for text, want := range cases {
		found := make([]bool, 6)
		k.find([]byte(text), found)
		if !slices.Equal(found, want) {
			t.Errorf("%q: %v, want %v", text, found, want)
		}
	}
}

func TestShannonEntropy(t *testing.T) {
	for text, want := range map[string]float64{"": 0, "aaaa": 0, "ab": 1, "abcd": 2, "aabb": 1, "abcdefgh": 3} {
		if got := entropy([]byte(text)); got != want {
			t.Errorf("entropy(%q) = %v, want %v", text, got, want)
		}
	}
	if got := entropy(bytes.Repeat([]byte("0123456789abcdef"), 4)); got != 4 {
		t.Errorf("entropy of 16 symbols = %v, want 4", got)
	}
}
