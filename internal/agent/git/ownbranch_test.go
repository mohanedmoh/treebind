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

package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The one push that may replace a branch (docs/adr/0082): the branch that the Runner was given as its own, over the commit that
// the agent put there last.

const (
	ownBranch = "treebind/team/dashboards"
	ownRef    = headsPrefix + ownBranch
	mainRef   = headsPrefix + "main"
	// hexA and hexB are object names that are not any object.
	hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// ownRunner is a Runner on a Git that only writes what it was given to a file, with the branch as its own when there is one.
func ownRunner(t *testing.T, branch string) (runner *Runner, marker string) {
	t.Helper()
	root := tempDir(t)
	marker = filepath.Join(root, "ran")
	return fakeGit(t, root, `for a in "$@"; do echo "$a"; done > '`+marker+`'`, func(o *Options) { o.OwnBranch = branch }), marker
}

// givenToGit is what Git was started with after the word push.
func givenToGit(t *testing.T, marker string) []string {
	t.Helper()
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("Git did not run: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	for i, line := range lines {
		if line == cmdPush {
			return lines[i:]
		}
	}
	t.Fatalf("Git was not asked to push: %q", lines)
	return nil
}

func TestAPushThatReplacesIsRefusedByARunnerThatWasGivenNoBranch(t *testing.T) {
	runner, marker := ownRunner(t, "")

	_, err := runner.PushReplacing(context.Background(), 0, exampleURL, hexA, hexB)

	if !errors.Is(err, ErrNotAllowed) {
		t.Errorf("PushReplacing = %v, want ErrNotAllowed", err)
	}
	if exists(marker) {
		t.Error("Git was started for a push that replaces, on a Runner that has no branch of its own")
	}
}

func TestNewRefusesAnOwnBranchThatIsNotABranchName(t *testing.T) {
	for _, name := range []string{"-x", "+x", "/x", "a..b", "a b", "x.lock", "x/", "x.", "a:b", "a*", "@{x}", "a//b", "a~b", "a^b", "a?b", "a[b", "a\\b", "a\tb"} {
		root := tempDir(t)
		work := filepath.Join(root, "work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := New(Options{GitDir: filepath.Join(root, "gitdir"), WorkTree: work, OwnBranch: name}); err == nil {
			t.Errorf("New took the own branch %q", name)
		}
	}
	for _, name := range []string{"", "x", ownBranch, "release/1.0-rc1"} {
		root := tempDir(t)
		work := filepath.Join(root, "work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := New(Options{GitDir: filepath.Join(root, "gitdir"), WorkTree: work, OwnBranch: name}); err != nil {
			t.Errorf("New refused the own branch %q: %v", name, err)
		}
	}
}

func TestPushReplacingRefusesWhatIsNotAFullObjectName(t *testing.T) {
	runner, marker := ownRunner(t, ownBranch)
	bad := []string{"", "abc1234", hexA + "1", strings.ToUpper(hexA), "HEAD", mainRef[len(headsPrefix):], hexA + "^", hexA + "..", hexA[:39] + " ", "-" + hexA[1:]}
	for _, word := range bad {
		for _, args := range [][2]string{{word, hexB}, {hexA, word}} {
			if _, err := runner.PushReplacing(context.Background(), 0, exampleURL, args[0], args[1]); !errors.Is(err, ErrNotAllowed) {
				t.Errorf("PushReplacing(sent %q, expected %q) = %v, want ErrNotAllowed", args[0], args[1], err)
			}
		}
	}
	if exists(marker) {
		t.Error("Git was started for an object name that is not one")
	}
	// A name of 64 digits is the name of an object in a repository of SHA-256.
	if _, err := runner.PushReplacing(context.Background(), 0, exampleURL, strings.Repeat("a", 64), strings.Repeat("b", 64)); err != nil {
		t.Errorf("PushReplacing refused names of 64 digits: %v", err)
	}
}

func TestPushReplacingAsksGitForThatPushAndNothingElse(t *testing.T) {
	runner, marker := ownRunner(t, ownBranch)

	if _, err := runner.PushReplacing(context.Background(), 0, exampleURL, hexA, hexB); err != nil {
		t.Fatal(err)
	}

	want := []string{cmdPush, flagPorcelain, optNoVerify, optLease + "=" + ownRef + ":" + hexB, "--", exampleURL, hexA + ":" + ownRef}
	if got := givenToGit(t, marker); !equal(got, want) {
		t.Errorf("Git was given %q, want %q", got, want)
	}
}

func TestTheGenericRunnerStillRefusesALeaseOnARunnerWithAnOwnBranch(t *testing.T) {
	runner, marker := ownRunner(t, ownBranch)
	lease := optLease + "=" + ownRef + ":" + hexB

	for name, args := range map[string][]string{
		"the lease of the own branch": {cmdPush, flagPorcelain, lease, "--", exampleURL, hexA + ":" + ownRef},
		"a lease with no value":       {cmdPush, optLease, "--", exampleURL, hexA + ":" + ownRef},
		"a force":                     {cmdPush, "--force", "--", exampleURL, hexA + ":" + ownRef},
		"a plus in the refspec":       {cmdPush, flagPorcelain, "--", exampleURL, "+" + hexA + ":" + ownRef},
	} {
		if _, err := runner.Run(context.Background(), args...); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: Run = %v, want ErrNotAllowed", name, err)
		}
		if _, err := runner.RunTimeout(context.Background(), 0, args...); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: RunTimeout = %v, want ErrNotAllowed", name, err)
		}
	}
	if exists(marker) {
		t.Error("Git was started for a push that forces")
	}
}

