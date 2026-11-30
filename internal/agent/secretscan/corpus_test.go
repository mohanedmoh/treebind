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

// The corpus that the matcher and gitleaks both scan (TestGitleaksAgreement). It is made when the test runs, and never
// written to the repository: for every rule, text that its regular expression matches, made from the expression by a
// random source with a fixed seed, and cases written by hand for what the rules do around a match. The same program
// makes the same corpus, and its digest is in the golden file, so that a corpus that changed is told apart from a matcher
// that did.

import (
	"crypto/sha256"
	"encoding/binary"
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
)

// corpus is files by their paths.
type corpus map[string]string

// digest is the SHA-256 of the paths and contents of the corpus, in the order of the paths.
func (c corpus) digest() [sha256.Size]byte {
	h := sha256.New()
	for _, p := range slices.Sorted(maps.Keys(c)) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
		binary.BigEndian.PutUint64(n[:], uint64(len(c[p])))
		h.Write(n[:])
		h.Write([]byte(c[p]))
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// pathOfRule is the file of a rule's generated text, which has to be a path that the rule matches.
var pathOfRule = map[string]string{
	"freemius-secret-key":    "rules/freemius-secret-key.php",
	"hashicorp-tf-password":  "rules/hashicorp-tf-password.tf",
	"kubernetes-secret-yaml": "rules/kubernetes-secret-yaml.yaml",
	"nuget-config-password":  "rules/nuget-config-password/nuget.config",
	"pkcs12-file":            "rules/pkcs12-file.p12",
}

// buildCorpus makes the corpus.
func buildCorpus() corpus {
	c := corpus{}
	for _, r := range generatedRules {
		p := pathOfRule[r.id]
		if p == "" {
			p = "rules/" + r.id + ".txt"
		}
		if r.regex == "" {
			c[p] = "content of a file that a rule finds by its name\n"
			continue
		}
		re, err := syntax.Parse(r.regex, syntax.Perl)
		if err != nil {
			panic(err)
		}
		h := fnv.New64a()
		h.Write([]byte(r.id))
		seed := h.Sum64()
		var b strings.Builder
		for variant := range 6 {
			g := generator{r: rand.New(rand.NewPCG(seed, uint64(variant))), constant: variant == 4}
			text := g.of(re)
			switch variant {
			case 1:
				text = `value: "` + text + `"`
			case 2:
				text = "    " + text + ";"
			case 3:
				if len(r.keywords) > 0 {
					text = r.keywords[0] + " " + text
				}
			case 5:
				text = `{"x": "` + text + `"}`
			}
			b.WriteString(text + "\n")
		}
		c[p] = b.String()
	}
	maps.Copy(c, handWritten())
	return c
}

// generator makes a text that a regular expression matches. constant takes the first byte of every class, which makes a
// text of low entropy.
type generator struct {
	r        *rand.Rand
	constant bool
	b        strings.Builder
}

func (g *generator) of(re *syntax.Regexp) string {
	g.b.Reset()
	g.walk(re)
	return g.b.String()
}

func (g *generator) walk(re *syntax.Regexp) {
	switch re.Op {
	case syntax.OpLiteral:
		for _, c := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 && g.r.IntN(3) == 0 {
				if unicode.IsUpper(c) {
					c = unicode.ToLower(c)
				} else {
					c = unicode.ToUpper(c)
				}
			}
			g.b.WriteRune(c)
		}
	case syntax.OpCharClass:
		g.b.WriteRune(g.pick(re.Rune))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		g.b.WriteRune(g.pick([]rune{'a', 'z', '0', '9'}))
	case syntax.OpCapture:
		g.walk(re.Sub[0])
	case syntax.OpStar:
		g.repeat(re.Sub[0], 0, 2)
	case syntax.OpPlus:
		g.repeat(re.Sub[0], 1, 3)
	case syntax.OpQuest:
		g.repeat(re.Sub[0], 0, 1)
	case syntax.OpRepeat:
		top := re.Max
		if top < 0 || top > re.Min+3 {
			top = re.Min + 3
		}
		g.repeat(re.Sub[0], re.Min, top)
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			g.walk(sub)
		}
	case syntax.OpAlternate:
		// An alternative that is an assertion alone, such as the end of the text, is not taken when another can be.
		choices := slices.DeleteFunc(slices.Clone(re.Sub), func(sub *syntax.Regexp) bool { return assertion(sub) })
		if len(choices) == 0 {
			choices = re.Sub
		}
		g.walk(choices[g.r.IntN(len(choices))])
	default:
		// The assertions, which take no text.
	}
}

