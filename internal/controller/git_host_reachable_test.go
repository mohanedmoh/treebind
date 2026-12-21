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
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/reach"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// reachReport is the report of a bidirectional agent that is in sync, with the checks given, and that says what it knows
// of the Git host: reachability is nil for nothing.
func reachReport(reachability *status.Check, given ...status.Check) *status.Report {
	report := syncReport(bidirectional, commitOne, given...)
	report.Reachability = reachability
	return report
}

// reachCheck is the report's Reachability with the outcome and the reason, and a message of the agent that names the
// host and its address, which no condition may show.
func reachCheck(outcome preflight.Outcome, reason string) *status.Check {
	return &status.Check{Name: status.CheckReachability, Outcome: string(outcome), Reason: reason,
		Message: "a TCP connection to port 22 of git.internal.example (10.1.2.3) could not be opened: " + agentText}
}

func reachCondition(t *testing.T, conditions []metav1.Condition) metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(conditions, treebindv1alpha1.ConditionGitHostReachable)
	if condition == nil {
		t.Fatal("there is no GitHostReachable condition")
	}
	return *condition
}

func TestGitHostReachableSaysWhatTheAgentFoundInFixedSentences(t *testing.T) {
	for name, c := range map[string]struct {
		report  *status.Report
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		"the agent does not say": {
			report: reachReport(nil),
			status: metav1.ConditionUnknown, reason: treebindv1alpha1.ReasonSyncPending, message: reachUnsaidMessage,
		},
		"the host answered": {
			report: reachReport(reachCheck(preflight.Passed, reach.ReasonReachable)),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonReachable, message: reachableMessage,
		},
		"a passed check with a reason of another release": {
			report: reachReport(reachCheck(preflight.Passed, "ReachableThroughAProxy")),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonReachable, message: reachableMessage,
		},
		"no such name": {
			report: reachReport(reachCheck(preflight.Failed, reach.ReasonHostNotResolved)),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonHostNotResolved,
			message: unreachableSentences[treebindv1alpha1.ReasonHostNotResolved] + ". " + reachRetrySentence + ". " +
				readMoreSentence,
		},
		"a closed port": {
			report: reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionRefused)),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonConnectionRefused,
			message: unreachableSentences[treebindv1alpha1.ReasonConnectionRefused] + ". " + reachRetrySentence + ". " +
				readMoreSentence,
		},
		"no route": {
			report: reachReport(reachCheck(preflight.Failed, reach.ReasonNetworkUnreachable)),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonNetworkUnreachable,
			message: unreachableSentences[treebindv1alpha1.ReasonNetworkUnreachable] + ". " + reachRetrySentence + ". " +
				readMoreSentence,
		},
		"dropped": {
			report: reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut)),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonConnectionTimedOut,
			message: unreachableSentences[treebindv1alpha1.ReasonConnectionTimedOut] + ". " + reachRetrySentence + ". " +
				readMoreSentence,
		},
		"a cause of another release": {
			report: reachReport(reachCheck(preflight.Failed, "<script>")),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonOtherReason,
			message: otherUnreachableSentence + ". " + reachRetrySentence + ". " + readMoreSentence,
		},
		"an outcome of another release": {
			report: reachReport(reachCheck("Maybe", reach.ReasonConnectionRefused)),
			status: metav1.ConditionUnknown, reason: treebindv1alpha1.ReasonSyncPending, message: reachUnsaidMessage,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := reachCondition(t, answered(awaiting(), c.report))
			if got.Status != c.status || got.Reason != c.reason || got.Message != c.message {
				t.Errorf("condition = %s %s %q\nwant %s %s %q", got.Status, got.Reason, got.Message, c.status, c.reason, c.message)
			}
			if got.ObservedGeneration != syncGeneration {
				t.Errorf("observed generation = %d, want %d", got.ObservedGeneration, syncGeneration)
			}
			// Nothing of the agent's own text, and neither the host nor its address.
			for _, text := range []string{agentText, "git.internal.example", "10.1.2.3", "<script>"} {
				if strings.Contains(got.Message, text) {
					t.Errorf("the message %q holds %q", got.Message, text)
				}
			}
		})
	}
}

