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

package push

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/subtree"
)

// The commits that a push would send are checked, one by one, against what the Treebind syncs, before anything is sent
// (docs/adr/0053). The commits below are made with plain Git, as anyone who could write the state directory while it was open
// to a group could make them (docs/adr/0045): the agent itself never commits such a path.

const (
	workflow  = ".github/workflows/x.yml"
	onPush    = "on: push\n"
	gitmodule = ".gitmodules"
)

// plant makes a commit of the file on the branch of the checkout with plain Git, as the commit step never would.
func (w *world) plant(name, content string) string {
	w.t.Helper()
	return w.commit(name, content)
}

// unplant makes a commit that removes the file.
func (w *world) unplant(name string) string {
	w.t.Helper()
	w.f.InCheckout(w.l, "rm", "-q", "--", name)
	w.f.InCheckout(w.l, "commit", "-q", "-m", "remove "+name)
	return w.head()
}

// refused checks that the push was refused with PushOutOfScope, that its message names the commit and the path, that nothing
// was sent and that the writer lock was checked once, before the check of what would be sent, and not again for a push.
func (w *world) refused(err error, commit string, says ...string) {
	w.t.Helper()
	before := w.remoteTip()
	failure := w.wantFailure(err, ReasonPushOutOfScope)
	for _, part := range append([]string{commit}, says...) {
		if !strings.Contains(failure.Message, part) {
			w.t.Errorf("message = %q, want %q in it", failure.Message, part)
		}
	}
	if w.remoteTip() != before {
		w.t.Error("the repository changed")
	}
	if n := w.fenced.Load(); n != 1 {
		w.t.Errorf("the writer lock was checked %d times, want once before the check: nothing is sent", n)
	}
}

func TestAPlantedCommitThatAddsAWorkflowIsNotPushed(t *testing.T) {
	w := newWorld(t, base)
	tip := w.remoteTip()
	planted := w.plant(workflow, onPush)
	w.commit(fileB, "mine\n")
	sessions := w.f.Sessions()

	_, err := w.push()

	w.refused(err, planted, workflow)
	if w.remoteTip() != tip {
		t.Fatal("the planted commit reached the repository")
	}
	if n := w.f.Sessions() - sessions; n != 0 {
		t.Errorf("the repository was asked %d times, want none: what the checkout knows already refuses the push", n)
	}
}

// A commit that adds a path and a later one that removes it leave no trace in the difference of the two ends, and the first is
// sent all the same.
func TestACommitThatAddsAForbiddenPathIsRefusedWhenALaterOneRemovesIt(t *testing.T) {
	w := newWorld(t, base)
	planted := w.plant(gitmodule, "[submodule \"x\"]\n\tpath = x\n\turl = https://example.com/x.git\n")
	w.unplant(gitmodule)
	w.commit(fileB, "mine\n")

	_, err := w.push()

	w.refused(err, planted, gitmodule)
}

// A commit that removes a path outside the scope changes the repository there as much as one that adds it.
func TestACommitThatDeletesAForbiddenPathIsRefused(t *testing.T) {
	w := newWorld(t, map[string]string{fileA: "a\n", workflow: onPush})
	planted := w.unplant(workflow)

	_, err := w.push()

	w.refused(err, planted, workflow)
}

func TestAPathThatSpecPathsExcludesIsRefused(t *testing.T) {
	filter, err := paths.NewFilter(nil, []string{"*.log"}, "", paths.Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, base, func(o *Options) { o.Filter = filter })
	planted := w.plant("debug.log", "x\n")

	_, err = w.push()

	w.refused(err, planted, "debug.log")
	if failure := w.wantFailure(err, ReasonPushOutOfScope); !strings.Contains(failure.Message, string(paths.Excluded)) {
		t.Errorf("message = %q, want the rule that leaves the path out", failure.Message)
	}
}

// The secret names of docs/adr/0022 hold with no filter given: the Pusher makes the filter of a Treebind with no patterns.
func TestADefaultExcludedFileIsRefused(t *testing.T) {
	w := newWorld(t, base)
	planted := w.plant("config/.env", "TOKEN=x\n")

	_, err := w.push()

	w.refused(err, planted, "config/.env")
}

// A gitlink is a submodule by another name, which the agent never stages.
func TestAPlantedGitlinkIsRefused(t *testing.T) {
	w := newWorld(t, base)
	tip := w.remoteTip()
	w.f.InCheckout(w.l, "update-index", "--add", "--cacheinfo", "160000,"+tip+",vendor/x")
	w.f.InCheckout(w.l, "commit", "-q", "-m", "a gitlink")
	planted := w.head()

	_, err := w.push()

	w.refused(err, planted, "vendor/x")
}

