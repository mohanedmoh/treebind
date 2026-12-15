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
	"math"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// leftOutReport is the report of a bidirectional agent that is in sync and says what it leaves out.
func leftOutReport(leftOut ...status.LeftOut) *status.Report {
	report := syncReport(bidirectional, commitOne)
	report.LeftOut = append([]status.LeftOut{}, leftOut...)
	return report
}

func leftOutCondition(t *testing.T, conditions []metav1.Condition) metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(conditions, treebindv1alpha1.ConditionFilesLeftOut)
	if condition == nil {
		t.Fatal("there is no FilesLeftOut condition")
	}
	return *condition
}

func TestFilesLeftOutSaysHowManyAndWhyAndNamesNoFile(t *testing.T) {
	unreadable := status.LeftOut{Reason: status.LeftOutUnreadable, Count: 2}
	blocked := status.LeftOut{Reason: status.LeftOutBlocked, Count: 1}
	database := status.LeftOut{Reason: status.LeftOutDatabaseInUse, Count: 1}
	secret := status.LeftOut{Reason: status.LeftOutSecret, Count: 3}
	for name, c := range map[string]struct {
		report  *status.Report
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		"the agent does not say": {
			report: syncReport(bidirectional, commitOne),
			status: metav1.ConditionUnknown, reason: treebindv1alpha1.ReasonSyncPending,
			message: "The sync agent has not said which changed files it leaves out since it started",
		},
		"nothing is left out": {
			report: leftOutReport(),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonNoFilesLeftOut,
			message: "No changed file is left out of the commits for a reason that the spec does not give",
		},
		"a database": {
			report: leftOutReport(database),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonDatabaseInUse,
			message: "1 changed file is not committed: 1 SQLite database that has been in use for minutes. " + readMoreSentence,
		},
		"every reason but a secret, the ones to act on first": {
			report: leftOutReport(database, blocked, unreadable),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonFileUnreadable,
			message: "4 changed files are not committed: 2 that the sync agent may not read, 1 that took the name of a " +
				"directory in which the repository holds a file that is not synced, 1 SQLite database that has been in " +
				"use for minutes. " + readMoreSentence,
		},
		"a secret first": {
			report: leftOutReport(database, secret, unreadable),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonSecretFound,
			message: "6 changed files are not committed: 3 that hold what looks like a secret, 2 that the sync agent may not " +
				"read, 1 SQLite database that has been in use for minutes. " + readMoreSentence,
		},
		"one file that is too large": {
			report: leftOutReport(status.LeftOut{Reason: status.LeftOutLarge, Count: 1}),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonFileTooLarge,
			message: "1 changed file is not committed: 1 that is larger than the limit of spec.commit.largeFiles. " + readMoreSentence,
		},
		"a secret first, then the files that are too large": {
			report: leftOutReport(database, status.LeftOut{Reason: status.LeftOutLarge, Count: 2}, secret, unreadable),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonSecretFound,
			message: "8 changed files are not committed: 3 that hold what looks like a secret, 2 that are larger than the limit of " +
				"spec.commit.largeFiles, 2 that the sync agent may not read, 1 SQLite database that has been in use for minutes. " +
				readMoreSentence,
		},
		"files that are too large before the ones that may not be read": {
			report: leftOutReport(unreadable, status.LeftOut{Reason: status.LeftOutLarge, Count: 2}),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonFileTooLarge,
			message: "4 changed files are not committed: 2 that are larger than the limit of spec.commit.largeFiles, 2 that the sync " +
				"agent may not read. " + readMoreSentence,
		},
		"a reason of another release": {
			report: leftOutReport(status.LeftOut{Reason: "<script>", Count: 3}),
			status: metav1.ConditionTrue, reason: treebindv1alpha1.ReasonOtherReason,
			message: "3 changed files are not committed: 3 for a reason that this release of the operator does not know. " +
				readMoreSentence,
		},
		"counts of nothing": {
			report: leftOutReport(status.LeftOut{Reason: status.LeftOutBlocked, Count: 0},
				status.LeftOut{Reason: status.LeftOutUnreadable, Count: -1}),
			status: metav1.ConditionFalse, reason: treebindv1alpha1.ReasonNoFilesLeftOut,
			message: "No changed file is left out of the commits for a reason that the spec does not give",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := leftOutCondition(t, answered(awaiting(), c.report))
			if got.Status != c.status || got.Reason != c.reason || got.Message != c.message {
				t.Errorf("condition = %s %s %q\nwant %s %s %q", got.Status, got.Reason, got.Message, c.status, c.reason, c.message)
			}
			if got.ObservedGeneration != syncGeneration {
				t.Errorf("observed generation = %d, want %d", got.ObservedGeneration, syncGeneration)
			}
		})
	}
}

