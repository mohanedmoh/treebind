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

package app

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/commit"
	"github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/gittest"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/pullrequest"
	"github.com/treebind/treebind/internal/agent/push"
	"github.com/treebind/treebind/internal/agent/scan"
)

// What the settings of a Treebind that makes pull requests make of the agent (docs/adr/0082).

const (
	wiredBranch    = "treebind/apps/dashboards"
	wiredNamespace = "apps"
	wiredName      = "dashboards"
	wiredHead      = "1111111111111111111111111111111111111111"
)

// The token of the App is asked for the right to make pull requests as well as the one to write, and only by a Treebind that makes them.
func TestTheTokenOfTheAppIsAskedForPullRequestsOnlyByATreebindThatMakesThem(t *testing.T) {
	for name, tt := range map[string]struct {
		branch string
		want   map[string]any
	}{
		"a Treebind that makes pull requests": {wiredBranch, map[string]any{"contents": appWrite, "pull_requests": appWrite}},
		"one that does not":                   {"", map[string]any{"contents": appWrite}},
	} {
		t.Run(name, func(t *testing.T) {
			app := newAnApp(t, config.DirectionBidirectional)
			app.a.Config.PullRequestBranch = tt.branch
			options, err := app.a.checkoutOptions()
			if err != nil {
				t.Fatal(err)
			}

			if err := options.Git.TokenSource.Ensure(context.Background()); err != nil {
				t.Fatal(err)
			}

			permissions, _ := (<-app.asked)["permissions"].(map[string]any)
			if len(permissions) != len(tt.want) {
				t.Errorf("the token was asked for with %v, want %v", permissions, tt.want)
			}
			for permission, right := range tt.want {
				if permissions[permission] != right {
					t.Errorf("the token was asked for with %v, want %v", permissions, tt.want)
				}
			}
		})
	}
}

// The step is made from the settings: the repository, the branch of its own, the branch that the checkout follows, the title and the
// body, which have the namespace and the name of the Treebind and nothing that a person wrote, and the token of the App.
func TestTheStepOfTheAgentIsMadeFromItsSettings(t *testing.T) {
	app := newAnApp(t, config.DirectionBidirectional)
	app.a.Config.PullRequestBranch, app.a.Config.Namespace, app.a.Config.Name = wiredBranch, wiredNamespace, wiredName
	options, err := app.a.checkoutOptions()
	if err != nil {
		t.Fatal(err)
	}

	step, err := app.a.makePullRequests(testBranch, options.Git.TokenSource)
	if err != nil {
		t.Fatal(err)
	}
	got, err := step.AfterPush(context.Background(), wiredHead, nil)

	if err != nil || !got.Opened || got.PullRequest.Number != 12 {
		t.Fatalf("AfterPush = %+v, %v, want the pull request opened", got, err)
	}
	look, open := <-app.pulls, <-app.pulls
	query, _ := url.ParseQuery(look.query)
	if look.method != http.MethodGet || look.path != "/repos/acme/dashboards/pulls" || query.Get("head") != "acme:"+wiredBranch || query.Get("base") != testBranch {
		t.Errorf("the look was %+v, want the pull requests from the own branch into the followed one", look)
	}
	if open.method != http.MethodPost || open.path != "/repos/acme/dashboards/pulls" || open.authorization != "Bearer "+appTestToken {
		t.Errorf("the opening was %+v, want a POST with the token of the App", open)
	}
	if open.body["head"] != wiredBranch || open.body["base"] != testBranch || open.body["title"] != "Changes from the Treebind apps/dashboards" {
		t.Errorf("the pull request is %v, want the own branch into main with the fixed title", open.body)
	}
	if text, _ := open.body["body"].(string); !strings.Contains(text, "apps/dashboards") || strings.Contains(text, "\n\n\n") {
		t.Errorf("the body is %q, want a fixed text that names the Treebind", text)
	}
}

func TestThePullRequestsOfAnAgentWithNoTokenOfAnAppCannotBeMade(t *testing.T) {
	a := &agent{}
	a.Config.PullRequestBranch, a.Config.RepoURL = wiredBranch, appRepository

	step, err := a.makePullRequests(testBranch, nil)

	if err == nil || step != nil || !strings.Contains(err.Error(), "GitHub App") {
		t.Errorf("makePullRequests = %v, %v, want a refusal that says that pull requests need a GitHub App", step, err)
	}
}