func TestGitHostReachableIsUnknownWhenTheReportIsNotReadOrNotOfTheSpec(t *testing.T) {
	failedHost := reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut))
	gone := reachCondition(t, pollFrom(answered(awaiting(), failedHost), bidirectional, nil, yes))
	if gone.Status != metav1.ConditionUnknown || gone.Reason != treebindv1alpha1.ReasonAgentUnreachable {
		t.Errorf("an agent that is not reached: %s %s, want Unknown AgentUnreachable", gone.Status, gone.Reason)
	}

	outdated := reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut))
	outdated.TemplateHash = strings.Repeat("0", len(hashOfSpec))
	old := reachCondition(t, answered(awaiting(), outdated))
	if old.Status != metav1.ConditionUnknown || old.Reason != treebindv1alpha1.ReasonAgentOutdated {
		t.Errorf("a report of another template: %s %s, want Unknown AgentOutdated", old.Status, old.Reason)
	}

	// A poll that gets no report and is not unreachable yet changes nothing.
	kept := reachCondition(t, pollFrom(answered(awaiting(), failedHost), bidirectional, nil, metav1.ConditionUnknown))
	if kept.Status != metav1.ConditionFalse || kept.Reason != treebindv1alpha1.ReasonConnectionTimedOut {
		t.Errorf("a poll that says nothing: %s %s, want what the last report said", kept.Status, kept.Reason)
	}
}

func TestAWaitingTreebindHasTheGitHostReachableCondition(t *testing.T) {
	got := reachCondition(t, awaiting())
	if got.Status != metav1.ConditionUnknown || got.Reason != treebindv1alpha1.ReasonAwaitingAgentReport {
		t.Errorf("condition = %s %s, want Unknown until the agent reports", got.Status, got.Reason)
	}
}

func TestWhatTheAgentKnowsOfTheGitHostChangesNeitherSyncedNorReady(t *testing.T) {
	fetchFailed := failedCheck(app.CheckPull, treebindv1alpha1.ReasonFetchFailed)
	for _, reachability := range []*status.Check{
		nil,
		reachCheck(preflight.Passed, reach.ReasonReachable),
		reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut),
		reachCheck(preflight.Failed, "<a cause of another release>"),
	} {
		got := answered(awaiting(), reachReport(reachability, fetchFailed))
		synced := meta.FindStatusCondition(got, treebindv1alpha1.ConditionSynced)
		if synced.Status != metav1.ConditionFalse || synced.Reason != treebindv1alpha1.ReasonFetchFailed {
			t.Errorf("with %+v Synced is %s %s, want False FetchFailed: the probe changes no step", reachability,
				synced.Status, synced.Reason)
		}
		// Ready follows only a reason of Synced that waits for a person, and FetchFailed waits for the repository.
		if !WaitsForRepository(synced.Reason, bidirectional) {
			t.Errorf("Synced %s would make Ready False", synced.Reason)
		}
	}
}

// An operator of an earlier release makes Synced False from every check that failed, as failedStep does, and a reason
// that it does not know is SyncFailed, which waits for a person and makes Ready False. That is why the agent says what it
// knows of the host in a field of its own (docs/adr/0058): among the checks it would turn a host that cannot be reached
// into SyncFailed.
func TestAReachabilityAmongTheChecksWouldMakeAnOperatorOfAnEarlierReleaseSayReadyFalse(t *testing.T) {
	asAStep := *reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut)
	checks := syncReport(bidirectional, commitOne, failedCheck(app.CheckPull, treebindv1alpha1.ReasonFetchFailed), asAStep).Checks

	_, reason, failed := failedStep(checks, bidirectional, nil)
	if !failed || reason != treebindv1alpha1.ReasonSyncFailed || WaitsForRepository(reason, bidirectional) {
		t.Errorf("a failed Reachability among the checks gives Synced %q; this test says why it is not one of them", reason)
	}
}

