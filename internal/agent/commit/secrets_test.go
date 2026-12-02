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

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/commitmsg"
	"github.com/mohanedmoh/treebind/internal/agent/gittest"
	"github.com/mohanedmoh/treebind/internal/agent/secretscan"
)

// The secrets are made when the tests run, from pieces, so that no file of the repository holds one.

const ruleGitHubPAT = "github-pat"

// fakeToken is a token of the form of a GitHub personal access token.
func fakeToken(seed uint64) string {
	const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	r := rand.New(rand.NewPCG(seed, seed+1))
	b := make([]byte, 36)
	for i := range b {
		b[i] = alnum[r.IntN(len(alnum))]
	}
	return "gh" + "p_" + string(b)
}

// scanning is the change of the options that scans for secrets, with the patterns of the files that are not scanned.
func scanning(t *testing.T, exclude ...string) func(*Options) {
	t.Helper()
	scanner, err := secretscan.New(secretscan.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return func(o *Options) { o.Secrets, o.SecretScanExclude = scanner, exclude }
}

// secretsAre says whether the files are left out for a GitHub token, and no other.
func secretsAre(secrets []Secret, files ...string) bool {
	return slices.EqualFunc(secrets, files, func(s Secret, file string) bool {
		return s.Path == file && slices.Equal(s.Rules, []string{ruleGitHubPAT})
	})
}

// message is the message of the commit at HEAD.
func (w *world) message() string {
	w.t.Helper()
	return strings.TrimSuffix(w.git("log", "-1", "--format=%B"), "\n")
}

func TestAFileWithANewSecretIsLeftOutAndTheRestIsCommitted(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	token := fakeToken(1)
	w.write(fileA, "a\ntoken: "+token+"\n")
	w.write(fileNew, "new\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 1 {
		t.Fatalf("the commit = %+v, want one of the file without a secret", got)
	}
	w.wantCommitted("A " + fileNew)
	if !secretsAre(got.Secrets, fileA) {
		t.Errorf("Secrets = %+v, want %s by %s", got.Secrets, fileA, ruleGitHubPAT)
	}
	want := "treebind: sync 1 file(s)\n\nTreebind-Left-Out: \"a.txt\" (secret: github-pat)"
	if message := w.message(); message != want {
		t.Errorf("the message is\n%s\nwant\n%s", message, want)
	}
	if len(w.staged()) != 0 {
		t.Errorf("%q is left staged", w.staged())
	}
	if content, err := os.ReadFile(w.path(fileA)); err != nil || !strings.Contains(string(content), token) {
		t.Errorf("the file that was left out is not as the application wrote it: %v", err)
	}
	if strings.Contains(w.git("log", "-p", "--all"), token) {
		t.Errorf("the token is in the history")
	}
}

func TestAFileWithANewSecretThatIsTheOnlyChangeMakesNoCommit(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	before := w.head()
	w.write(fileNew, fakeToken(2))

	got := w.commit()

	if got.Outcome != NothingToCommit || w.head() != before {
		t.Errorf("the commit = %+v and HEAD moved from %s to %s, want nothing committed", got, before, w.head())
	}
	if !secretsAre(got.Secrets, fileNew) {
		t.Errorf("Secrets = %+v", got.Secrets)
	}
}

// TestOnlyASecretThatTheCommittedVersionLacksCounts holds that a file whose committed version holds a secret keeps being
// committed while it holds no other.
func TestOnlyASecretThatTheCommittedVersionLacksCounts(t *testing.T) {
	old := fakeToken(3)
	w := newWorld(t, "", map[string]string{fileA: "token: " + old + "\n", fileB: "b\n"}, scanning(t))
	w.write(fileA, "first line\ntoken: "+old+"\nlast line\n")

	if got := w.commit(); got.Outcome != Committed || len(got.Secrets) != 0 {
		t.Fatalf("an edit beside a secret that was committed = %+v, want it committed", got)
	}
	w.wantCommitted("M " + fileA)

	w.write(fileA, "first line\ntoken: "+old+"\nanother: "+fakeToken(4)+"\n")
	if got := w.commit(); got.Outcome != NothingToCommit || len(got.Secrets) != 1 {
		t.Errorf("a second secret = %+v, want the file left out", got)
	}
}

func TestAFileLargerThanTheLimitIsCommittedWithoutAScanAndTheMessageSaysSo(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	w.committer.maxScanned = 1 << 10
	w.write(fileNew, strings.Repeat("x", 2<<10)+fakeToken(5)+"\n")
	w.write(fileB, "small\n")

	got := w.commit()

	if got.Outcome != Committed || got.Files != 2 || !slices.Equal(got.NotScanned, []string{fileNew}) || len(got.Secrets) != 0 {
		t.Fatalf("the commit = %+v, want both files, and the large one not scanned", got)
	}
	want := "treebind: sync 2 file(s)\n\nTreebind-Not-Scanned: \"new.txt\" (larger than 1 KiB)"
	if message := w.message(); message != want {
		t.Errorf("the message is\n%s\nwant\n%s", message, want)
	}
}

func TestTheFilesOfThePatternsOfTheSpecAreNotScanned(t *testing.T) {
	w := newWorld(t, "", base, scanning(t, "fixtures/**"))
	w.write("fixtures/token.txt", fakeToken(6))

	got := w.commit()

	if got.Outcome != Committed || len(got.Secrets) != 0 || len(got.NotScanned) != 0 {
		t.Errorf("the commit = %+v, want the file committed without a word", got)
	}
	if message := w.message(); message != strings.ReplaceAll(commitmsg.DefaultTemplate, "{{.Count}}", "1") {
		t.Errorf("the message is %q", message)
	}
}

func TestAPatternThatTheSpecCannotHaveIsRefusedByNew(t *testing.T) {
	w := newWorld(t, "", base)
	o := w.committer.o
	o.SecretScanExclude = []string{"/abs"}
	if _, err := New(o); err == nil {
		t.Errorf("New took the pattern /abs")
	}
}

func TestWithoutAScannerNothingIsScanned(t *testing.T) {
	w := newWorld(t, "", base)
	w.write(fileNew, fakeToken(7))

	if got := w.commit(); got.Outcome != Committed || len(got.Secrets)+len(got.NotScanned) != 0 {
		t.Errorf("the commit = %+v, want the file committed", got)
	}
}

func TestALinkToASecretIsLeftOut(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	if err := os.Symlink("../"+fakeToken(8), w.path("link")); err != nil {
		t.Fatal(err)
	}
	if got := w.commit(); got.Outcome != NothingToCommit || len(got.Secrets) != 1 || got.Secrets[0].Path != "link" {
		t.Errorf("the commit = %+v, want the link left out", got)
	}
}

// TestALinkToAFileOutsideTheClaimIsCommittedAsALinkAndItsTargetIsNotRead holds that a link that the application makes to a
// file that the sync container has and the application does not, such as a mounted key, puts the path in the repository and
// never the content: neither the commit nor the scan for secrets reads through a link.
func TestALinkToAFileOutsideTheClaimIsCommittedAsALinkAndItsTargetIsNotRead(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	token := fakeToken(10)
	outside := filepath.Join(gittest.TempDir(t), "token")
	if err := os.WriteFile(outside, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, w.path("key")); err != nil {
		t.Fatal(err)
	}

	got := w.commit()

	if got.Outcome != Committed || len(got.Secrets) != 0 {
		t.Fatalf("the commit = %+v, want the link committed", got)
	}
	w.wantCommitted("A key")
	if blob := w.git("cat-file", "-p", "HEAD:key"); blob != outside {
		t.Errorf("the blob of the link is %q, want the path it points to, %q", blob, outside)
	}
	if objects := w.git("cat-file", "--batch-all-objects", "--batch"); strings.Contains(objects, token) {
		t.Error("an object of the repository holds the content of the file that the link points to")
	}
}

// TestAFileWrittenAfterItWasScannedIsNotCommitted holds that what is committed is what was scanned: a file that an
// application writes between the scan and the staging is staged as it is then, and taken out again.
func TestAFileWrittenAfterItWasScannedIsNotCommitted(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	token := fakeToken(9)
	w.write(fileNew, "nothing yet\n")
	w.committer.beforeAdd = func() { w.write(fileNew, "now "+token+"\n") }

	got := w.commit()

	if !slices.Contains(got.Unsettled, fileNew) || got.Outcome == Committed && slices.Contains(w.committed(), "A "+fileNew) {
		t.Errorf("the commit = %+v, want the file to settle again", got)
	}
	if strings.Contains(w.git("log", "-p", "--all"), token) || len(w.staged()) != 0 {
		t.Errorf("the token is in the history or the index")
	}
}

// TestAFileLeftOutIsNotReadAgainWhileItIsAsItWas holds that a file that was left out is left out again without a read
// while the scans see it as they did, and is read again once it changes.
func TestAFileLeftOutIsNotReadAgainWhileItIsAsItWas(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	var read []string
	w.committer.scanned = func(p string) { read = append(read, p) }
	w.write(fileNew, fakeToken(10))

	for range 3 {
		if got := w.commit(); len(got.Secrets) != 1 {
			t.Fatalf("the commit = %+v, want the file left out", got)
		}
	}
	if !slices.Equal(read, []string{fileNew}) {
		t.Errorf("the file was scanned %d times, want once", len(read))
	}
	w.write(fileNew, "nothing\n")
	if got := w.commit(); got.Outcome != Committed || len(read) != 2 {
		t.Errorf("after the secret was taken out: %+v, %d scans, want it committed after a scan", got, len(read))
	}
}

func TestTheNamesInTheMessageAreThePathsOfTheSyncedDirectory(t *testing.T) {
	w := newWorld(t, "sub", base, scanning(t))
	w.write("dir/x\ny.txt", fakeToken(11))
	w.write(fileNew, "n\n")

	if got := w.commit(); got.Outcome != Committed {
		t.Fatalf("the commit = %+v", got)
	}
	want := "treebind: sync 1 file(s)\n\nTreebind-Left-Out: \"dir/x\\ny.txt\" (secret: github-pat)"
	if message := w.message(); message != want {
		t.Errorf("the message is\n%s\nwant\n%s", message, want)
	}
}

func TestAContextThatEndsStopsTheScan(t *testing.T) {
	w := newWorld(t, "", base, scanning(t))
	w.write(fileNew, strings.Repeat("y", 1<<20))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.committer.Commit(ctx, w.changes()); err == nil {
		t.Errorf("a commit with a context that ended worked")
	}
}

// TestAFileLeftOutIsScannedAgainOnceHEADMoves holds that what makes a secret new is the version at HEAD, which a pull
// can change without the file on the volume changing: a file that held a token that the repository now has is committed.
func TestAFileLeftOutIsScannedAgainOnceHEADMoves(t *testing.T) {
	token := fakeToken(20)
	w := newWorld(t, "", base, scanning(t))
	w.write(fileA, "extra line\ntoken: "+token+"\n")
	if got := w.commit(); got.Outcome != NothingToCommit || len(got.Secrets) != 1 {
		t.Fatalf("the commit = %+v, want the file left out", got)
	}

	// The branch gets a version of the file that has the token, as a pull would bring it: a commit that the file on the
	// volume, which is untouched, differs from.
	other := w.path("other.tmp")
	if err := os.WriteFile(other, []byte("token: "+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob := w.git("hash-object", "-w", other)
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	w.git("update-index", "--cacheinfo", "100644,"+blob+","+fileA)
	w.git("commit", "-q", "-m", "a version of the file that has the token")

	got := w.commit()
	if got.Outcome != Committed || len(got.Secrets) != 0 {
		t.Errorf("the commit after HEAD moved = %+v, want the file committed: the token is not new any more", got)
	}
}

func TestTheTimeOfAScanIsRoundedUp(t *testing.T) {
	for bytes, want := range map[int64]time.Duration{
		0: 0, 1: time.Second, slowestScan: time.Second, slowestScan + 1: 2 * time.Second, MaxScanned: 40 * time.Second,
	} {
		if got := scanTimeFor(bytes); got != want {
			t.Errorf("scanTimeFor(%d) = %s, want %s", bytes, got, want)
		}
	}
}
