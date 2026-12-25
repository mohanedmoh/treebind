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

package pull

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/pushed"
)

// A Treebind with a pull request pushes to a branch of its own, and a person merges it into the followed branch. What the merge
// brings back is the agent's own work, and is no change of the repository that could win over what the application did since
// (docs/adr/0107).

const (
	ownBranch = "treebind/apps/grafana"
	ownRef    = remotePrefix + ownBranch

	asMerge  = "a merge commit"
	asSquash = "a squash merge"
	asRebase = "a rebase merge"

	newer     = "newer\n"
	asItWas   = "as it was\n"
	ofAnother = "of another person\n"

	addedJSON = "added.json"
	againJSON = "again.json"
	backJSON  = "back.json"
	dirJSON   = "dir.json"
	modeJSON  = "mode.json"
	movesJSON = "moves.json"
	otherJSON = "other.json"
)

// proposing is the option of a Treebind that sends its commits to a branch of its own.
func proposing(o *Options) { o.OwnBranch = ownBranch }

// propose does what the push step does for such a Treebind: it keeps which commit it pushes and which one the own branch is at, puts the
// commits of the checkout on the branch, and moves the tracking ref to them.
func (w *world) propose(t *testing.T) {
	t.Helper()
	w.proposeUnanswered(t)
	w.f.InCheckout(w.l, "update-ref", ownRef, "HEAD")
}

// proposeUnanswered is a push that the repository took, and whose answer the agent never got.
func (w *world) proposeUnanswered(t *testing.T) {
	t.Helper()
	before, _ := w.f.PlainErr(w.f.Bare, nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+ownBranch)
	if err := pushed.Write(w.l.StateDir, ownBranch, pushed.Commits{Last: w.head(), Before: strings.TrimSpace(before)}); err != nil {
		t.Fatal(err)
	}
	w.f.InCheckout(w.l, "push", "-q", "--force", w.f.Bare, "HEAD:refs/heads/"+ownBranch)
}

// merge is a person who merges the pull request in one of the ways that a Git host has. A conflict takes the side of the pull
// request. It returns the new tip of the followed branch.
func (w *world) merge(t *testing.T, how string) string {
	t.Helper()
	clone := gittest.TempDir(t)
	w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
	switch own := "origin/" + ownBranch; how {
	case asMerge:
		w.f.Plain(clone, "merge", "-q", "--no-ff", "-X", "theirs", "-m", "merge", own)
	case asSquash:
		w.f.Plain(clone, "merge", "-q", "--squash", "-X", "theirs", own)
		w.f.Plain(clone, "commit", "-q", "-m", "squash")
	case asRebase:
		// A host makes the commits anew also where they are on the tip already.
		w.f.Plain(clone, "checkout", "-q", "-b", "pr", own)
		if out, err := w.f.PlainErr(clone, []string{"GIT_COMMITTER_NAME=Host"}, "rebase", "-q", "--no-ff", "-X", "theirs", "origin/main"); err != nil {
			t.Fatal(err, out)
		}
		w.f.Plain(clone, "push", "-q", "origin", "pr:main")
		return w.followed(t)
	default:
		t.Fatalf("no such way to merge: %s", how)
	}
	w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")
	return w.followed(t)
}

// followed is the commit that the followed branch is at in the repository, on which what is published next stands.
func (w *world) followed(t *testing.T) string {
	t.Helper()
	w.f.Follow(branchMain)
	return strings.TrimSpace(w.f.Plain(w.f.Bare, "rev-parse", "refs/heads/"+branchMain))
}

func TestWhatTheApplicationDidSinceThePushWinsOverTheMergeOfItsOwnPullRequest(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		for _, how := range []string{asMerge, asSquash, asRebase} {
			// The followed branch can move while the pull request is open. A pull then brings that, and writes the commits of the checkout
			// anew with followRemote, before the branch of the pull request is pushed again.
			for _, moved := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, the branch moved before: %t", policy, how, moved), func(t *testing.T) {
					w := newWorldOf(t, subPath, map[string]string{fileA: contentA, fileB: contentB, fileC: contentC, backJSON: asItWas,
						"gone.json": "to be removed\n", againJSON: asItWas, modeJSON: contentA}, resolving(policy), proposing)
					w.local(t, map[string]string{fileA: mine, fileB: mine, backJSON: mine, addedJSON: mine, movesJSON: mine,
						modeJSON: mine, dirJSON: mine, "stays.json": mine}, "gone.json", againJSON)
					w.propose(t)
					if moved {
						w.f.Publish(branchMain, map[string]string{otherJSON: ofAnother})
						if got, err := w.pull(t); err != nil || got.Outcome != Resolved {
							t.Fatalf("the pull of what another person did: %+v, %v", got, err)
						}
					}
					if err := os.Chmod(filepath.Join(w.l.WorkTree, modeJSON), 0o755); err != nil {
						t.Fatal(err)
					}
					w.local(t, map[string]string{fileA: newer, backJSON: asItWas, "moved.json": mine, againJSON: asItWas,
						"dir.json/inside": newer, modeJSON: mine, "new.json": newer}, fileB, addedJSON, movesJSON, dirJSON)
					w.merge(t, how)
					tip := w.f.Publish(branchMain, map[string]string{"after.json": ofAnother})

					got, err := w.pull(t)

					if err != nil || got.Outcome != Resolved || got.Resolution == nil {
						t.Fatalf("result = %+v, %v, want the two sides brought together", got, err)
					}
					if got.Resolution.Conflicted() {
						t.Errorf("resolution = %+v, want no conflict: only the application changed these files", *got.Resolution)
					}
					want := map[string]string{fileA: newer, fileB: "", fileC: contentC, backJSON: asItWas, "gone.json": "",
						againJSON: asItWas, addedJSON: "", movesJSON: "", "moved.json": mine, "dir.json/inside": newer,
						"stays.json": mine, modeJSON: mine, "new.json": newer, "after.json": ofAnother}
					if moved {
						want[otherJSON] = ofAnother
					}
					wantFiles(t, w, want)
					if mode := w.modeIn(t, "HEAD", modeJSON); mode != modeExec {
						t.Errorf("mode.json has the mode %s, want %s", mode, modeExec)
					}
					if dirty := w.dirty(t); dirty != "" {
						t.Errorf("the checkout has changes after the pull: %s", dirty)
					}
					if err := w.check("merge-base", "--is-ancestor", tip, "HEAD"); err != nil {
						t.Errorf("the merge is not under the checkout: %v", err)
					}
					w.wantLocalRefs(t)
				})
			}
		}
	}
}