// The pusher sends the commits to the own branch, and to no other, when the Treebind makes pull requests.
func TestThePusherIsGivenTheOwnBranchOfATreebindThatMakesPullRequests(t *testing.T) {
	for name, branch := range map[string]string{"one that does": wiredBranch, "one that does not": ""} {
		t.Run(name, func(t *testing.T) {
			w := newPushWorld()
			f := newFakePullRequests()
			start(t, w.with(func(o *Options) {
				o.Config.PullRequestBranch = branch
				o.PullRequests = f
			}))
			w.scanner.awaitBegun(t)

			options := <-w.opts

			if options.OwnBranch != branch {
				t.Errorf("the pusher was given the own branch %q, want %q", options.OwnBranch, branch)
			}
		})
	}
}

// The puller knows the own branch too, and takes what a person merged of it for the agent's own work (docs/adr/0107).
func TestThePullerIsGivenTheOwnBranchOfATreebindThatMakesPullRequests(t *testing.T) {
	for name, branch := range map[string]string{"with pull requests": wiredBranch, "without": ""} {
		t.Run(name, func(t *testing.T) {
			w := newPushWorld()
			take, options := pullOptionsOf()
			start(t, w.with(func(o *Options) {
				o.Config.PullRequestBranch = branch
				o.PullRequests = newFakePullRequests()
			}, take))

			if got := w.untilPulled(t, options); got.OwnBranch != branch {
				t.Errorf("the puller was given the own branch %q, want %q", got.OwnBranch, branch)
			}
		})
	}
}

// A step that cannot be made, as for a repository with no GitHub App, is said in the check of the pull request, and the commits are
// pushed to the branch all the same.
func TestAStepThatCannotBeMadeIsSaidInTheCheckAndThePushGoesOn(t *testing.T) {
	w := newPushWorld()
	w.pusher.answer = func(int) (push.Result, error) { return ownPush(push.Pushed), nil }
	r := start(t, w.with(func(o *Options) { o.Config.PullRequestBranch = wiredBranch }))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	got, ok := pullRequestCheck(t, r)
	if !ok || got.Outcome != outcomeFailed || got.Reason != push.ReasonPushFailed || !strings.Contains(got.Message, "cannot be set up") {
		t.Errorf("pull request check = %+v, want it failed with PushFailed, saying that it cannot be set up", got)
	}
	if pushed, _ := pushCheck(t, r); pushed.Outcome != outcomePassed {
		t.Errorf("push = %+v, want the push to have passed: the commits are on the branch", pushed)
	}
}

