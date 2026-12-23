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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/notify"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/status"
)

// What the agent wrote of a call, and what the application answered, which no condition may hold.
const (
	agentsText = "10.0.0.7 answered with 500 Internal Server Error"
	answerText = "Traceback (most recent call last)"
)

// hookSaid is the field of the report of the call after a pull.
func hookSaid(outcome preflight.Outcome, reason string) *status.Hook {
	return &status.Hook{
		Check:  status.Check{Name: status.CheckHook, Outcome: string(outcome), Reason: reason, Message: agentsText},
		Answer: answerText,
	}
}

func hookedTreebind() *treebindv1alpha1.Treebind {
	treebind := syncTreebind(bidirectional, treebindv1alpha1.TreebindStatus{})
	treebind.Spec.Hooks = &treebindv1alpha1.HooksSpec{PostPull: postPull()}
	return treebind
}

func TestHookFailedSaysHowTheCallWent(t *testing.T) {
	for name, test := range map[string]struct {
		said     *status.Hook
		status   metav1.ConditionStatus
		reason   string
		sentence string
	}{
		"the agent has not come to it": {nil, metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, hookUnsaidMessage},
		// The agent says so too when it has made no call, as after a start with nothing owed, so the sentence claims none.
		"it went well": {hookSaid(preflight.Passed, notify.ReasonSucceeded), metav1.ConditionFalse, treebindv1alpha1.ReasonHookSucceeded,
			"No pull that changed files is waiting to be told to the application of spec.hooks.postPull"},
		"it went well for an agent of another release": {hookSaid(preflight.Passed, "Told"), metav1.ConditionFalse,
			treebindv1alpha1.ReasonHookSucceeded, hookSucceededMessage},
		"no connection": {hookSaid(preflight.Failed, notify.ReasonUnreachable), metav1.ConditionTrue, treebindv1alpha1.ReasonHookUnreachable,
			"The Service of spec.hooks.postPull cannot be reached"},
		"no answer in time": {hookSaid(preflight.Failed, notify.ReasonTimedOut), metav1.ConditionTrue, treebindv1alpha1.ReasonHookTimedOut,
			"did not answer within spec.hooks.postPull.timeout"},
		"no credential": {hookSaid(preflight.Failed, notify.ReasonUnauthorized), metav1.ConditionTrue, treebindv1alpha1.ReasonHookUnauthorized,
			"The application answered 401 or 403, or the Secret of spec.hooks.postPull.auth is not there"},
		"another answer": {hookSaid(preflight.Failed, notify.ReasonRefused), metav1.ConditionTrue, treebindv1alpha1.ReasonHookRefused,
			"with a status that is not 2xx"},
		"the agent could not make it": {hookSaid(preflight.Failed, notify.ReasonNotRun), metav1.ConditionTrue, treebindv1alpha1.ReasonHookNotRun,
			"The sync agent could not make the call"},
		"a cause of another release": {hookSaid(preflight.Failed, "HookTeapot"), metav1.ConditionTrue, treebindv1alpha1.ReasonOtherReason,
			"for a cause that this release of the operator does not know"},
		"an outcome of another release": {hookSaid("Resting", notify.ReasonRefused), metav1.ConditionUnknown,
			treebindv1alpha1.ReasonSyncPending, hookUnsaidMessage},
	} {
		got := hookFailedConditionOf(&status.Report{Hook: test.said}, 7)
		if got.Type != treebindv1alpha1.ConditionHookFailed || got.Status != test.status || got.Reason != test.reason || got.ObservedGeneration != 7 {
			t.Errorf("%s: %+v, want %s %s of generation 7", name, got, test.status, test.reason)
		}
		if !strings.Contains(got.Message, test.sentence) {
			t.Errorf("%s: the message is %q, want it to say %q", name, got.Message, test.sentence)
		}
		// Everyone who can read the Treebind reads its conditions, and the agent and the application wrote these.
		if strings.Contains(got.Message, agentsText) || strings.Contains(got.Message, answerText) {
			t.Errorf("%s: the message is %q, want nothing that the agent or the application wrote", name, got.Message)
		}
		if failed := test.status == metav1.ConditionTrue; failed != strings.Contains(got.Message, hookRetrySentence) {
			t.Errorf("%s: the message is %q, want it to say that the call is made again: %t", name, got.Message, failed)
		}
		if failed := test.status == metav1.ConditionTrue; failed != strings.Contains(got.Message, readMoreSentence) {
			t.Errorf("%s: the message is %q, want it to name the log: %t", name, got.Message, failed)
		}
	}
}

// The agent spells the reasons where it makes the call, and the API where people match on them.
func TestTheReasonsOfTheCallAreTheOnesOfTheAPI(t *testing.T) {
	want := map[string]string{
		notify.ReasonSucceeded:    treebindv1alpha1.ReasonHookSucceeded,
		notify.ReasonUnreachable:  treebindv1alpha1.ReasonHookUnreachable,
		notify.ReasonTimedOut:     treebindv1alpha1.ReasonHookTimedOut,
		notify.ReasonUnauthorized: treebindv1alpha1.ReasonHookUnauthorized,
		notify.ReasonRefused:      treebindv1alpha1.ReasonHookRefused,
		notify.ReasonNotRun:       treebindv1alpha1.ReasonHookNotRun,
	}
	for agents, apis := range want {
		if agents != apis {
			t.Errorf("the agent says %q and the API %q", agents, apis)
		}
	}
	delete(want, notify.ReasonSucceeded)
	if got := slices.Sorted(maps.Keys(hookFailedSentences)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Errorf("there is a sentence for %q, want one for each of %q", got, slices.Sorted(maps.Keys(want)))
	}
}