func TestAMergedPullRequestWithNothingNewerOnTheVolumeMovesTheCheckoutToTheMergeWithNoCommit(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine, addedJSON: mine}, fileB)
			w.propose(t)
			tip := w.merge(t, asSquash)

			got, err := w.pull(t)

			if err != nil || got.Resolution == nil || got.Resolution.Conflicted() || got.Resolution.Commit != "" || got.Resolution.Carried != 0 {
				t.Fatalf("result = %+v, %v, want the two sides brought together with no commit", got, err)
			}
			if w.head() != tip {
				t.Errorf("HEAD = %s, want the merge %s", w.head(), tip)
			}
			wantFiles(t, w, map[string]string{fileA: mine, addedJSON: mine, fileB: ""})
		})
	}
}

// The commit of a resolution and the log say how many files were kept. Those that the checkout has as the merge has them were not.
func TestOnlyTheFilesThatAreNewerThanThePushAreCountedAsKeptAfterAMergedPullRequest(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: mine, addedJSON: mine}, fileB)
	w.propose(t)
	w.local(t, map[string]string{fileA: newer})
	w.merge(t, asSquash)

	got, err := w.pull(t)

	if err != nil || got.Resolution == nil || got.Resolution.Carried != 1 || got.Resolution.Conflicted() {
		t.Fatalf("result = %+v, %v, want one file kept, which is %s", got, err, fileA)
	}
	wantFiles(t, w, map[string]string{fileA: newer, addedJSON: mine, fileB: ""})
}

// The agent looks at the followed branch before it pushes. A person who merges after that look merges what the branch was at before the
// push, and the checkout has a newer commit for the last one that it pushed.
func TestWhatTheApplicationDidWinsOverAMergeThatCrossedAPush(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		for _, how := range []string{asMerge, asSquash, asRebase} {
			for _, moved := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, the branch moved before: %t", policy, how, moved), func(t *testing.T) {
					w := newWorld(t, subPath, resolving(policy), proposing)
					w.local(t, map[string]string{fileA: mine, addedJSON: mine, fileC: mine})
					w.propose(t)
					if moved {
						w.f.Publish(branchMain, map[string]string{otherJSON: ofAnother})
						if got, err := w.pull(t); err != nil || got.Outcome != Resolved {
							t.Fatalf("the pull of what another person did: %+v, %v", got, err)
						}
					}
					w.local(t, map[string]string{fileA: newer}, addedJSON)
					w.merge(t, how)
					w.propose(t)
					w.local(t, map[string]string{fileB: newer})

					got, err := w.pull(t)

					if err != nil || got.Resolution == nil || got.Resolution.Conflicted() {
						t.Fatalf("result = %+v, %v, want the two sides brought together with no conflict", got, err)
					}
					wantFiles(t, w, map[string]string{fileA: newer, addedJSON: "", fileB: newer, fileC: mine})
				})
			}
		}
	}
}

// The person who merges can change the file too, and then it is a change of the repository, of which the policy decides.
func TestAPersonsOwnChangeOfAFileOfThePullRequestIsAConflictWithTheNewerOne(t *testing.T) {
	for policy, want := range map[Policy]string{FollowRemote: aChanged, FollowLocal: newer} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine})
			w.propose(t)
			w.local(t, map[string]string{fileA: newer})
			w.merge(t, asSquash)
			w.f.Publish(branchMain, map[string]string{fileA: aChanged})

			got, err := w.pull(t)

			if err != nil || got.Resolution == nil || got.Resolution.Overridden != 1 {
				t.Fatalf("result = %+v, %v, want one file overridden", got, err)
			}
			wantFiles(t, w, map[string]string{fileA: want})
		})
	}
}

// What is on the volume came from the repository there, and the application did nothing since: the version that the person took when
// they merged is the newer one.
func TestTheVersionOfThePullRequestThatAPersonChoseOverTheRepositorysIsTaken(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: mine})
	w.propose(t)
	w.f.Publish(branchMain, map[string]string{fileA: aChanged})
	if got, err := w.pull(t); err != nil || got.Resolution == nil || got.Resolution.Overridden != 1 {
		t.Fatalf("result = %+v, %v, want the version of the repository taken", got, err)
	}
	w.local(t, map[string]string{fileC: newer})
	w.merge(t, asMerge)

	got, err := w.pull(t)

	if err != nil || got.Resolution == nil || got.Resolution.Conflicted() {
		t.Fatalf("result = %+v, %v, want the two sides brought together with no conflict", got, err)
	}
	wantFiles(t, w, map[string]string{fileA: mine, fileC: newer})
}

func TestAPersonWhoTakesBackAMergedPullRequestIsFollowed(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine, addedJSON: mine})
			w.propose(t)
			w.merge(t, asSquash)
			if got, err := w.pull(t); err != nil || got.Resolution == nil {
				t.Fatalf("result = %+v, %v, want the merge pulled", got, err)
			}
			w.local(t, map[string]string{fileC: newer})
			w.f.Publish(branchMain, map[string]string{fileA: contentA, addedJSON: ""})

			got, err := w.pull(t)

			if err != nil || got.Resolution == nil || got.Resolution.Conflicted() {
				t.Fatalf("result = %+v, %v, want the two sides brought together with no conflict", got, err)
			}
			wantFiles(t, w, map[string]string{fileA: contentA, addedJSON: "", fileC: newer})
		})
	}
}