// The whole of it on a real repository, with the stand-in of the API of GitHub: the application writes a file, it settles and is
// committed, the commit is pushed to the branch of its own and not to the one that is followed, and the pull request is opened once.
func TestPushesToTheOwnBranchAndOpensThePullRequestOnARealRepository(t *testing.T) {
	f := gittest.New(t)
	f.Publish(testBranch, map[string]string{jsonA: "a\n"})
	followed := strings.TrimSpace(f.Plain(f.Bare, "rev-parse", "refs/heads/"+testBranch))
	where := f.Layout(subDir)
	clock := newTickWall()
	app := newAnApp(t, config.DirectionBidirectional)
	github, err := pullrequest.NewGitHub(pullrequest.GitHub{
		URL: appRepository, UserAgent: "treebind-agent-test", APIBase: gitHubAppAPIBase,
		Token:   func(context.Context) (string, error) { return appTestToken, nil },
		NewHTTP: app.a.gitHubAppClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	pulls := &pullrequest.Step{
		Host: github, Branch: wiredBranch, Base: testBranch, Title: "Changes from the Treebind apps/dashboards", Body: "the fixed text",
	}
	r := start(t, func(o *Options) {
		o.Config.MountPath, o.Config.SubPath = f.Claim, subDir
		o.Config.RepoURL, o.Config.RepoBranch = f.URL, testBranch
		o.Config.SyncInterval, o.Config.SettleTime = time.Hour, settleFor
		o.Config.SyncDirection = config.DirectionBidirectional
		o.Config.PullRequestBranch = wiredBranch
		o.Config.CommitAuthorName, o.Config.CommitAuthorEmail, o.Config.CommitMessageTemplate = authorOfTheTests, emailOfTheTests, templateOfTests
		o.SyncClock, o.SyncRandom = clock, func() float64 { return 0.5 }
		o.ScanInterval, o.ScanGap = scanEvery, scanGap
		o.PullRequests = pulls
		o.Checkout = func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
			options.Git, options.FetchTimeout = f.GitOptions(), time.Minute
			return checkout.Open(ctx, options)
		}
		o.NewPuller = func(options pull.Options) (Puller, error) {
			options.Git = f.GitOptions()
			return pull.New(options)
		}
		o.NewScanner = func(options scan.Options) (Scanner, error) {
			options.Git = f.GitOptions()
			return scan.New(options)
		}
		o.NewCommitter = func(options commit.Options) (Committer, error) {
			options.Git = f.GitOptions()
			return commit.New(options)
		}
		o.NewPusher = func(options push.Options) (Pusher, error) {
			options.Git = f.GitOptions()
			return push.New(options)
		}
	})
	eventually(t, "the checkout", func() bool {
		got, found := checkoutCheck(t, r)
		return found && got.Outcome == outcomePassed
	})

	gittest.Write(t, where, jsonB, "written by the application\n")

	eventually(t, "the pull request", func() bool {
		got, found := pullRequestCheck(t, r)
		return found && got.Outcome == outcomePassed && got.Reason == pullrequest.ReasonPullRequestOpen
	})
	own := strings.TrimSpace(f.Plain(f.Bare, "rev-parse", "refs/heads/"+wiredBranch))
	if own != f.InCheckout(where, "rev-parse", "HEAD") {
		t.Errorf("the own branch of the repository is at %s, want the head of the checkout", own)
	}
	if now := strings.TrimSpace(f.Plain(f.Bare, "rev-parse", "refs/heads/"+testBranch)); now != followed {
		t.Errorf("the followed branch moved to %s from %s: the agent pushes to the own branch alone", now, followed)
	}
	if names := f.Plain(f.Bare, "diff", "--name-status", followed, own); !strings.Contains(names, "A\t"+subDir+"/"+jsonB) && !strings.Contains(names, "A\t"+jsonB) {
		t.Errorf("the own branch differs from the followed one by %q, want the file added", names)
	}
	var opens int
	for len(app.pulls) > 0 {
		if call := <-app.pulls; call.method == http.MethodPost {
			opens++
		}
	}
	if opens != 1 {
		t.Errorf("the pull request was opened %d times, want once", opens)
	}
}

// The pull request is made into the branch that the checkout follows, whichever it is, and not into one that the code assumes: the scans
// make the step once the checkout says which branch it made.
func TestTheScansMakeTheStepWithTheBranchThatTheCheckoutFollows(t *testing.T) {
	const followed = "release/2"
	app := newAnApp(t, config.DirectionBidirectional)
	w := newPushWorld()
	w.pusher.answer = func(int) (push.Result, error) { return ownPush(push.Pushed), nil }
	r := start(t, w.with(func(o *Options) {
		o.Config.RepoURL, o.Config.CABundleFile = appRepository, app.a.Config.CABundleFile
		o.Config.GitHubAppID, o.Config.GitHubAppInstallationID = app.a.Config.GitHubAppID, app.a.Config.GitHubAppInstallationID
		o.Config.GitHubAppKeyFile = app.a.Config.GitHubAppKeyFile
		o.Config.Namespace, o.Config.Name, o.Config.PullRequestBranch = wiredNamespace, wiredName, wiredBranch
		o.Checkout = func(context.Context, checkout.Options) (checkout.Result, error) {
			return checkout.Result{Outcome: checkout.Cloned, Branch: followed, Commit: testCommit}, nil
		}
	}))

	w.settle(t, changed(fileOne, scan.Modified, 1))

	eventually(t, "the pull request", func() bool {
		got, found := pullRequestCheck(t, r)
		return found && got.Outcome == outcomePassed && got.Reason == pullrequest.ReasonPullRequestOpen
	})
	var open pullCall
	for len(app.pulls) > 0 {
		if call := <-app.pulls; call.method == http.MethodPost {
			open = call
		}
	}
	if open.body["base"] != followed || open.body["head"] != wiredBranch {
		t.Errorf("the pull request is %v, want the own branch into %s, the branch that the checkout follows", open.body, followed)
	}
}

func TestSaysThePullRequestIsNotTriedWhileAVolumeCheckFails(t *testing.T) {
	w := newPushWorld()
	r := start(t, w.with(func(o *Options) {
		o.Config.PullRequestBranch = wiredBranch
		o.Preflight = func(context.Context, string, string) []preflight.Result { return failed }
	}))

	eventually(t, "the pull request row", func() bool {
		got, ok := pullRequestCheck(t, r)
		return ok && got.Outcome == outcomeSkipped && got.Reason == preflight.ReasonNotChecked && strings.Contains(got.Message, "a volume check failed")
	})
}