// Only a Treebind that asks for the call has the condition, and it is as unknown as Synced is.
func TestOnlyATreebindWithACallHasHookFailed(t *testing.T) {
	report := syncReport(bidirectional, commitOne)
	report.Hook = hookSaid(preflight.Failed, notify.ReasonRefused)
	of := func(treebind *treebindv1alpha1.Treebind, report *status.Report, unreachable metav1.ConditionStatus) *metav1.Condition {
		polled := syncStatusOf(treebind, report, unreachable, 0, hashOfSpec)
		polled.apply(&treebind.Status)
		return meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionHookFailed)
	}
	none := treebindv1alpha1.TreebindStatus{}
	if got := of(syncTreebind(bidirectional, none), report, no); got != nil {
		t.Errorf("a Treebind with no call has %+v", got)
	}
	if got := of(syncTreebind(bidirectional, none), report, yes); got != nil {
		t.Errorf("a Treebind with no call whose agent cannot be reached has %+v", got)
	}
	if got := of(hookedTreebind(), report, no); got == nil || got.Status != metav1.ConditionTrue || got.ObservedGeneration != syncGeneration {
		t.Errorf("HookFailed = %+v, want True of generation %d", got, syncGeneration)
	}
	if got := of(hookedTreebind(), report, yes); got == nil || got.Status != metav1.ConditionUnknown ||
		got.Reason != treebindv1alpha1.ReasonAgentUnreachable {
		t.Errorf("HookFailed = %+v, want Unknown AgentUnreachable", got)
	}
	outdated := *report
	outdated.TemplateHash = hashOfBefore
	if got := of(hookedTreebind(), &outdated, no); got == nil || got.Status != metav1.ConditionUnknown ||
		got.Reason != treebindv1alpha1.ReasonAgentOutdated {
		t.Errorf("HookFailed = %+v, want Unknown AgentOutdated", got)
	}
}

// The files are in step whatever the application says of them.
func TestACallThatFailedLeavesSynced(t *testing.T) {
	report := syncReport(bidirectional, commitOne)
	report.Hook = hookSaid(preflight.Failed, notify.ReasonRefused)
	if got := syncStatusOf(hookedTreebind(), report, no, 0, hashOfSpec).synced; got == nil ||
		got.Status != metav1.ConditionTrue || got.Reason != treebindv1alpha1.ReasonInSync {
		t.Errorf("Synced = %+v, want True InSync", got)
	}
}

// The reconcile adds the condition with the call and takes it away with it, and leaves what the poller wrote.
func TestTheReconcileKeepsHookFailedForACallOnly(t *testing.T) {
	treebind := hookedTreebind()
	if !addAwaitingReportConditions(treebind) || dropHookFailed(treebind) {
		t.Error("the condition was not added, or was dropped, for a Treebind with a call")
	}
	find := func() *metav1.Condition {
		return meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionHookFailed)
	}
	if got := find(); got == nil || got.Status != metav1.ConditionUnknown || got.Reason != treebindv1alpha1.ReasonAwaitingAgentReport {
		t.Errorf("HookFailed = %+v, want Unknown AwaitingAgentReport", got)
	}

	treebind.Spec.Hooks = &treebindv1alpha1.HooksSpec{}
	if !dropHookFailed(treebind) || find() != nil {
		t.Errorf("HookFailed = %+v without a call, want none", find())
	}
	if dropHookFailed(treebind) || addAwaitingReportConditions(treebind) || find() != nil {
		t.Errorf("HookFailed = %+v at the next pass, want none, and no change", find())
	}
}

// That the call fails, or fails for another cause, and that it works again, are events. That it never failed is none.
func TestAChangeOfHookFailedIsAnEventWhenTheCallsFailOrWorkAgain(t *testing.T) {
	condition := func(state metav1.ConditionStatus, reason string) []metav1.Condition {
		return []metav1.Condition{{Type: treebindv1alpha1.ConditionHookFailed, Status: state, Reason: reason, Message: "m"}}
	}
	refused := condition(metav1.ConditionTrue, treebindv1alpha1.ReasonHookRefused)
	timedOut := condition(metav1.ConditionTrue, treebindv1alpha1.ReasonHookTimedOut)
	succeeded := condition(metav1.ConditionFalse, treebindv1alpha1.ReasonHookSucceeded)
	unknown := condition(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending)
	for name, test := range map[string]struct {
		before, after []metav1.Condition
		want          string
	}{
		"it begins":                    {succeeded, refused, corev1.EventTypeWarning},
		"it begins with nothing known": {unknown, refused, corev1.EventTypeWarning},
		"it has another cause":         {refused, timedOut, corev1.EventTypeWarning},
		"it ends":                      {refused, succeeded, corev1.EventTypeNormal},
		"the first call works":         {unknown, succeeded, ""},
		"it cannot be told any more":   {refused, unknown, ""},
		"it stays":                     {refused, refused, ""},
	} {
		events := syncEventsOf(test.before, test.after)
		switch {
		case test.want == "" && len(events) == 0:
		case len(events) != 1 || events[0].eventType != test.want || events[0].condition != treebindv1alpha1.ConditionHookFailed:
			t.Errorf("%s: the events are %+v, want one of the type %q", name, events, test.want)
		}
	}
}