// Every other divergence is resolved as it is without a pull request.
func TestTheOwnBranchChangesNothingForAChangeThatIsNotItsOwn(t *testing.T) {
	conflict := func(t *testing.T, w *world) {
		t.Helper()
		got, err := w.pull(t)
		if err != nil || got.Resolution == nil || got.Resolution.Overridden != 1 {
			t.Fatalf("result = %+v, %v, want one file overridden", got, err)
		}
		wantFiles(t, w, map[string]string{fileA: mine})
	}
	t.Run("without the setting", func(t *testing.T) {
		w := newWorld(t, subPath, resolving(FollowRemote))
		w.local(t, map[string]string{fileA: mine})
		w.propose(t)
		w.local(t, map[string]string{fileA: newer})
		w.merge(t, asSquash)
		w.propose(t)
		conflict(t, w)
	})
	t.Run("before the first push", func(t *testing.T) {
		w := newWorld(t, subPath, resolving(FollowRemote), proposing)
		w.local(t, map[string]string{fileA: newer})
		w.f.Publish(branchMain, map[string]string{fileA: mine})
		conflict(t, w)
	})
	t.Run("with a repository that shares no commit", func(t *testing.T) {
		w := newWorld(t, subPath, resolving(FollowRemote), proposing)
		w.local(t, map[string]string{fileB: mine})
		w.propose(t)
		w.replaceBranch(t)
		got, err := w.pull(t)
		if err != nil || got.Resolution == nil || got.Resolution.Overridden != 1 {
			t.Fatalf("result = %+v, %v, want a.json overridden", got, err)
		}
		wantFiles(t, w, map[string]string{fileA: aChanged, fileB: mine, fileC: contentC})

		// The next two sides share a commit again, which what was pushed before does not stand on.
		w.f.Follow(branchMain)
		w.local(t, map[string]string{fileA: newer})
		w.f.Publish(branchMain, map[string]string{fileA: mine})
		conflict(t, w)
	})
}

// must is a pull that has to work.
func (w *world) must(t *testing.T) Result {
	t.Helper()
	got, err := w.pull(t)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// eachWay runs the test with both policies and each way to merge.
func eachWay(t *testing.T, test func(t *testing.T, policy Policy, how string)) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		for _, how := range []string{asMerge, asSquash, asRebase} {
			t.Run(string(policy)+", "+how, func(t *testing.T) { test(t, policy, how) })
		}
	}
}

// The followed branch moved right after the application had taken its change back, so the checkout is at the tip with no commit of its
// own, and nothing was pushed that says so. The pull request is still open.
func TestWhatTheApplicationTookBackStaysSoWhenTheCheckoutHasNoCommitAtTheMerge(t *testing.T) {
	eachWay(t, func(t *testing.T, policy Policy, how string) {
		w := newWorld(t, subPath, resolving(policy), proposing)
		w.local(t, map[string]string{fileA: mine, addedJSON: mine})
		w.propose(t)
		// The person and the application come to the same files, so there is nothing to commit with either policy.
		w.local(t, map[string]string{fileA: contentA, fileB: newer}, addedJSON)
		at := w.f.Publish(branchMain, map[string]string{fileB: newer})
		if got := w.must(t); got.Resolution == nil || w.head() != at {
			t.Fatalf("result = %+v at %s, want the checkout at the tip %s with no commit of its own", got, w.head(), at)
		}
		w.merge(t, how)
		tip := w.f.Publish(branchMain, map[string]string{otherJSON: ofAnother})
		gittest.Write(t, w.l, otherJSON, "not committed yet\n")
		_, err := w.pull(t)
		if refused := errorOf(t, err, ReasonBlocked); refused.Conflict || strings.Contains(refused.Message, "conflict") {
			t.Errorf("the update is refused for an edit with %+v, want it said to be no conflict", refused)
		}
		drop(t, w.l, otherJSON)

		got := w.must(t)

		if got.Resolution == nil || got.Resolution.Conflicted() || got.Resolution.LocalCommits != 0 || got.Resolution.Local != "" {
			t.Fatalf("result = %+v, want the two sides brought together with no conflict and nothing to keep of the checkout", got)
		}
		if kept := w.f.InCheckout(w.l, "rev-parse", got.Recovery); kept != at {
			t.Errorf("the recovery ref %q is at %s, want the commit that the checkout was at, %s, as after every update", got.Recovery, kept, at)
		}
		wantFiles(t, w, map[string]string{fileA: contentA, fileB: newer, addedJSON: ""})
		if parents := w.f.InCheckout(w.l, "log", "-1", "--format=%P"); strings.TrimSpace(parents) != tip {
			t.Errorf("the commit is on %q, want it on the tip %s", parents, tip)
		}
		if message := w.f.InCheckout(w.l, "log", "-1", "--format=%B"); !strings.Contains(message, "to the branch "+ownBranch) {
			t.Errorf("the message does not say what was merged: %s", message)
		}
		if dirty := w.dirty(t); dirty != "" {
			t.Errorf("the checkout has changes after the pull: %s", dirty)
		}
		if got := w.must(t); got.Outcome != Ahead {
			t.Errorf("the next pull: %+v, want nothing to do", got)
		}
	})
}