// A commit that takes a submodule out of the repository changes it as much as one that adds it.
func TestACommitThatRemovesAGitlinkIsRefused(t *testing.T) {
	w := newWorld(t, base)
	w.f.InCheckout(w.l, "update-index", "--add", "--cacheinfo", "160000,"+w.remoteTip()+",vendor/x")
	w.f.InCheckout(w.l, "commit", "-q", "-m", "a gitlink")
	w.f.InCheckout(w.l, "push", "-q", w.f.Bare, "HEAD:"+branchMain)
	w.f.InCheckout(w.l, "fetch", "-q", w.f.Bare, "+refs/heads/main:refs/remotes/origin/main")
	w.f.InCheckout(w.l, "update-index", "--force-remove", "vendor/x")
	w.f.InCheckout(w.l, "commit", "-q", "-m", "no gitlink")
	planted := w.head()

	_, err := w.push()

	w.refused(err, planted, "vendor/x")
}

// A merge whose tree has a path that neither parent has is checked against each of them.
func TestAMergeThatBringsAForbiddenPathIsRefused(t *testing.T) {
	t.Run("a commit of the merged side", func(t *testing.T) {
		w := newWorld(t, base)
		w.f.InCheckout(w.l, "checkout", "-q", "-b", "side")
		planted := w.plant(workflow, onPush)
		w.f.InCheckout(w.l, "checkout", "-q", branchMain)
		w.commit(fileB, "mine\n")
		w.f.InCheckout(w.l, "merge", "-q", "--no-ff", "-m", "merge", "side")

		_, err := w.push()

		w.refused(err, planted, workflow)
	})

	t.Run("the merge itself", func(t *testing.T) {
		w := newWorld(t, base)
		tip := w.remoteTip()
		mine := w.commit(fileB, "mine\n")
		blob := w.f.InCheckout(w.l, "rev-parse", tip+":"+fileA)
		w.f.InCheckout(w.l, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+workflow)
		tree := w.f.InCheckout(w.l, "write-tree")
		merge := w.f.InCheckout(w.l, "commit-tree", tree, "-p", mine, "-p", tip, "-m", "an evil merge")
		w.f.InCheckout(w.l, "update-ref", "refs/heads/"+branchMain, merge)

		_, err := w.push()

		w.refused(err, merge, workflow)
	})
}

