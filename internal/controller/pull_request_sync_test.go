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

package controller

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// openPullRequest is the check of a pull request that waits for a person, which says its number and its address, which Synced does not.
func openPullRequest() status.Check {
	check := checkOf(app.CheckPullRequest, preflight.Passed, treebindv1alpha1.ReasonPullRequestOpen)
	check.Message = "pull request #12: https://github.com/example/dashboards/pull/12"
	return check
}

// The pull request is of commits that wait for a person, so the volume and the repository do not agree until it is merged, and
// Synced says so with its own reason, whether or not they agreed before the commits (docs/adr/0082).
func TestSyncedSaysThatTheCommitsWaitInAPullRequestWhileItIsOpen(t *testing.T) {
	for name, agreed := range map[string]string{"they had agreed before": commitOne, "they never agreed": ""} {
		t.Run(name, func(t *testing.T) {
			report := syncReport(bidirectional, agreed, openPullRequest())

			got := syncedConditionOf(report, bidirectional, testSyncInterval, agreed, syncGeneration)

			if got.Status != metav1.ConditionTrue || got.Reason != treebindv1alpha1.ReasonPullRequestOpen || got.ObservedGeneration != syncGeneration {
				t.Fatalf("Synced = %+v, want True with PullRequestOpen", got)
			}
			if !strings.Contains(got.Message, "pull request") || !strings.Contains(got.Message, "No step of the sync failed") {
				t.Errorf("message = %q, want it to say that no step failed and that the commits wait in a pull request", got.Message)
			}
			// A condition is read by everyone who can read the Treebind: the number and the address are in the check.
			for _, leak := range []string{"#12", "://", "github.com"} {
				if strings.Contains(got.Message, leak) {
					t.Errorf("message = %q, which holds %q of the check of the agent", got.Message, leak)
				}
			}
		})
	}
}

func TestAStepThatFailedIsSaidBeforeAPullRequestThatIsOpen(t *testing.T) {
	report := syncReport(bidirectional, commitOne, openPullRequest(), failedCheck(app.CheckPull, treebindv1alpha1.ReasonFetchFailed))

	got := syncedConditionOf(report, bidirectional, testSyncInterval, commitOne, syncGeneration)

	if got.Status != metav1.ConditionFalse || got.Reason != treebindv1alpha1.ReasonFetchFailed {
		t.Errorf("Synced = %+v, want False with FetchFailed: a failed pull is not hidden by a pull request that waits", got)
	}
}

func TestSyncedSaysThatAPullRequestThatAPersonClosedFailsTheSyncUntilAPersonDecides(t *testing.T) {
	report := syncReport(bidirectional, commitOne, failedCheck(app.CheckPullRequest, treebindv1alpha1.ReasonPullRequestClosed))

	got := syncedConditionOf(report, bidirectional, testSyncInterval, commitOne, syncGeneration)

	if got.Status != metav1.ConditionFalse || got.Reason != treebindv1alpha1.ReasonPullRequestClosed {
		t.Fatalf("Synced = %+v, want False with PullRequestClosed", got)
	}
	if !strings.HasPrefix(got.Message, stepPhrase(checkPullRequest)) || !strings.Contains(got.Message, "closed the pull request") {
		t.Errorf("message = %q, want it to begin with the phrase of the step and say that a person closed the pull request", got.Message)
	}
	if strings.Contains(got.Message, agentText) {
		t.Errorf("message = %q, which holds what the agent said", got.Message)
	}
	if WaitsForRepository(treebindv1alpha1.ReasonPullRequestClosed, bidirectional) {
		t.Error("a pull request that a person closed waits for the repository: it waits for a person, and Ready is False")
	}
}

func TestACallOfThePullRequestThatDidNotWorkIsSaidWithTheReasonOfAPushThatFailed(t *testing.T) {
	for _, reason := range []string{
		treebindv1alpha1.ReasonAuthenticationFailed, treebindv1alpha1.ReasonPushRejected, treebindv1alpha1.ReasonPushFailed,
	} {
		got := syncedConditionOf(syncReport(bidirectional, commitOne, failedCheck(app.CheckPullRequest, reason)), bidirectional, testSyncInterval, commitOne, syncGeneration)

		if got.Status != metav1.ConditionFalse || got.Reason != reason || !strings.HasPrefix(got.Message, stepPhrase(checkPullRequest)) {
			t.Errorf("%s: Synced = %+v, want False with that reason, said by the step of the pull request", reason, got)
		}
	}
}

// A pull request that was merged is a branch that the next pull takes in, and the agreement is the one of the pull, so that Synced
// is what it was before the pull request: InSync, or Unknown while nothing agreed.
func TestAMergedPullRequestLeavesSyncedAsThePullMakesIt(t *testing.T) {
	merged := checkOf(app.CheckPullRequest, preflight.Passed, "")

	if got := syncedConditionOf(syncReport(bidirectional, commitOne, merged), bidirectional, testSyncInterval, commitOne, syncGeneration); got.Reason != treebindv1alpha1.ReasonInSync {
		t.Errorf("Synced = %+v, want InSync", got)
	}
	if got := syncedConditionOf(syncReport(bidirectional, "", merged), bidirectional, testSyncInterval, "", syncGeneration); got.Reason != treebindv1alpha1.ReasonSyncPending {
		t.Errorf("Synced = %+v, want SyncPending while nothing agreed", got)
	}
}

// An agent that makes no pull requests, or one of a release that does not know them, reports no such check, and Synced is as it was.
func TestAReportWithNoPullRequestCheckLeavesSyncedAsItWas(t *testing.T) {
	if got := syncedConditionOf(syncReport(bidirectional, commitOne), bidirectional, testSyncInterval, commitOne, syncGeneration); got.Reason != treebindv1alpha1.ReasonInSync {
		t.Errorf("Synced = %+v, want InSync", got)
	}
}

// A check that is there and was skipped, as before the first push to the branch, is no pull request that waits.
func TestAPullRequestCheckThatWasNotTriedLeavesSyncedAsItWas(t *testing.T) {
	skipped := checkOf(app.CheckPullRequest, preflight.Skipped, preflight.ReasonNotChecked)

	if got := syncedConditionOf(syncReport(bidirectional, commitOne, skipped), bidirectional, testSyncInterval, commitOne, syncGeneration); got.Reason != treebindv1alpha1.ReasonInSync {
		t.Errorf("Synced = %+v, want InSync", got)
	}
}