// A merged change that a person took back and then made again is theirs, however the checkout stands to the branch then.
func TestAPersonWhoTakesBackTheirRevertOfAPullRequestIsFollowed(t *testing.T) {
	eachWay(t, func(t *testing.T, policy Policy, how string) {
		for _, sent := range []bool{false, true} {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine, addedJSON: mine})
			w.propose(t)
			w.merge(t, how)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: contentA, addedJSON: ""})
			w.must(t)
			wantFiles(t, w, map[string]string{fileA: contentA, addedJSON: ""})
			w.local(t, map[string]string{fileC: newer})
			if sent {
				w.propose(t)
			}
			w.f.Publish(branchMain, map[string]string{fileA: mine, addedJSON: mine})

			if got := w.must(t); got.Resolution == nil || got.Resolution.Conflicted() {
				t.Errorf("pushed: %t: result = %+v, want the two sides brought together with no conflict", sent, got)
			}
			wantFiles(t, w, map[string]string{fileA: mine, addedJSON: mine, fileC: newer})
		}
	})
}

// What the branch was at before the last push counts for a merge that crossed the push, and not for what a person does later.
func TestAValueThatTheApplicationHadBeforeItsLastPushCanBeSetByAPerson(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine})
			w.propose(t)
			w.local(t, map[string]string{fileA: contentA, fileC: newer})
			w.propose(t)
			if got := w.must(t); got.Outcome != Ahead {
				t.Fatalf("result = %+v, want nothing new in the repository", got)
			}
			w.f.Publish(branchMain, map[string]string{fileA: mine})

			w.must(t)

			wantFiles(t, w, map[string]string{fileA: mine, fileC: newer})
		})
	}
}

// The answer to a push can be lost, and then the branch is at the commit that was sent, or still at the one before it.
func TestWhatTheApplicationDidWinsOverAMergeOfAPushWhoseAnswerWasLost(t *testing.T) {
	for _, arrived := range []bool{true, false} {
		t.Run(fmt.Sprintf("it arrived: %t", arrived), func(t *testing.T) {
			eachWay(t, func(t *testing.T, policy Policy, how string) {
				w := newWorld(t, subPath, resolving(policy), proposing)
				w.local(t, map[string]string{fileA: "the first version\n", addedJSON: mine})
				w.propose(t)
				first := strings.TrimSpace(w.f.Plain(w.f.Bare, "rev-parse", "refs/heads/"+ownBranch))
				w.local(t, map[string]string{fileA: mine, backJSON: mine})
				w.proposeUnanswered(t)
				if !arrived {
					w.f.Plain(w.f.Bare, "update-ref", "refs/heads/"+ownBranch, first)
				}
				// Pulls that find nothing do not tell which of the two it is.
				w.must(t)
				w.must(t)
				w.local(t, map[string]string{fileA: newer}, addedJSON)
				w.merge(t, how)

				if got := w.must(t); got.Resolution == nil || got.Resolution.Conflicted() {
					t.Fatalf("result = %+v, want the two sides brought together with no conflict", got)
				}
				wantFiles(t, w, map[string]string{fileA: newer, addedJSON: "", backJSON: mine})
			})
		})
	}
}

// Two pull requests are merged one right after the other, while the application goes on and the agent pushes. The followed branch goes
// from one version of the application to its next one then, and the pushed commit was begun before both.
func TestWhatTheApplicationDidWinsOverASecondMergeRightAfterTheFirst(t *testing.T) {
	for _, now := range []struct {
		name   string
		first  []string // the versions in the first pull request
		pushed bool
	}{
		{"before the agent pushed again", []string{"1\n"}, false},
		{"across the next push", []string{"1\n"}, true},
		{"across the next push, with several versions in the first", []string{"0\n", "1\n"}, true},
	} {
		t.Run(now.name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, policy Policy, how string) {
				w := newWorld(t, subPath, resolving(policy), proposing)
				for _, version := range now.first {
					w.local(t, map[string]string{fileA: version})
				}
				w.propose(t)
				w.local(t, map[string]string{fileA: "2\n"})
				w.merge(t, how)
				w.propose(t)
				w.local(t, map[string]string{fileB: newer})
				w.must(t)
				w.merge(t, how)
				if now.pushed {
					w.local(t, map[string]string{fileA: "3\n"})
					w.propose(t)
				}
				w.local(t, map[string]string{fileA: "4\n"})

				got := w.must(t)

				if got.Resolution != nil && got.Resolution.Conflicted() {
					t.Errorf("result = %+v, want no conflict", got)
				}
				wantFiles(t, w, map[string]string{fileA: "4\n", fileB: newer})
			})
		})
	}
}

// A person who changed the file between the two merges has touched it, and the second merge is their choice.
func TestAPersonsChangeBetweenTwoMergesIsAConflictWithTheNewerOne(t *testing.T) {
	for _, how := range []string{asSquash, asRebase} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), proposing)
			w.local(t, map[string]string{fileA: "1\n"})
			w.propose(t)
			w.local(t, map[string]string{fileA: "2\n"})
			w.merge(t, how)
			w.propose(t)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: ofAnother})
			w.must(t)
			w.merge(t, how)
			w.local(t, map[string]string{fileA: "4\n"})

			if got := w.must(t); got.Resolution == nil || got.Resolution.Overridden != 1 {
				t.Errorf("result = %+v, want one file overridden", got)
			}
			wantFiles(t, w, map[string]string{fileA: "2\n"})
		})
	}
}

// A rebase merge brings every version of the application, and a person who takes back the last one leaves the one before. It is the
// person who makes the last one again.
func TestAPersonWhoTakesBackOnlyTheLastCommitOfAPullRequestIsFollowed(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: "1\n"})
			w.local(t, map[string]string{fileA: "2\n"})
			w.propose(t)
			w.merge(t, asRebase)
			for _, content := range []string{"1\n", "2\n"} {
				w.must(t)
				w.f.Publish(branchMain, map[string]string{fileA: content})
				w.must(t)
				wantFiles(t, w, map[string]string{fileA: content})
			}
		})
	}
}