func TestAnEventTellsThatTheGitHostStoppedAndBeganAnswering(t *testing.T) {
	reachable := answered(awaiting(), reachReport(reachCheck(preflight.Passed, reach.ReasonReachable)))
	dropped := answered(reachable, reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut)))
	refused := answered(dropped, reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionRefused)))
	unsaid := answered(awaiting(), reachReport(nil))
	about := func(before, after []metav1.Condition) []string {
		return slices.DeleteFunc(summary(syncEventsOf(before, after)), func(event string) bool {
			return !strings.Contains(event, treebindv1alpha1.ConditionGitHostReachable)
		})
	}

	for name, c := range map[string]struct {
		before, after []metav1.Condition
		want          []string
	}{
		"the first report says it answers":      {before: awaiting(), after: reachable},
		"the first report says nothing":         {before: awaiting(), after: unsaid},
		"it stops answering":                    {before: reachable, after: dropped, want: []string{"Warning GitHostReachable ConnectionTimedOut"}},
		"it does not answer from the start":     {before: awaiting(), after: dropped, want: []string{"Warning GitHostReachable ConnectionTimedOut"}},
		"another cause":                         {before: dropped, after: refused, want: []string{"Warning GitHostReachable ConnectionRefused"}},
		"the same cause again":                  {before: dropped, after: answered(dropped, reachReport(reachCheck(preflight.Failed, reach.ReasonConnectionTimedOut)))},
		"it answers again":                      {before: dropped, after: answered(dropped, reachReport(reachCheck(preflight.Passed, reach.ReasonReachable))), want: []string{"Normal GitHostReachable Reachable"}},
		"the operator cannot tell any more":     {before: dropped, after: pollFrom(dropped, bidirectional, nil, yes)},
		"it answers after the operator lost it": {before: pollFrom(dropped, bidirectional, nil, yes), after: reachable},
	} {
		t.Run(name, func(t *testing.T) {
			if got := about(c.before, c.after); !slices.Equal(got, c.want) {
				t.Errorf("events = %q, want %q", got, c.want)
			}
		})
	}
}

// The metrics are what an alert is made of, and the poller says which conditions they hold.
func TestThePollerPutsGitHostReachableInTheMetrics(t *testing.T) {
	m, registry := newTestMetrics(t)
	treebind := metricsTreebind(testTreebindName, "one",
		condition(treebindv1alpha1.ConditionGitHostReachable, no, treebindv1alpha1.ReasonConnectionTimedOut, agreedAt))

	(&StatusPollerReconciler{Metrics: m}).report(treebind, nil, nil)

	want := conditionLabels(treebind, treebindv1alpha1.ConditionGitHostReachable, "False", treebindv1alpha1.ReasonConnectionTimedOut)
	if _, there := gathered(t, registry, metricCondition)[want]; !there {
		t.Errorf("no series %q in %v", want, gathered(t, registry, metricCondition))
	}
}

// The reasons of the probe are API: the agent spells them in package reach, and the operator writes them as the API
// spells them, one for each cause, and none of them is a reason that already means something else.
func TestTheReasonsOfTheProbeAreTheAPIsWithTheSameSpelling(t *testing.T) {
	for agent, api := range map[string]string{
		reach.ReasonReachable:          treebindv1alpha1.ReasonReachable,
		reach.ReasonHostNotResolved:    treebindv1alpha1.ReasonHostNotResolved,
		reach.ReasonConnectionRefused:  treebindv1alpha1.ReasonConnectionRefused,
		reach.ReasonNetworkUnreachable: treebindv1alpha1.ReasonNetworkUnreachable,
		reach.ReasonConnectionTimedOut: treebindv1alpha1.ReasonConnectionTimedOut,
	} {
		if agent != api {
			t.Errorf("the agent spells %q and the API %q", agent, api)
		}
	}
	causes := slices.Sorted(maps.Keys(unreachableSentences))
	want := []string{reach.ReasonConnectionRefused, reach.ReasonConnectionTimedOut, reach.ReasonHostNotResolved,
		reach.ReasonNetworkUnreachable}
	if !slices.Equal(causes, want) {
		t.Errorf("the operator knows the causes %v, want the probe's %v", causes, want)
	}
	taken := map[string]bool{
		// The volume did not answer, and the operator could not reach the agent.
		treebindv1alpha1.ReasonTimedOut: true, treebindv1alpha1.ReasonConnectionFailed: true,
	}
	for reason := range failedStepReasons {
		taken[reason] = true
	}
	for _, reason := range operatorReasons {
		taken[reason.spelling] = true
	}
	for _, reason := range append(want, reach.ReasonReachable) {
		if taken[reason] {
			t.Errorf("the reason %q of the probe already means something else", reason)
		}
	}
}