func assertion(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary,
		syntax.OpNoWordBoundary, syntax.OpEmptyMatch:
		return true
	}
	return false
}

func (g *generator) repeat(re *syntax.Regexp, least, most int) {
	n := least
	if most > least {
		n += g.r.IntN(most - least + 1)
	}
	for range n {
		g.walk(re)
	}
}

// pick takes a character of a class, given as pairs of the ends of its ranges: a letter or a digit when it has some, most
// of the time, else another printable ASCII character, else the first of the class.
func (g *generator) pick(ranges []rune) rune {
	var alnum, printable []rune
	for i := 0; i+1 < len(ranges); i += 2 {
		for c := max(ranges[i], ' '); c <= min(ranges[i+1], '~'); c++ {
			printable = append(printable, c)
			if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
				alnum = append(alnum, c)
			}
		}
	}
	if ranges[0] <= '\t' && '\t' <= ranges[1] {
		printable = append(printable, '\t')
	}
	from := printable
	if len(alnum) > 0 && (len(printable) == len(alnum) || g.r.IntN(10) > 0) {
		from = alnum
	}
	if len(from) == 0 {
		return ranges[0]
	}
	if g.constant {
		return from[0]
	}
	return from[g.r.IntN(len(from))]
}

// handWritten are the cases around a match: allowlists, paths, entropy, groups, lines and bytes.
func handWritten() corpus {
	token := githubToken(1000)
	other := githubToken(1001)
	hex32 := func(seed uint64) string { return random(seed, 32, "0123456789abcdef") }
	digits := func(seed uint64, n int) string { return random(seed, n, "0123456789") }
	pem := privateKey(1002, 25)
	opensshKey := "-----" + "BEGIN OPENSSH PRIVATE" + " KEY-----\n" + random(1003, 70, alphabet64) + "\n" + random(1004, 70, alphabet64) +
		"\n-----" + "END OPENSSH PRIVATE" + " KEY-----\n"
	base64Value := func(seed uint64) string { return random(seed, 24, alphabet64) + "==" }
	kubernetesSecret := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: app\ntype: Opaque\ndata:\n  password: " + base64Value(1005) + "\n"
	vaultTail := random(1006, 24, alnum)
	vaultTail = vaultTail[:3] + "7" + vaultTail[4:]
	return corpus{
		"extra/pem-rsa.txt":                   "a key:\n" + pem + "after\n",
		"extra/pem-openssh":                   opensshKey,
		"extra/pem-two.txt":                   pem + "\n" + privateKey(1007, 3),
		"extra/pem-short.txt":                 "-----" + "BEGIN RSA PRIVATE" + " KEY-----\nabc\n-----" + "END RSA PRIVATE" + " KEY-----\n",
		"extra/node_modules/pkg/index.js":     "module.exports = '" + token + "'\n",
		"extra/vendor/modules.txt":            token + "\n",
		"extra/go.sum":                        token + "\n",
		"extra/picture.PNG":                   token + "\n",
		"extra/gitleaks.toml":                 token + "\n",
		"extra/@octokit/auth-token/README.md": token + "\n",
		"extra/cert.p12":                      "x",
		"extra/CERT.PFX":                      "y",
		"extra/dir.p12/inner.txt":             "z",
		"extra/k8s/secret.yaml":               kubernetesSecret,
		"extra/k8s/templated.yaml":            "kind: Secret\ndata:\n  password: {{ .Values.password }}\n",
		"extra/k8s/two-documents.yaml":        "kind: ConfigMap\n---\nkind: Secret\nmetadata:\n  name: x\n---\ndata:\n  key: " + base64Value(1008) + "\n",
		"extra/k8s/data-first.yml":            "data:\n  token: " + base64Value(1009) + "\nkind: Secret\n",
		"extra/generic.env": strings.Join([]string{
			`password = "` + random(1010, 14, alnum) + digits(1011, 3) + `"`,
			`api_key: "` + random(1012, 30, alnum) + `"`,
			`secret_token=` + random(1013, 20, "abcdefghijklmnopqrstuvwxyz"),
			`password = "MyAccount` + digits(1014, 9) + `"`,
			`PASSWORD="XYZACCOUNT` + digits(1015, 9) + `"`,
			`RUN --mount=type=secret,id=` + random(1016, 20, alnum) + `7 make`,
			`import { token1234567890abc } from "./secrets"`,
			`api_version = "` + random(1017, 16, alnum) + `1"`,
			`password = "${SOME_PASSWORD}"`,
			`token: true`,
			`key = "{{ .Values.key }}"`,
			`credential: "` + strings.Repeat("a", 20) + `"`,
			`auth_token=` + random(1018, 40, alphabet64) + `9`,
			`client_secret: '` + random(1019, 20, alnum) + `5'`,
			`access_key = "AbCdEfGhIjKlMnOpQrSt"`,
		}, "\n") + "\n",
		"extra/generic-overlap.env": strings.Join([]string{
			`password = "` + random(1035, 14, alnum) + digits(1036, 3) + `" and ` + other,
			`api_token = "xyz` + token + `"`,
			`auth = "` + token + `"`,
			`secret = "` + token + `"` + " " + token,
			`token = "` + random(1037, 30, alnum) + `1"`,
			`token2 = "` + other[:20] + `"`,
			`sonar_token = "` + random(1038, 40, "abcdefghijklmnopqrstuvwxyz0123456789") + `"`,
		}, "\n") + "\n",
		"extra/generic-elsewhere.env": "password = \"" + random(1039, 39, "abcdefghijklmnopqrstuvwxyz") + "1\"\n\nsonar_token = \"" +
			random(1039, 39, "abcdefghijklmnopqrstuvwxyz") + "1\"\n",
		"extra/generic-contained.env": "password = \"" + random(1041, 20, "abcdefghijklmnopqrstuvwxyz") + "3\" sonar_token = \"" +
			random(1041, 20, "abcdefghijklmnopqrstuvwxyz") + "3" + random(1042, 19, "abcdefghijklmnopqrstuvwxyz") + "\"\n",
		"extra/generic-same-line.env": "password = \"" + random(1040, 39, "abcdefghijklmnopqrstuvwxyz") + "2\" sonar_token = \"" +
			random(1040, 39, "abcdefghijklmnopqrstuvwxyz") + "2\"\n",
		"extra/allow-comment.go": "var t = \"" + token + "\" // gitleaks:allow\n",
		"extra/binary.dat":       "\x00\x01\x02" + token + "\x00\xff\xfe",
		"extra/unicode.txt":      "é" + token + " 日本\n",
		"extra/same-line.txt":    token + " " + other + " " + token + "\n" + token + "\n",
		"extra/crlf.txt":         "a\r\n" + token + "\r\nb\r\n",
		"extra/no-newline.txt":   "x " + token,
		"extra/vault.hcl":        "token = \"s." + vaultTail + "\"\nother = \"s." + random(1020, 24, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") + "\"\n",
		"extra/sonar.properties": "sonar.login=" + random(1021, 40, "abcdefghijklmnopqrstuvwxyz0123456789") + "\nsonar_token: \"sqp_" +
			random(1022, 40, "abcdefghijklmnopqrstuvwxyz0123456789") + "\"\n",
		"extra/entropy.txt": "adobe_client_id = \"" + strings.Repeat("abcd", 8) + "\"\nadobe_client_id = \"" + strings.Repeat("abcd", 7) + "abce\"\n" +
			"adobe_client_id = \"" + strings.Repeat("ab", 16) + "\"\n" + "adobe_client_id = \"" + hex32(1023) + "\"\n",
		"extra/facebook.txt": "fb " + digits(1024, 15) + "|" + random(1025, 30, "abcdefghijklmnopqrstuvwxyz0123456789") + "\n",
		"extra/fetch.sh": "cu" + "rl -u \"admin:" + random(1026, 12, alnum) + "\" https://example.org\ncu" + "rl --user '" + random(1027, 8, alnum) + ":" +
			random(1028, 12, alnum) + "' https://example.org\n",
		"extra/aws.txt": "AKIA" + random(1029, 16, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") + "\nAKIA" + strings.Repeat("A", 16) + "\n" +
			"AKIA" + random(1030, 16, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") + "EXAMPLE\n",
		"extra/empty.txt": "",
		"extra/multi.json": "{\n  \"github\": \"" + token + "\",\n  \"adobe_client_id\": \"" + hex32(1031) + "\",\n  \"slack\": \"xox" + "b-" +
			digits(1032, 11) + "-" + digits(1033, 12) + "-" + random(1034, 24, alnum) + "\"\n}\n",
	}
}