// The versions come back in another order than the application made them, so a person set them.
func TestAPersonWhoTakesBackAVersionAndMergesALaterOneIsFollowed(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: "1\n"})
	w.local(t, map[string]string{fileA: "2\n"})
	w.propose(t)
	w.merge(t, asRebase)
	w.local(t, map[string]string{fileA: "3\n"})
	w.propose(t)
	w.must(t)
	w.f.Publish(branchMain, map[string]string{fileA: "1\n"})
	w.must(t)
	wantFiles(t, w, map[string]string{fileA: "1\n"})
	w.merge(t, asSquash)

	w.must(t)

	wantFiles(t, w, map[string]string{fileA: "3\n"})
}

// What was pushed last has the file as the followed branch had it, and only an older commit of the agent changed it.
func TestAPersonWhoMakesAnOldChangeOfTheAgentAndTakesItBackIsFollowed(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: mine})
			w.propose(t)
			w.local(t, map[string]string{fileC: newer})
			w.merge(t, asSquash)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: contentA})
			w.must(t)
			w.propose(t)
			for _, content := range []string{mine, contentA} {
				w.f.Publish(branchMain, map[string]string{fileA: content})
				w.must(t)
				wantFiles(t, w, map[string]string{fileA: content, fileC: newer})
			}
		})
	}
}

// writeInAMerge is a person who merges a topic that changes nothing, and writes the file in the merge commit.
func (w *world) writeInAMerge(t *testing.T, name, content string) {
	t.Helper()
	clone := gittest.TempDir(t)
	w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
	w.f.Plain(clone, "checkout", "-q", "-b", "topic")
	w.f.Plain(clone, "commit", "-q", "--allow-empty", "-m", "a topic")
	w.f.Plain(clone, "checkout", "-q", "main")
	w.f.Plain(clone, "merge", "-q", "--no-ff", "--no-commit", "topic")
	if err := os.WriteFile(filepath.Join(clone, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	w.f.Plain(clone, "commit", "-q", "-a", "-m", "merge the topic, and another version")
	w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")
	w.followed(t)
}

// A merge can hold a version that no commit has, which a person wrote when they made it.
func TestAVersionThatAPersonWroteInAMergeIsTheirs(t *testing.T) {
	for _, merged := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a pull request: %t", merged), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), proposing)
			w.local(t, map[string]string{fileA: "1\n"})
			w.propose(t)
			if merged {
				w.merge(t, asSquash)
				w.local(t, map[string]string{fileA: "2\n"})
				w.propose(t)
				w.must(t)
			}
			w.writeInAMerge(t, fileA, ofAnother)
			w.must(t)
			wantFiles(t, w, map[string]string{fileA: ofAnother})
			want := "1\n"
			if merged {
				want = "2\n"
				w.f.Publish(branchMain, map[string]string{fileA: "1\n"}) // an older one of the application
				w.must(t)
				wantFiles(t, w, map[string]string{fileA: "1\n"})
			}
			w.merge(t, asSquash)

			w.must(t)

			wantFiles(t, w, map[string]string{fileA: want})
		})
	}
}

// The versions of a person can be ones that the application had, and come in the order that it had them. What is on the volume then is what
// they set, and nothing newer that their next one could be older than.
func TestAPersonWhoMergesThePullRequestOverAnOlderVersionTheySetIsFollowed(t *testing.T) {
	for _, another := range []bool{false, true} { // whether the application has changed another file since
		eachWay(t, func(t *testing.T, policy Policy, how string) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			w.local(t, map[string]string{fileA: "1\n"})
			w.local(t, map[string]string{fileA: "2\n"})
			w.propose(t)
			w.f.Publish(branchMain, map[string]string{fileA: "1\n"})
			w.must(t)
			w.merge(t, how)
			want := map[string]string{fileA: "2\n"}
			if another {
				w.local(t, map[string]string{fileC: newer})
				want[fileC] = newer
			}

			w.must(t)

			wantFiles(t, w, want)
		})
	}
}

func TestAPersonWhoGoesThroughTheVersionsOfAPullRequestIsFollowed(t *testing.T) {
	const on, off = "on\n", "off\n"
	for name, versions := range map[string]struct{ pushed, set []string }{
		"on and off":                        {[]string{on, contentA}, []string{on, contentA}},
		"on and off, which was not so":      {[]string{on, off}, []string{on, off, on, off}},
		"on, off and on, and it is undone":  {[]string{on, contentA, on}, []string{contentA, on}},
		"on, off and on, and undone twice":  {[]string{on, contentA, on}, []string{contentA, on, contentA, on}},
		"on, off and on, and a later value": {[]string{on, off, on}, []string{newer, off, on}},
	} {
		for _, policy := range []Policy{FollowRemote, FollowLocal} {
			t.Run(name+", "+string(policy), func(t *testing.T) {
				w := newWorld(t, subPath, resolving(policy), proposing)
				for i, content := range versions.pushed {
					w.local(t, map[string]string{fileA: content, fileC: fmt.Sprint(i, "\n")})
				}
				w.propose(t)
				w.merge(t, asSquash)
				w.must(t)
				for _, content := range versions.set {
					w.f.Publish(branchMain, map[string]string{fileA: content})
					w.must(t)
					wantFiles(t, w, map[string]string{fileA: content})
				}
			})
		}
	}
}

