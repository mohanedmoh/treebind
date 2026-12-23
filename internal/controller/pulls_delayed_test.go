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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/status"
)

// PullsDelayed is True when the floor that the agent holds is above the interval of the Treebind, and says both, False when
// it is not, and Unknown for an agent that says no floor.
func TestPullsDelayedSaysWhetherTheBudgetRaisesTheInterval(t *testing.T) {
	const interval = 30 * time.Second
	for name, test := range map[string]struct {
		floor   *int64
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		"no floor said":   {nil, metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, floorUnsaidMessage},
		"a floor of zero": {new(int64(0)), metav1.ConditionFalse, treebindv1alpha1.ReasonWithinBudget, withinBudgetMessage},
		"a floor below the interval": {new(int64(10)), metav1.ConditionFalse, treebindv1alpha1.ReasonWithinBudget,
			withinBudgetMessage},
		"a floor at the interval": {new(int64(30)), metav1.ConditionFalse, treebindv1alpha1.ReasonWithinBudget,
			withinBudgetMessage},
		"a floor above it": {new(int64(100)), metav1.ConditionTrue, treebindv1alpha1.ReasonGitHostBudget,
			"The sync agent pulls every 1m40s and not every 30s, to stay within the budget of polls for the Git host"},
		"a floor longer than a day": {new(int64(math.MaxInt64)), metav1.ConditionTrue, treebindv1alpha1.ReasonGitHostBudget,
			"The sync agent pulls every 24h0m0s and not every 30s, to stay within the budget of polls for the Git host"},
	} {
		got := pullsDelayedConditionOf(&status.Report{PullFloorSeconds: test.floor}, interval, 7)
		want := metav1.Condition{Type: treebindv1alpha1.ConditionPullsDelayed, Status: test.status, Reason: test.reason,
			Message: test.message, ObservedGeneration: 7}
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}

// What a poll says of the interval that the agent pulls at: the longer of spec.sync.interval and the floor that the report
// says, and none for a report that says no floor, or while the sync is not known.
func TestThePollSaysTheIntervalThatTheAgentPullsAt(t *testing.T) {
	treebind := syncTreebind(bidirectional, treebindv1alpha1.TreebindStatus{})
	treebind.Spec.Sync.Interval = &metav1.Duration{Duration: 30 * time.Second}
	report := func(floor *int64) *status.Report {
		report := syncReport(bidirectional, commitOne)
		report.PullFloorSeconds = floor
		return report
	}
	for name, test := range map[string]struct {
		report      *status.Report
		unreachable metav1.ConditionStatus
		want        time.Duration
		said        bool
	}{
		"a floor above the interval": {report(new(int64(100))), no, 100 * time.Second, true},
		"a floor below it":           {report(new(int64(10))), no, 30 * time.Second, true},
		"a floor of zero":            {report(new(int64(0))), no, 30 * time.Second, true},
		"no floor said":              {report(nil), no, 0, true},
		"an agent not reached":       {report(new(int64(100))), yes, 0, true},
		"a poll that says nothing":   {nil, no, 0, false},
	} {
		got := syncStatusOf(treebind, test.report, test.unreachable, 0, hashOfSpec)
		if got.effectiveInterval != test.want || got.said != test.said {
			t.Errorf("%s: an interval of %v, said %t, want %v and %t", name, got.effectiveInterval, got.said, test.want, test.said)
		}
	}
}

// While the operator cannot tell, it says Unknown of PullsDelayed for the same reason as of Synced.
func TestPullsDelayedIsUnknownWithSynced(t *testing.T) {
	polled := unknownSyncStatus(testTreebindWithGeneration(3), treebindv1alpha1.ReasonAgentOutdated, agentOutdatedMessage)
	got := polled.pullsDelayed
	if got == nil || got.Type != treebindv1alpha1.ConditionPullsDelayed || got.Status != metav1.ConditionUnknown ||
		got.Reason != treebindv1alpha1.ReasonAgentOutdated || got.ObservedGeneration != 3 {
		t.Errorf("PullsDelayed is %+v, want Unknown AgentOutdated of generation 3", got)
	}
}

// That the pulls are delayed, and that they are not any more, are events. That they never were is none.
func TestAChangeOfPullsDelayedIsAnEventWhenTheDelayBeginsOrEnds(t *testing.T) {
	condition := func(state metav1.ConditionStatus, reason string) []metav1.Condition {
		return []metav1.Condition{{Type: treebindv1alpha1.ConditionPullsDelayed, Status: state, Reason: reason, Message: "m"}}
	}
	delayed := condition(metav1.ConditionTrue, treebindv1alpha1.ReasonGitHostBudget)
	within := condition(metav1.ConditionFalse, treebindv1alpha1.ReasonWithinBudget)
	unknown := condition(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending)
	for name, test := range map[string]struct {
		before, after []metav1.Condition
		event         bool
	}{
		"it begins":                    {within, delayed, true},
		"it begins with nothing known": {nil, delayed, true},
		"it ends":                      {delayed, within, true},
		"the first answer is within":   {unknown, within, false},
		"nothing was known":            {nil, within, false},
		"it cannot be told any more":   {delayed, unknown, false},
	} {
		events := syncEventsOf(test.before, test.after)
		if got := len(events) == 1; got != test.event || len(events) > 1 {
			t.Errorf("%s: %d events, want one: %v", name, len(events), test.event)
			continue
		}
		if test.event && (events[0].eventType != corev1.EventTypeNormal || events[0].condition != treebindv1alpha1.ConditionPullsDelayed) {
			t.Errorf("%s: the event is %+v, want a Normal one of PullsDelayed", name, events[0])
		}
	}
}