func TestFilesLeftOutOfATreebindThatOnlyPullsAndOfAnAgentThatIsNotRead(t *testing.T) {
	pulls := leftOutCondition(t, pollFrom(awaiting(), pullOnly, syncReport(pullOnly, commitOne), no))
	if pulls.Status != metav1.ConditionFalse || pulls.Reason != treebindv1alpha1.ReasonNoFilesLeftOut ||
		!strings.Contains(pulls.Message, "only pulls") {
		t.Errorf("a pull Treebind: %s %s %q", pulls.Status, pulls.Reason, pulls.Message)
	}

	gone := leftOutCondition(t, pollFrom(awaiting(), bidirectional, nil, yes))
	if gone.Status != metav1.ConditionUnknown || gone.Reason != treebindv1alpha1.ReasonAgentUnreachable {
		t.Errorf("an agent that is not reached: %s %s", gone.Status, gone.Reason)
	}
}

func TestAWaitingTreebindHasTheFilesLeftOutCondition(t *testing.T) {
	got := leftOutCondition(t, awaiting())
	if got.Status != metav1.ConditionUnknown || got.Reason != treebindv1alpha1.ReasonAwaitingAgentReport {
		t.Errorf("condition = %s %s, want Unknown until the agent reports", got.Status, got.Reason)
	}
}

func TestAnEventTellsThatFilesBeganAndStoppedBeingLeftOut(t *testing.T) {
	nothing := answered(awaiting(), leftOutReport())
	left := answered(nothing, leftOutReport(status.LeftOut{Reason: status.LeftOutDatabaseInUse, Count: 1}))
	more := answered(left, leftOutReport(status.LeftOut{Reason: status.LeftOutDatabaseInUse, Count: 2}))
	about := func(before, after []metav1.Condition) []string {
		return slices.DeleteFunc(summary(syncEventsOf(before, after)), func(event string) bool {
			return !strings.Contains(event, treebindv1alpha1.ConditionFilesLeftOut)
		})
	}

	for name, c := range map[string]struct {
		before, after []metav1.Condition
		want          []string
	}{
		"the first report says nothing is left out": {before: awaiting(), after: nothing},
		"a file is left out":                        {before: nothing, after: left, want: []string{"Warning FilesLeftOut DatabaseInUse"}},
		"left out from the first report":            {before: awaiting(), after: left, want: []string{"Warning FilesLeftOut DatabaseInUse"}},
		"only the number changes":                   {before: left, after: more},
		"none is left out any more":                 {before: left, after: nothing, want: []string{"Normal FilesLeftOut NoFilesLeftOut"}},
		"the operator cannot tell":                  {before: left, after: pollFrom(left, bidirectional, nil, yes)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := about(c.before, c.after); !slices.Equal(got, c.want) {
				t.Errorf("events = %q, want %q", got, c.want)
			}
		})
	}
}

// The metrics are what an alert is made of, and the poller says which conditions they hold.
func TestThePollerPutsFilesLeftOutInTheMetrics(t *testing.T) {
	m, registry := newTestMetrics(t)
	treebind := metricsTreebind(testTreebindName, "one",
		condition(treebindv1alpha1.ConditionFilesLeftOut, yes, treebindv1alpha1.ReasonDatabaseInUse, agreedAt))

	(&StatusPollerReconciler{Metrics: m}).report(treebind, nil, nil)

	want := conditionLabels(treebind, treebindv1alpha1.ConditionFilesLeftOut, "True", treebindv1alpha1.ReasonDatabaseInUse)
	if _, there := gathered(t, registry, metricCondition)[want]; !there {
		t.Errorf("no series %q in %v", want, gathered(t, registry, metricCondition))
	}
}

// Counts that no agent can have would wrap around, and the status that held the condition would be refused.
func TestCountsTooLargeToAddStillMakeAConditionTheAPITakes(t *testing.T) {
	for name, entries := range map[string][]status.LeftOut{
		"unknown reasons":   {{Reason: "a", Count: math.MaxInt}, {Reason: "b", Count: math.MaxInt}},
		"known and unknown": {{Reason: status.LeftOutBlocked, Count: math.MaxInt}, {Reason: "b", Count: math.MaxInt}},
	} {
		t.Run(name, func(t *testing.T) {
			got := leftOutCondition(t, answered(awaiting(), leftOutReport(entries...)))
			if got.Status != metav1.ConditionTrue || got.Reason == "" || strings.Contains(got.Message, "-") {
				t.Errorf("condition = %s %q %q", got.Status, got.Reason, got.Message)
			}
		})
	}
}