// A merge that the conflict policy followLocal makes brings what the repository changed, outside the scope as well, and that is
// not a change of the merge: the repository has it already.
func TestAMergeOfTheRepositoryThatChangedAForbiddenPathIsPushed(t *testing.T) {
	w := newWorld(t, base)
	w.commit(fileB, "mine\n")
	upstream := w.f.Publish(branchMain, map[string]string{workflow: onPush, "README.md": upstreamChange})
	signed := w.f.GitOptions()
	signed.Identity = botAuthor
	puller, err := pull.New(pull.Options{Layout: w.l, URL: w.f.URL, Branch: branchMain, Git: signed, Policy: pull.FollowLocal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := puller.Pull(context.Background()); err != nil {
		t.Fatalf("the pull failed: %v", err)
	}
	if parents := strings.Fields(w.f.InCheckout(w.l, "rev-list", "--parents", "-n", "1", "HEAD")); len(parents) != 3 {
		t.Fatalf("HEAD has %d parents, want a merge of two", len(parents)-1)
	}

	got := w.mustPush()

	if got.Outcome != Pushed || w.remoteTip() != w.head() {
		t.Fatalf("result = %+v, the repository is at %s; want the merge pushed", got, w.remoteTip())
	}
	if !strings.Contains(w.f.Plain(w.f.Bare, "rev-list", "--parents", "-n", "1", "refs/heads/"+branchMain), upstream) {
		t.Error("the merge pushed is not one of the repository's tip")
	}
}

func TestALegitimatePushInTheScopeStillWorks(t *testing.T) {
	filter, err := paths.NewFilter([]string{"*.json"}, []string{"*.log"}, "", paths.Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, base, func(o *Options) { o.Filter = filter })
	w.commit(fileB, "mine\n")
	head := w.commit("dir/c.json", "c\n")
	sessions := w.f.Sessions()

	got := w.mustPush()

	if got.Outcome != Pushed || got.Commits != 2 || w.remoteTip() != head {
		t.Fatalf("result = %+v, want the two commits pushed", got)
	}
	if n := w.f.Sessions() - sessions; n != 2 {
		t.Errorf("the repository was reached %d times, want 2: where its branch is, and the push", n)
	}
}

// The tracking ref says where the checkout last saw the repository, and anyone who planted a commit could move it too, so that
// the commit looks as if the repository had it. What is checked is from where the repository says its branch is.
func TestTheGuardCannotBeSkippedByAStaleTrackingRef(t *testing.T) {
	t.Run("moved to the planted commit", func(t *testing.T) {
		w := newWorld(t, base)
		planted := w.plant(workflow, onPush)
		w.f.InCheckout(w.l, "update-ref", remotePrefix+branchMain, planted)
		w.commit(fileB, "mine\n")

		_, err := w.push()

		w.refused(err, planted, workflow)
	})

	t.Run("removed", func(t *testing.T) {
		w := newWorld(t, base)
		planted := w.plant(workflow, onPush)
		w.f.InCheckout(w.l, "update-ref", "-d", remotePrefix+branchMain)
		w.commit(fileB, "mine\n")

		_, err := w.push()

		w.refused(err, planted, workflow)
	})
}

// A tip of the repository that the checkout does not have cannot be the start of what is checked, and the push is not sent: it
// would not be a fast-forward either, and the next pull brings the tip.
func TestAnUnknownTipOfTheRepositoryFailsClosed(t *testing.T) {
	w := newWorld(t, base)
	w.commit(fileB, "mine\n")
	moved := w.f.Publish(branchMain, map[string]string{"elsewhere.json": upstreamChange})
	sessions := w.f.Sessions()

	_, err := w.push()

	failure := w.wantFailure(err, ReasonNonFastForward)
	if !strings.Contains(failure.Message, moved) {
		t.Errorf("message = %q, want the tip of the repository named", failure.Message)
	}
	if n := w.f.Sessions() - sessions; n != 1 {
		t.Errorf("the repository was reached %d times, want 1: where its branch is, and no push", n)
	}
	if w.remoteTip() != moved || w.fenced.Load() != 1 {
		t.Error("something was sent")
	}
}

// For a directory of the repository, what is sent is the commits of the repository that the commits of the checkout are made
// again as, on the last tip of the repository that the checkout knows, and that is what is checked: a commit of the repository
// planted under that tip, which changes a file outside the directory, is refused.
func TestAPlantedCommitOutsideTheDirectoryIsRefused(t *testing.T) {
	d := newDirectory(t, pull.FollowRemote)
	real := d.f.InCheckout(d.l, "rev-parse", subtree.RealRef(branchMain))
	tree := plantedTree(t, d, real, "grafana/alerts/planted", "x\n")
	planted := d.f.InCheckout(d.l, "commit-tree", tree, "-p", real, "-m", "planted")
	d.f.InCheckout(d.l, "update-ref", subtree.RealRef(branchMain), planted)
	d.commit(fileA, "changed\n")

	_, err := d.push()

	d.refused(err, planted, "grafana/alerts/planted")
	if strings.Contains(d.f.Plain(d.f.Bare, "rev-list", "--all"), planted) {
		t.Error("the planted commit reached the repository")
	}
}

// plantedTree is the tree of the commit with one more file, made in a scratch index so that the checkout's own is left alone.
func plantedTree(t *testing.T, d *directory, commit, name, content string) string {
	t.Helper()
	index := []string{"GIT_DIR=" + d.l.GitDir, "GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	run := func(args ...string) string {
		out, err := d.f.PlainErr(d.l.WorkTree, index, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	run("read-tree", commit)
	file := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	object := run("hash-object", "-w", "--no-filters", "--", file)
	run("update-index", "--add", "--cacheinfo", "100644,"+object+","+name)
	return run("write-tree")
}

// A commit of the agent's own in a directory of the repository is in the scope, though the commit of the repository that it is
// sent as has every other file of the repository.
func TestACommitOnTheDirectoryIsInTheScope(t *testing.T) {
	d := newDirectory(t, pull.FollowRemote)
	d.commit(fileA, "changed\n")

	if got, err := d.push(); err != nil || got.Outcome != Pushed {
		t.Fatalf("Push = %+v, %v; want Pushed", got, err)
	}
}

// A push of more commits than are listed at once is checked in full, a batch at a time, and is sent when all are in the scope:
// commits pile up while the host does not answer, and that is no reason to hold them for ever.
func TestAPushOfMoreCommitsThanABatchIsCheckedInFull(t *testing.T) {
	t.Run("all in the scope", func(t *testing.T) {
		w := newWorld(t, base)
		w.pusher.batch = 2
		for _, name := range []string{"1.json", "2.json", "3.json", "4.json", "5.json"} {
			w.commit(name, name)
		}

		if got := w.mustPush(); got.Outcome != Pushed || got.Commits != 5 || w.remoteTip() != w.head() {
			t.Fatalf("result = %+v, want the five commits pushed", got)
		}
	})

	t.Run("the oldest out of it", func(t *testing.T) {
		w := newWorld(t, base)
		w.pusher.batch = 2
		planted := w.plant(workflow, onPush)
		for _, name := range []string{"1.json", "2.json", "3.json", "4.json"} {
			w.commit(name, name)
		}

		_, err := w.push()

		w.refused(err, planted, workflow)
	})
}

// A push can change more paths than the agent holds of the output of a command, as the first one of a large directory that waited
// for its host does. It is checked as a whole all the same, and a path outside the scope is found wherever it is.
func TestAPushOfMorePathsThanTheOutputOfACommandHoldsIsCheckedInFull(t *testing.T) {
	const limit = 1000
	many := func(o *Options) { o.Git.MaxOutput = limit }
	commit := func(w *world, name string) string {
		w.t.Helper()
		for i := range 20 {
			gittest.Write(w.t, w.l, fmt.Sprintf("%s-%02d.json", name, i), name)
		}
		w.f.InCheckout(w.l, "add", "-A")
		w.f.InCheckout(w.l, "commit", "-q", "-m", "many files of "+name)
		if listed := w.f.InCheckout(w.l, "diff-tree", "-r", "--raw", "--no-abbrev", "HEAD~1", "HEAD"); len(listed) < 2*limit {
			w.t.Fatalf("the commit is listed in %d bytes, and the test needs more than the limit", len(listed))
		}
		return w.head()
	}

	t.Run("all in the scope", func(t *testing.T) {
		w := newWorld(t, base, many)
		commit(w, "a")
		commit(w, "b")

		if got := w.mustPush(); got.Outcome != Pushed || got.Commits != 2 || w.remoteTip() != w.head() {
			t.Fatalf("result = %+v, want the two commits pushed", got)
		}
	})

	t.Run("five out of it", func(t *testing.T) {
		w := newWorld(t, base, many)
		commit(w, "a")
		for i := range 5 {
			gittest.Write(t, w.l, fmt.Sprintf("k%d/.env", i), "not to be sent\n")
		}
		planted := commit(w, "z")

		_, err := w.push()

		w.refused(err, planted, "k0/.env", "k1/.env", "k2/.env", "and 2 more")
	})
}

// The commands of docs/recovering-from-a-conflict-or-a-rejected-push.md for a push that the agent refused, run as they are
// written: the tracking ref is the repository's tip, the commits come off the branch, and the files of the scope that they had
// are committed again and pushed, without the one outside it.
func TestTheCommandsForAPushOutOfTheScopeTakeThePlantedCommitOff(t *testing.T) {
	w := newWorldIn(t, subDir, base)
	before := w.tracking()
	w.plant(workflow, onPush)
	w.commit(fileB, "mine\n")
	_, err := w.push()
	_ = w.wantFailure(err, ReasonPushOutOfScope)

	if shown := strings.TrimSpace(w.runPage("check-the-tracking-ref", nil)); shown != before || w.remoteTip() != before {
		t.Fatalf("the block printed %q, want the tip of the repository %s", shown, before)
	}
	w.runPage("drop-the-commits-that-wait", []string{"date"})
	if w.head() != before {
		t.Fatalf("HEAD = %s, want %s", w.head(), before)
	}
	// What the scan would commit again: the file of the scope, and not the one outside it.
	w.commitPaths("local "+fileB, fileB)

	if got := w.mustPush(); got.Outcome != Pushed {
		t.Fatalf("result = %+v, want Pushed", got)
	}
	if names := w.f.Plain(w.f.Bare, "ls-tree", "-r", "--name-only", "refs/heads/"+branchMain); strings.Contains(names, workflow) {
		t.Errorf("the repository has %q, want no workflow", names)
	}
}

// Output that is not of the shape of diff-tree is an error, which shows what it got once quoted.
func TestOutputThatIsNotAChangeIsAnError(t *testing.T) {
	for _, header := range []string{"not a change", ":100644 100644 a b", "::100644 100644 a b M"} {
		if _, _, err := columnsOf(header); err == nil || err.Error() != "diff-tree wrote "+strconv.Quote(header)+" where a change was expected" {
			t.Errorf("error = %v, want the output quoted once", err)
		}
	}
	// A list that is no list of changes, of the two files of a commit.
	w := newWorld(t, base)
	gittest.Write(t, w.l, "one.json", "1\n")
	w.commit("two.json", "2\n")
	err := w.pusher.checkDiff(context.Background(), "the commit", "diff-tree", "-r", "-z", "--name-only", "HEAD~1", "HEAD")
	if err == nil || !strings.Contains(err.Error(), "nothing was pushed, because what the commit changes cannot be listed") {
		t.Errorf("error = %v, want the push refused: nobody knows what it would send", err)
	}
}