func equal(a, b []string) bool {
	return len(a) == len(b) && strings.Join(a, "\x00") == strings.Join(b, "\x00")
}

func TestPushReplacingReplacesTheBranchOnlyWhereItIsAtTheExpectedCommit(t *testing.T) {
	r := newRepo(t, outsideWork)
	fake, _ := r.fakeSSH()
	url, remote := r.remote()
	runner := r.runner(func(o *Options) { o.SSH.Program = fake; o.OwnBranch = ownBranch })
	first := strings.TrimSpace(r.plain("rev-parse", "HEAD"))
	// The agent put its first commit on its own branch, and then wrote its commits again, as a resolution that follows the
	// repository does: the branch has to be replaced, which no fast-forward does.
	r.plain(cmdPush, "-q", remote, "HEAD:"+ownRef)
	r.write(fileA, "rewritten\n")
	r.plain(cmdAdd, fileA)
	r.plain(cmdCommit, "-q", "--amend", "-m", "rewritten")
	rewritten := strings.TrimSpace(r.plain("rev-parse", "HEAD"))
	at := func(ref string) string {
		out, err := exec.Command(r.git, "--git-dir", remote, "rev-parse", "--verify", "--quiet", ref).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	if at(ownRef) != first || at(mainRef) != first {
		t.Fatalf("the remote is not as the test needs it: %s at %q, main at %q", ownRef, at(ownRef), at(mainRef))
	}

	// Where the branch is not what the agent expects, nothing is written over.
	result, err := runner.PushReplacing(context.Background(), 0, url, rewritten, hexA)
	if err == nil {
		t.Errorf("a replace over a commit that the branch is not at worked: %s", result.Stdout)
	}
	if !strings.Contains(string(result.Stdout), "stale info") {
		t.Errorf("Git did not say that the lease was stale: %q (%v)", result.Stdout, err)
	}
	if at(ownRef) != first {
		t.Errorf("the branch moved to %s although the lease was stale", at(ownRef))
	}

	// Where it is, the branch is replaced, and the one that the agent follows is not touched.
	result, err = runner.PushReplacing(context.Background(), 0, url, rewritten, first)
	if err != nil {
		t.Fatalf("the replace over the right commit failed: %v\n%s", err, result.Stdout)
	}
	if at(ownRef) != rewritten {
		t.Errorf("%s is at %s, want %s", ownBranch, at(ownRef), rewritten)
	}
	if at(mainRef) != first {
		t.Errorf("main moved to %s", at(mainRef))
	}
}