// The application writes another version before the pull sees the last one of the person, so both changed the file.
func TestAVersionOfThePullRequestThatAPersonChoseAgainIsAConflictWithTheNewerOne(t *testing.T) {
	const on = "on\n"
	for name, person := range map[string]func(t *testing.T, w *world) (theirs string){
		"it was on, off and on in the pull request": func(t *testing.T, w *world) string {
			for i, content := range []string{on, contentA, on} {
				w.local(t, map[string]string{fileA: content, fileC: fmt.Sprint(i, "\n")})
			}
			w.propose(t)
			w.merge(t, asSquash)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: contentA})
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: on})
			return on
		},
		"after they went back to an older one": func(t *testing.T, w *world) string {
			w.local(t, map[string]string{fileA: "1\n"})
			w.local(t, map[string]string{fileA: "2\n"})
			w.propose(t)
			w.merge(t, asRebase)
			w.local(t, map[string]string{fileA: "3\n"})
			w.propose(t)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: "1\n"})
			w.must(t)
			w.merge(t, asSquash)
			return "3\n"
		},
		"after they went back through the older ones": func(t *testing.T, w *world) string {
			for _, version := range []string{"1\n", "2\n", "3\n"} {
				w.local(t, map[string]string{fileA: version})
			}
			w.propose(t)
			for _, version := range []string{"2\n", "1\n"} {
				w.f.Publish(branchMain, map[string]string{fileA: version})
				w.must(t)
			}
			w.merge(t, asSquash)
			return "3\n"
		},
		"it was so before the pull request": func(t *testing.T, w *world) string {
			w.local(t, map[string]string{fileA: on})
			w.local(t, map[string]string{fileA: contentA, fileC: newer})
			w.propose(t)
			w.merge(t, asSquash)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: on})
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: contentA})
			return contentA
		},
		"the pull request has the one that they made themselves": func(t *testing.T, w *world) string {
			w.local(t, map[string]string{fileA: "1\n"})
			w.propose(t)
			w.merge(t, asSquash)
			w.local(t, map[string]string{fileC: newer})
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: ofAnother})
			w.must(t)
			w.propose(t)
			w.merge(t, asSquash)
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: "1\n"})
			w.must(t)
			w.f.Publish(branchMain, map[string]string{fileA: ofAnother})
			return ofAnother
		},
		"after they wrote one in a merge": func(t *testing.T, w *world) string {
			w.local(t, map[string]string{fileA: "1\n"})
			w.propose(t)
			w.merge(t, asSquash)
			w.local(t, map[string]string{fileA: "2\n"})
			w.propose(t)
			w.must(t)
			w.writeInAMerge(t, fileA, ofAnother)
			w.must(t)
			w.merge(t, asSquash)
			return "2\n"
		},
	} {
		for _, policy := range []Policy{FollowRemote, FollowLocal} {
			t.Run(name+", "+string(policy), func(t *testing.T) {
				w := newWorld(t, subPath, resolving(policy), proposing)
				want := person(t, w)
				w.local(t, map[string]string{fileA: newer})

				got := w.must(t)

				if policy == FollowLocal {
					want = newer
				}
				wantFiles(t, w, map[string]string{fileA: want})
				if got.Resolution == nil || got.Resolution.Overridden != 1 {
					t.Errorf("the pull = %+v, want the file said to be changed on both sides", got)
				}
			})
		}
	}
}

// A mode is a part of a version.
func TestAPersonWhoTurnsAModeOfAPullRequestOnAndOffAgainIsFollowed(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		t.Run(string(policy), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			file := filepath.Join(w.l.WorkTree, fileA)
			for i, mode := range []os.FileMode{0o755, 0o644} {
				if err := os.Chmod(file, mode); err != nil {
					t.Fatal(err)
				}
				w.f.InCheckout(w.l, "add", fileA)
				w.local(t, map[string]string{fileC: fmt.Sprint(i, "\n")})
			}
			w.propose(t)
			w.merge(t, asSquash)
			w.must(t)
			for _, executable := range []bool{true, false} {
				clone := gittest.TempDir(t)
				w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
				w.f.Plain(clone, "update-index", fmt.Sprintf("--chmod=%s", map[bool]string{true: "+x", false: "-x"}[executable]), fileA)
				w.f.Plain(clone, "commit", "-q", "-m", "a mode")
				w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")
				w.followed(t)
				w.must(t)
				info, err := os.Stat(file)
				if err != nil || (info.Mode()&0o100 != 0) != executable {
					t.Errorf("the mode is %v, %v, want it executable: %t", info.Mode(), err, executable)
				}
			}
		})
	}
}

// A directory that the application replaced by a file has no version of a person.
func TestWhatTheApplicationDidWinsOverASecondMergeOfAFileThatWasADirectory(t *testing.T) {
	for _, how := range []string{asSquash, asRebase} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), proposing)
			w.f.Publish(branchMain, map[string]string{"x/old": asItWas})
			w.must(t)
			drop(t, w.l, "x/old")
			drop(t, w.l, "x")
			w.local(t, map[string]string{"x": "1\n"})
			w.propose(t)
			w.local(t, map[string]string{"x": "2\n"})
			w.merge(t, how)
			w.propose(t)
			w.must(t)
			w.merge(t, how)
			w.local(t, map[string]string{"x": "3\n"})

			w.must(t)

			wantFiles(t, w, map[string]string{"x": "3\n"})
		})
	}
}

