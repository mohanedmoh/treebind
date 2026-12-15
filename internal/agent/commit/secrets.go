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

package commit

// The scan for secrets (docs/adr/0055). The commit step is the one place where content of the volume enters a commit: a
// resolution builds its commits from commits, and the push sends commits. So the content of a file is scanned as it is read
// for the name of its blob, in the same pass, and what is staged is held against that name (docs/adr/0052): what is
// committed is what was scanned. A file with a finding that its committed version does not have is left out, and the rest
// is committed. The scan of a file is given its own time beside the reading, which the watch of the agent is promised.

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/commitmsg"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
	"github.com/mohanedmoh/treebind/internal/agent/secretscan"
)

const (
	// MaxScanned is the largest file that is scanned for secrets. A larger one is committed without a scan, and the message
	// of the commit says so.
	MaxScanned = 10 << 20

	// slowestScan is the bytes a second at which content is reckoned to be scanned at the least, for the time that the scan of
	// a file is given beside its reading. The default rules scan 6 to 30 MB a second on one core of the machine that they were
	// measured on (BenchmarkScan of package secretscan); this leaves room for a node many times slower: 40 seconds more for a
	// file of MaxScanned.
	slowestScan = 256 << 10
)

// leftSecret is a file that a commit left out for a secret: what the scan saw of it, and the rules that found it.
type leftSecret struct {
	seen  scan.Seen
	rules []string
}

// scanTimeFor is the time that the scan of a file of the size is given beside its reading, rounded up to whole seconds.
func scanTimeFor(bytes int64) time.Duration {
	return time.Duration((bytes+slowestScan-1)/slowestScan) * time.Second
}

// scanOf is the scan of the content of a change, or nil when it is not scanned: there is no scanner, it holds no content,
// or a pattern of the spec takes it. tooLarge says that it is not scanned because it is larger than the limit.
func (c *Committer) scanOf(change scan.Change) (scanning *secretscan.File, tooLarge bool) {
	if c.o.Secrets == nil || !holdsContent(change.Seen) ||
		slices.ContainsFunc(c.notScanned, func(p *paths.Pattern) bool { return p.Match(change.Path) }) {
		return nil, false
	}
	if change.Seen.Size > c.maxScanned {
		return nil, true
	}
	if c.scanned != nil {
		c.scanned(change.Path)
	}
	return c.o.Secrets.File(change.Path), false
}

// fresh is what of the findings in a file the version of the file that HEAD has does not have. It is all of them when
// there is no such version, it is not a file, it is larger than the limit, or it cannot be read: a finding that cannot be
// told to be old counts.
func (c *Committer) fresh(ctx context.Context, p string, found secretscan.Findings) secretscan.Findings {
	if found.Empty() {
		return found
	}
	// A mode, a type, an id and a size, a tab, the path and a NUL.
	out, err := c.git.Run(ctx, "ls-tree", "-z", "-l", "HEAD", "--", literal+p)
	if err != nil {
		return found
	}
	meta, _, ok := strings.Cut(strings.TrimSuffix(string(out.Stdout), "\x00"), "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 4 || fields[1] != "blob" {
		return found
	}
	size, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || size > c.maxScanned {
		return found
	}
	old := c.o.Secrets.File(p)
	if err := c.git.Stream(ctx, c.timeFor(size)+scanTimeFor(size), old, "cat-file", "blob", fields[2]); err != nil {
		return found
	}
	return found.NotIn(old.Close())
}

// notes are the lines of the message of a commit for the files that were left out for a secret or for their size and those
// of the commit that were not scanned.
func (c *Committer) notes(secrets []Secret, large []LargeFile, notScanned []string) []commitmsg.FileNote {
	notes := make([]commitmsg.FileNote, 0, len(secrets)+len(large)+len(notScanned))
	for _, s := range secrets {
		notes = append(notes, commitmsg.FileNote{Key: commitmsg.TrailerLeftOut, Path: s.Path, Why: "secret: " + strings.Join(s.Rules, ", ")})
	}
	for _, f := range large {
		notes = append(notes, commitmsg.FileNote{Key: commitmsg.TrailerLeftOut, Path: f.Path, Why: "larger than " + SizeText(c.o.MaxFileBytes)})
	}
	for _, p := range notScanned {
		notes = append(notes, commitmsg.FileNote{Key: commitmsg.TrailerNotScanned, Path: p, Why: "larger than " + SizeText(c.maxScanned)})
	}
	return notes
}

// SizeText is a size in the largest of MiB, KiB or bytes that it is a whole number of.
func SizeText(n int64) string {
	switch {
	case n > 0 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n > 0 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
