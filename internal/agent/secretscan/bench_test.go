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
	"math/rand/v2"
	"strings"
	"testing"
)

// The benchmarks scan 10 MiB, the largest file that the agent scans, of a few kinds of text, written in the pieces of 32
// KiB in which a file is read. They are how the time that a scan is given was chosen (slowestScan of package commit):
// on one core of an 8-core x86-64 machine, about 6 to 30 MB/s with the default rules, and 1.1 to 2.7 MB/s with GenericRule.

const benchSize = 10 << 20

// The kinds of text of the benchmarks.
const (
	kindConfig = "config"
	kindJSON   = "json"
	kindLogs   = "logs"
	kindCode   = "code"
	kindBase64 = "base64"
)

var kinds = []string{kindConfig, kindJSON, kindLogs, kindCode, kindBase64}

// benchText is size bytes of a kind of text, from a source with a fixed seed.
func benchText(kind string, size int) []byte {
	r := rand.New(rand.NewPCG(7, 11))
	words := []string{"service", "name", "port", "host", "replicas", "image", "token", "secret", "key", "api", "user", "path",
		"enabled", "timeout", "region", "bucket", "password", "github", "slack", "aws", "settings", "value", "data", "auth"}
	word := func() string { return words[r.IntN(len(words))] }
	var b strings.Builder
	for b.Len() < size {
		switch kind {
		case kindConfig:
			fmt.Fprintf(&b, "%s_%s: %s-%d\n", word(), word(), word(), r.IntN(10000))
		case kindJSON:
			fmt.Fprintf(&b, `{"%s": "%s", "%s": %d, "%s": "%s"},`+"\n", word(), random(r.Uint64(), 12, alnum), word(), r.IntN(1e6), word(),
				word())
		case kindLogs:
			fmt.Fprintf(&b, "2026-11-30T12:%02d:%02d.%03dZ INFO %s %s handled in %dms by %s\n", r.IntN(60), r.IntN(60), r.IntN(1000),
				word(), word(), r.IntN(500), word())
		case kindCode:
			fmt.Fprintf(&b, "\tif err := %s.%s(ctx, %s); err != nil {\n\t\treturn fmt.Errorf(\"%s: %%w\", err)\n\t}\n", word(), word(), word(),
				word())
		case kindBase64:
			b.WriteString(random(r.Uint64(), 76, alphabet64) + "\n")
		}
	}
	return []byte(b.String()[:size])
}

func benchmarkScan(b *testing.B, kind string, o Options) {
	s, err := New(o)
	if err != nil {
		b.Fatal(err)
	}
	text := benchText(kind, benchSize)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		f := s.File("data/file.txt")
		for rest := text; len(rest) > 0; {
			n := min(32<<10, len(rest))
			_, _ = f.Write(rest[:n])
			rest = rest[n:]
		}
		f.Close()
	}
}

func BenchmarkScan(b *testing.B) {
	for _, kind := range kinds {
		b.Run(kind, func(b *testing.B) { benchmarkScan(b, kind, Options{}) })
		b.Run(kind+"/generic", func(b *testing.B) { benchmarkScan(b, kind, Options{Generic: true}) })
	}
}

func BenchmarkNew(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := New(Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