// mergeTopic is a person who changes a file on a branch of their own that they began at the commit, and merges it with a merge commit.
func (w *world) mergeTopic(t *testing.T, begun, name, content string) {
	t.Helper()
	clone := gittest.TempDir(t)
	w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
	w.f.Plain(clone, "checkout", "-q", "-b", "topic", begun)
	if err := os.WriteFile(filepath.Join(clone, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	w.f.Plain(clone, "add", "-A")
	w.f.Plain(clone, "commit", "-q", "-m", "a topic")
	w.f.Plain(clone, "checkout", "-q", "main")
	w.f.Plain(clone, "merge", "-q", "--no-ff", "-m", "merge the topic", "topic")
	w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")
	w.followed(t)
}

// The merge of a branch that was begun before a file changed differs from that branch in the file, and has not touched it.
func TestAMergeOfAnOlderBranchTouchesNoFileOfThePullRequest(t *testing.T) {
	for _, now := range []string{ofAnother, newer} {
		eachWay(t, func(t *testing.T, policy Policy, how string) {
			w := newWorld(t, subPath, resolving(policy), proposing)
			begun := w.followed(t)
			w.f.Publish(branchMain, map[string]string{fileA: ofAnother})
			w.must(t)
			w.local(t, map[string]string{fileA: mine})
			w.propose(t)
			w.local(t, map[string]string{fileA: now})
			w.mergeTopic(t, begun, "topic.json", ofAnother)
			w.must(t)
			w.merge(t, how)

			got := w.must(t)

			if got.Resolution != nil && got.Resolution.Conflicted() {
				t.Errorf("result = %+v, want no conflict", got)
			}
			wantFiles(t, w, map[string]string{fileA: now})
		})
	}
}

// The followed branch has the commits of the branches that were merged into it, and who made them touched their files.
func TestAFileThatAPersonTouchedOnABranchThatWasMergedIsTheirs(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: mine})
	w.propose(t)
	for _, content := range []string{ofAnother, contentA} {
		w.mergeTopic(t, w.followed(t), fileA, content)
		w.must(t)
		wantFiles(t, w, map[string]string{fileA: content})
	}
	w.merge(t, asSquash)

	w.must(t)

	wantFiles(t, w, map[string]string{fileA: mine})
}

// A file of the pull request that had to go for a directory of the repository was not taken back by the application.
func TestAFileOfThePullRequestThatHadNoPlaceIsTakenWhenAPersonMakesPlaceForIt(t *testing.T) {
	for _, sent := range []bool{false, true} {
		w := newWorld(t, subPath, resolving(FollowRemote), proposing)
		w.local(t, map[string]string{"x": mine, fileC: mine})
		w.propose(t)
		w.f.Publish(branchMain, map[string]string{"x/other": ofAnother})
		if got := w.must(t); got.Resolution == nil || len(got.Resolution.Dropped) != 1 {
			t.Fatalf("result = %+v, want x dropped", got)
		}
		if sent {
			w.propose(t)
			w.must(t)
		}
		clone := gittest.TempDir(t)
		w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
		w.f.Plain(clone, "rm", "-rq", "x")
		if err := os.WriteFile(filepath.Join(clone, "x"), []byte(mine), 0o644); err != nil {
			t.Fatal(err)
		}
		w.f.Plain(clone, "add", "-A")
		w.f.Plain(clone, "commit", "-q", "-m", "x of the pull request, in place of the directory")
		w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")

		w.must(t)

		wantFiles(t, w, map[string]string{"x": mine, fileC: mine})
	}
}

// The same the other way round: a file below a directory had to go for a file of the repository that has the name of the directory.
func TestAFileBelowADirectoryThatHadNoPlaceIsTakenWhenAPersonMakesPlaceForIt(t *testing.T) {
	for _, atOnce := range []bool{true, false} {
		t.Run(fmt.Sprintf("at once: %t", atOnce), func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), proposing)
			w.local(t, map[string]string{"x/deep/a": mine, fileC: mine})
			w.propose(t)
			// Git before 2.45.1 does not see that the two clash when the name is the last of the index.
			w.f.Publish(branchMain, map[string]string{"x": ofAnother, "z.json": ofAnother})
			if got := w.must(t); got.Resolution == nil || len(got.Resolution.Dropped) != 1 {
				t.Fatalf("result = %+v, want x/deep/a dropped", got)
			}
			if !atOnce {
				w.f.Publish(branchMain, gone("x"))
				w.must(t)
			}
			clone := gittest.TempDir(t)
			w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
			if atOnce {
				w.f.Plain(clone, "rm", "-q", "x")
			}
			if err := os.MkdirAll(filepath.Join(clone, "x", "deep"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(clone, "x", "deep", "a"), []byte(mine), 0o644); err != nil {
				t.Fatal(err)
			}
			w.f.Plain(clone, "add", "-A")
			w.f.Plain(clone, "commit", "-q", "-m", "the file of the pull request, in place of the file x")
			w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")
			w.followed(t)

			w.must(t)

			wantFiles(t, w, map[string]string{"x/deep/a": mine, fileC: mine})
		})
	}
}

func TestAPersonWhoChangesTheModeOfAFileOfThePullRequestInTheMergeHasChangedIt(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: mine, fileB: mine})
	w.propose(t)
	w.local(t, map[string]string{fileA: newer, fileB: newer})
	clone := gittest.TempDir(t)
	w.f.Plain(clone, "clone", "-q", w.f.Bare, ".")
	w.f.Plain(clone, "merge", "-q", "--squash", "origin/"+ownBranch)
	w.f.Plain(clone, "update-index", "--chmod=+x", fileA)
	w.f.Plain(clone, "commit", "-q", "-m", "squash, and executable")
	w.f.Plain(clone, "push", "-q", "origin", "HEAD:main")

	if got := w.must(t); got.Resolution == nil || got.Resolution.Overridden != 1 {
		t.Errorf("result = %+v, want a conflict about %s", got, fileA)
	}
	wantFiles(t, w, map[string]string{fileA: mine, fileB: newer})
	if mode := w.modeIn(t, "HEAD", fileA); mode != modeExec {
		t.Errorf("%s has the mode %s, want the one of the person, %s", fileA, mode, modeExec)
	}
}

func TestAModeThatTheApplicationTookBackSinceThePushStaysSo(t *testing.T) {
	for _, policy := range []Policy{FollowRemote, FollowLocal} {
		w := newWorld(t, subPath, resolving(policy), proposing)
		file := filepath.Join(w.l.WorkTree, fileA)
		if err := os.Chmod(file, 0o755); err != nil {
			t.Fatal(err)
		}
		w.local(t, map[string]string{fileB: mine})
		w.propose(t)
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
		w.local(t, map[string]string{fileC: newer})
		w.merge(t, asSquash)

		w.must(t)

		if mode := w.modeIn(t, "HEAD", fileA); mode == modeExec {
			t.Errorf("%s: %s is executable again", policy, fileA)
		}
		wantFiles(t, w, map[string]string{fileA: contentA, fileB: mine, fileC: newer})
	}
}

// What the checkout keeps of its pushes is something to know. A pull goes on without it, and with the tracking ref in its place.
func TestARecordOfThePushesThatSaysNothingStopsNoPull(t *testing.T) {
	record := func(w *world) string { return filepath.Join(w.l.StateDir, pushed.Name) }
	for name, spoil := range map[string]func(t *testing.T, w *world) error{
		"no record": func(_ *testing.T, w *world) error { return os.Remove(record(w)) },
		"empty":     func(_ *testing.T, w *world) error { return os.WriteFile(record(w), nil, 0o600) },
		"torn":      func(_ *testing.T, w *world) error { return os.WriteFile(record(w), []byte(`{"version":1,"bra`), 0o600) },
		"of another": func(_ *testing.T, w *world) error {
			return pushed.Write(w.l.StateDir, "treebind/other", pushed.Commits{Last: w.head()})
		},
		"of commits that are gone": func(_ *testing.T, w *world) error {
			return pushed.Write(w.l.StateDir, ownBranch, pushed.Commits{Last: strings.Repeat("1", 40), Before: strings.Repeat("2", 40)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, subPath, resolving(FollowRemote), proposing)
			w.local(t, map[string]string{fileA: mine, addedJSON: mine})
			w.propose(t)
			if err := spoil(t, w); err != nil {
				t.Fatal(err)
			}
			w.local(t, map[string]string{fileA: newer}, addedJSON)
			w.merge(t, asSquash)

			if got := w.must(t); got.Resolution == nil || got.Resolution.Conflicted() {
				t.Errorf("result = %+v, want the two sides brought together with no conflict", got)
			}
			wantFiles(t, w, map[string]string{fileA: newer, addedJSON: ""})
		})
	}
}

func TestAPullWhoseRecordOfThePushesCannotBeReadIsAFailureThatNamesIt(t *testing.T) {
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	w.local(t, map[string]string{fileA: mine})
	w.f.Publish(branchMain, map[string]string{fileB: mine})
	if err := os.Mkdir(filepath.Join(w.l.StateDir, pushed.Name), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := w.pull(t)

	if wantReason(t, err, ReasonPullFailed); err == nil || !strings.Contains(err.Error(), pushed.Name) {
		t.Errorf("err = %v, want it to name %s", err, pushed.Name)
	}
}

func TestWhatTheBranchWasAtIsForgottenByAPullAfterAPushThatWasAnswered(t *testing.T) {
	kept := func(w *world) pushed.Commits {
		t.Helper()
		commits, err := pushed.Read(w.l.StateDir, ownBranch)
		if err != nil {
			t.Fatal(err)
		}
		return commits
	}
	var lost error
	w := newWorld(t, subPath, resolving(FollowRemote), proposing, func(o *Options) { o.Fence = func(context.Context) error { return lost } })
	w.local(t, map[string]string{fileA: mine})
	w.propose(t)
	first := w.head()
	w.local(t, map[string]string{fileA: newer})
	w.proposeUnanswered(t)
	second := w.head()
	w.must(t)
	if got, want := kept(w), (pushed.Commits{Last: second, Before: first}); got != want {
		t.Errorf("after a push with no answer the checkout keeps %+v, want %+v", got, want)
	}
	w.f.InCheckout(w.l, "update-ref", ownRef, second)

	lost = errors.New("another agent holds the lock")
	w.must(t)
	if got := kept(w); got.Before != first {
		t.Errorf("the record was written without the writer lock: %+v", got)
	}

	lost = nil
	w.f.Publish(branchMain, map[string]string{fileB: ofAnother})
	edited := filepath.Join(w.l.WorkTree, fileB)
	was, err := os.ReadFile(edited)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edited, []byte(newer), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = w.pull(t)
	wantReason(t, err, ReasonBlocked)
	if got := kept(w); got.Before != first {
		t.Errorf("a pull that did not bring what the repository has forgot what the branch was at before: %+v", got)
	}

	if err := os.WriteFile(edited, was, 0o644); err != nil {
		t.Fatal(err)
	}
	w.must(t)
	if got, want := kept(w), (pushed.Commits{Last: second}); got != want {
		t.Errorf("after an answer and a pull the checkout keeps %+v, want %+v", got, want)
	}
}

// Many files are looked for in the history at once, and their names do not sort as the directories that they are in.
func TestWhichOfManyFilesAPersonTouchedSinceThePushIsTold(t *testing.T) {
	const files = 250
	name := func(i int) string {
		if i == files-2 {
			return "many/000.bak" // which begins as a file that a person touched
		}
		return fmt.Sprintf([]string{"many/%03d", "many/%03d/deep", "many-%03d", "many/a-%03d", "many/a/%03d", "%03d [*]"}[i%6], i)
	}
	touched := []int{0, 1, 2, 3, 4, 5, 100, files - 1}
	w := newWorld(t, subPath, resolving(FollowRemote), proposing)
	first := map[string]string{}
	for i := range files {
		first[name(i)] = asItWas
	}
	w.f.Publish(branchMain, first)
	w.must(t)
	pushedNow, again, back := map[string]string{}, map[string]string{}, map[string]string{}
	for i := range files {
		pushedNow[name(i)] = mine
	}
	for _, i := range touched {
		again[name(i)], back[name(i)] = ofAnother, asItWas
	}
	w.local(t, pushedNow)
	w.propose(t)
	w.local(t, first)
	w.f.Publish(branchMain, again)
	w.f.Publish(branchMain, back)
	w.must(t)
	w.merge(t, asSquash)

	w.must(t)

	want := map[string]string{}
	for i := range files {
		want[name(i)] = asItWas
	}
	for _, i := range touched {
		want[name(i)] = mine
	}
	wantFiles(t, w, want)
}
