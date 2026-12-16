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
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// roomReport is the report of a bidirectional agent that is in sync and says what it measured of the claim: a volume of
// size 1000 bytes with free of them free, and none when free is negative.
func roomReport(size, free int64) *status.Report {
	report := syncReport(bidirectional, commitOne)
	if size >= 0 {
		report.Volume = &status.Volume{SizeBytes: size, FreeBytes: free, GitDirBytes: 7}
	}
	return report
}

func roomCondition(t *testing.T, conditions []metav1.Condition) metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(conditions, treebindv1alpha1.ConditionVolumeRoomLow)
	if condition == nil {
		t.Fatal("there is no VolumeRoomLow condition")
	}
	return *condition
}

// roomBefore is the conditions of a Treebind whose VolumeRoomLow already says the status, as the poll before it wrote it.
func roomBefore(value metav1.ConditionStatus, reason string) []metav1.Condition {
	before := awaiting()
	meta.SetStatusCondition(&before, metav1.Condition{
		Type: treebindv1alpha1.ConditionVolumeRoomLow, Status: value, Reason: reason, Message: "an older message", ObservedGeneration: syncGeneration,
	})
	return before
}

func TestVolumeRoomLowIsTrueBelowTenPercentFalseFromTwelveAndKeepsItsStatusBetween(t *testing.T) {
	low, enough := treebindv1alpha1.ReasonRoomLow, treebindv1alpha1.ReasonRoomEnough
	for name, c := range map[string]struct {
		before []metav1.Condition
		free   int64
		status metav1.ConditionStatus
		reason string
	}{
		"nothing before, 9.9% free":        {awaiting(), 99, yes, low},
		"nothing before, exactly 10% free": {awaiting(), 100, no, enough},
		"nothing before, 11.9% free":       {awaiting(), 119, no, enough},
		"nothing before, plenty":           {awaiting(), 500, no, enough},
		"nothing before, none free":        {awaiting(), 0, yes, low},
		"low before, 9.9% free":            {roomBefore(yes, low), 99, yes, low},
		"low before, 11.9% free":           {roomBefore(yes, low), 119, yes, low},
		"low before, exactly 12% free":     {roomBefore(yes, low), 120, no, enough},
		"low before, plenty":               {roomBefore(yes, low), 500, no, enough},
		"enough before, 10% free":          {roomBefore(no, enough), 100, no, enough},
		"enough before, 9.9% free":         {roomBefore(no, enough), 99, yes, low},
		"unknown before, 11% free":         {roomBefore(unknown, treebindv1alpha1.ReasonSyncPending), 110, no, enough},
	} {
		t.Run(name, func(t *testing.T) {
			got := roomCondition(t, answered(c.before, roomReport(1000, c.free)))

			if got.Status != c.status || got.Reason != c.reason {
				t.Errorf("condition = %s %s, want %s %s", got.Status, got.Reason, c.status, c.reason)
			}
			if got.ObservedGeneration != syncGeneration {
				t.Errorf("observed generation = %d, want %d", got.ObservedGeneration, syncGeneration)
			}
		})
	}
}

// The status is written when a condition changes, so the message must not change with the numbers.
func TestTheMessageOfVolumeRoomLowHasNoNumberThatDrifts(t *testing.T) {
	low5 := roomCondition(t, answered(awaiting(), roomReport(1000, 5)))
	low90 := roomCondition(t, answered(roomBefore(yes, treebindv1alpha1.ReasonRoomLow), roomReport(1000, 90)))
	enough := roomCondition(t, answered(awaiting(), roomReport(1000, 900)))
	enoughMore := roomCondition(t, answered(awaiting(), roomReport(5000, 4900)))

	if low5.Message != low90.Message || enough.Message != enoughMore.Message {
		t.Errorf("the messages drift with the numbers: %q / %q, %q / %q", low5.Message, low90.Message, enough.Message, enoughMore.Message)
	}
	if want := "The claim has little room left: less than 10% of it was free, and it is not 12% free again. The sync stops when 4 MiB are " +
		"left, and so may your application. Make the claim larger or free room on it. The sync agent measures again at every pull, and " +
		"the metrics have the numbers"; low5.Message != want {
		t.Errorf("message = %q, want %q", low5.Message, want)
	}
	if want := "The claim has 10% or more of its room free"; enough.Message != want {
		t.Errorf("message = %q, want %q", enough.Message, want)
	}
}

func TestVolumeRoomLowIsUnknownWhenTheAgentOrTheFileSystemSaysNoSize(t *testing.T) {
	const want = "The sync agent has not said how much room the claim has, or the file system of the claim does not say its size"
	for name, report := range map[string]*status.Report{
		"an agent that did not measure":           roomReport(-1, 0),
		"a file system that says no size":         roomReport(0, 0),
		"a negative size, which no agent says":    roomReport(-5, 0),
		"a free room larger than the size":        roomReport(1000, 5000),
		"a negative free room, which no one says": roomReport(1000, -1),
	} {
		t.Run(name, func(t *testing.T) {
			// A size that is below zero is made by hand: roomReport leaves the volume out for it.
			if name == "a negative size, which no agent says" {
				report.Volume = &status.Volume{SizeBytes: -5, FreeBytes: 0}
			}
			got := roomCondition(t, answered(roomBefore(yes, treebindv1alpha1.ReasonRoomLow), report))

			if got.Status != unknown || got.Reason != treebindv1alpha1.ReasonSyncPending || got.Message != want {
				t.Errorf("condition = %s %s %q, want Unknown SyncPending with the sentence", got.Status, got.Reason, got.Message)
			}
		})
	}
}

func TestVolumeRoomLowIsUnknownWhenTheReportIsNotReadOrNotOfTheSpec(t *testing.T) {
	low := roomBefore(yes, treebindv1alpha1.ReasonRoomLow)
	gone := roomCondition(t, pollFrom(low, bidirectional, roomReport(1000, 5), yes))
	if gone.Status != unknown || gone.Reason != treebindv1alpha1.ReasonAgentUnreachable {
		t.Errorf("an agent that is not reached: %s %s, want Unknown AgentUnreachable", gone.Status, gone.Reason)
	}

	outdated := roomReport(1000, 5)
	outdated.TemplateHash = strings.Repeat("0", len(hashOfSpec))
	old := roomCondition(t, answered(low, outdated))
	if old.Status != unknown || old.Reason != treebindv1alpha1.ReasonAgentOutdated {
		t.Errorf("a report of another template: %s %s, want Unknown AgentOutdated", old.Status, old.Reason)
	}

	// A poll that gets no report and is not unreachable yet changes nothing.
	kept := roomCondition(t, pollFrom(low, bidirectional, nil, unknown))
	if kept.Status != yes || kept.Reason != treebindv1alpha1.ReasonRoomLow {
		t.Errorf("a poll that says nothing: %s %s, want what the last report said", kept.Status, kept.Reason)
	}
}

func TestAWaitingTreebindHasTheVolumeRoomLowCondition(t *testing.T) {
	got := roomCondition(t, awaiting())
	if got.Status != unknown || got.Reason != treebindv1alpha1.ReasonAwaitingAgentReport {
		t.Errorf("condition = %s %s, want Unknown until the agent reports", got.Status, got.Reason)
	}
}

func TestTheRoomOfTheClaimChangesNeitherSyncedNorReady(t *testing.T) {
	for _, report := range []*status.Report{roomReport(-1, 0), roomReport(1000, 900), roomReport(1000, 5), roomReport(0, 0)} {
		got := answered(awaiting(), report)
		synced := meta.FindStatusCondition(got, treebindv1alpha1.ConditionSynced)
		if synced.Status != yes || synced.Reason != reasonInSync {
			t.Errorf("with %+v Synced is %s %s, want True InSync", report.Volume, synced.Status, synced.Reason)
		}
	}
}

func TestAnEventTellsThatTheClaimIsFillingAndThatItHasRoomAgain(t *testing.T) {
	enough := answered(awaiting(), roomReport(1000, 900))
	low := answered(enough, roomReport(1000, 50))
	still := answered(low, roomReport(1000, 40))
	between := answered(low, roomReport(1000, 110))
	back := answered(low, roomReport(1000, 130))
	unsaid := answered(awaiting(), roomReport(-1, 0))
	about := func(before, after []metav1.Condition) []string {
		return slices.DeleteFunc(summary(syncEventsOf(before, after)), func(event string) bool {
			return !strings.Contains(event, treebindv1alpha1.ConditionVolumeRoomLow)
		})
	}
	for name, c := range map[string]struct {
		before, after []metav1.Condition
		want          []string
	}{
		"the claim is enough from the start": {before: awaiting(), after: enough},
		"the claim has little room left":     {before: enough, after: low, want: []string{"Warning VolumeRoomLow RoomLow"}},
		"the claim is low from the start":    {before: awaiting(), after: low, want: []string{"Warning VolumeRoomLow RoomLow"}},
		"less room, still low":               {before: low, after: still},
		"between the lines, still low":       {before: low, after: between},
		"the claim has room again":           {before: low, after: back, want: []string{"Normal VolumeRoomLow RoomEnough"}},
		"the agent measured nothing":         {before: awaiting(), after: unsaid},
		"the operator cannot tell":           {before: low, after: pollFrom(low, bidirectional, nil, yes)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := about(c.before, c.after); !slices.Equal(got, c.want) {
				t.Errorf("events = %q, want %q", got, c.want)
			}
		})
	}
}

// What an alert is made of: the condition has a series, and the poller says that it does.
func TestThePollerPutsVolumeRoomLowInTheMetrics(t *testing.T) {
	m, registry := newTestMetrics(t)
	treebind := metricsTreebind(testTreebindName, "one",
		condition(treebindv1alpha1.ConditionVolumeRoomLow, yes, treebindv1alpha1.ReasonRoomLow, agreedAt))

	(&StatusPollerReconciler{Metrics: m}).report(treebind, nil, nil)

	want := conditionLabels(treebind, treebindv1alpha1.ConditionVolumeRoomLow, "True", treebindv1alpha1.ReasonRoomLow)
	if _, there := gathered(t, registry, metricCondition)[want]; !there {
		t.Errorf("no series %q in %v", want, gathered(t, registry, metricCondition))
	}
}

func TestTheVolumeGaugesSayWhatTheLastReportOfTheCurrentSpecSaid(t *testing.T) {
	m, registry := newTestMetrics(t)
	treebind := metricsTreebind(testTreebindName, "one")
	other := metricsTreebind("other", "two")
	own := treebindLabels(treebind)

	m.recordVolume(treebind, &status.Volume{SizeBytes: 1000, FreeBytes: 250, GitDirBytes: 40}, true)
	m.recordVolume(other, &status.Volume{SizeBytes: 5000, FreeBytes: 4000}, true)

	for family, want := range map[string]map[string]float64{
		metricVolumeSize:  {own: 1000, treebindLabels(other): 5000},
		metricVolumeFree:  {own: 250, treebindLabels(other): 4000},
		metricGitDirBytes: {own: 40},
	} {
		if got := gathered(t, registry, family); !maps.Equal(got, want) {
			t.Errorf("%s = %v, want %v: the Git directory of the other Treebind is not measured, so it has no series", family, got, want)
		}
	}

	// The next report replaces them, and a poll that says nothing leaves them.
	m.recordVolume(treebind, &status.Volume{SizeBytes: 1000, FreeBytes: 100, GitDirBytes: 45}, true)
	m.recordVolume(treebind, nil, false)
	if got := gathered(t, registry, metricVolumeFree)[own]; got != 100 {
		t.Errorf("free = %v, want 100 from the last report that was read", got)
	}

	// A poll that says that the sync is Unknown, as one of an agent that cannot be reached, takes them away: they would say what
	// the claim was and not what it is. The other Treebind keeps its own.
	m.recordVolume(treebind, nil, true)
	for _, family := range []string{metricVolumeSize, metricVolumeFree, metricGitDirBytes} {
		if _, there := gathered(t, registry, family)[own]; there {
			t.Errorf("%s still has a series for the Treebind whose agent is not known", family)
		}
	}
	if _, there := gathered(t, registry, metricVolumeSize)[treebindLabels(other)]; !there {
		t.Error("the other Treebind lost its series")
	}

	// A Treebind that is gone has none.
	m.forget(types.NamespacedName{Namespace: other.Namespace, Name: other.Name})
	if got := gathered(t, registry, metricVolumeSize); len(got) != 0 {
		t.Errorf("series %v of a Treebind that is gone", got)
	}
}

func TestAVolumeThatTheReportDoesNotHoldHasNoGaugeAndAnOlderAgentHasNone(t *testing.T) {
	m, registry := newTestMetrics(t)
	treebind := metricsTreebind(testTreebindName, "one")

	m.recordVolume(treebind, &status.Volume{SizeBytes: 1000, FreeBytes: 250}, true)
	m.recordVolume(treebind, nil, true)

	if got := gathered(t, registry, metricVolumeSize); len(got) != 0 {
		t.Errorf("series %v for a report with no volume", got)
	}
}

// The message of True has to be true in the band between the lines too, where the condition keeps what it said: the claim
// is not below 10% there, and it is not 12% free either.
func TestTheMessageOfRoomLowIsTrueInTheBandBetweenTheLines(t *testing.T) {
	inBand := roomCondition(t, answered(roomBefore(yes, treebindv1alpha1.ReasonRoomLow), roomReport(1000, 115)))

	if inBand.Status != yes || strings.Contains(inBand.Message, "Less than 10% of the claim is free") {
		t.Errorf("at 11.5%% free after True: %s %q, want True and a message that does not say that it is below 10%%", inBand.Status, inBand.Message)
	}
}

// A volume that says numbers that no file system gives has no gauge either: the condition says Unknown for them, and a gauge that
// says a size would say what the condition does not.
func TestAVolumeThatNoFileSystemGivesHasNoGauge(t *testing.T) {
	for name, volume := range map[string]*status.Volume{
		"more free than the size": {SizeBytes: 1000, FreeBytes: 5000, GitDirBytes: 7},
		"a negative free room":    {SizeBytes: 1000, FreeBytes: -1, GitDirBytes: 7},
		"a negative size":         {SizeBytes: -5, FreeBytes: 0},
		"a size of zero":          {SizeBytes: 0, FreeBytes: 0},
	} {
		t.Run(name, func(t *testing.T) {
			m, registry := newTestMetrics(t)
			treebind := metricsTreebind(testTreebindName, "one")
			m.recordVolume(treebind, &status.Volume{SizeBytes: 1000, FreeBytes: 100, GitDirBytes: 7}, true)

			m.recordVolume(treebind, volume, true)

			for _, family := range []string{metricVolumeSize, metricVolumeFree, metricGitDirBytes} {
				if got := gathered(t, registry, family); len(got) != 0 {
					t.Errorf("%s has %v for %+v, want no series", family, got, volume)
				}
			}
		})
	}
}

// Which polls say something of the claim: the ones of an agent that is not known say that it is not, and a poll that says
// nothing says nothing.
func TestWhichPollsSaySomethingOfTheClaim(t *testing.T) {
	treebind := syncTreebind(bidirectional, treebindv1alpha1.TreebindStatus{})
	report := roomReport(1000, 500)
	outdated := roomReport(1000, 500)
	outdated.TemplateHash = strings.Repeat("0", len(hashOfSpec))
	for name, c := range map[string]struct {
		report      *status.Report
		unreachable metav1.ConditionStatus
		unreadFor   time.Duration
		said        bool
		volume      bool
	}{
		"a report of the current spec":                {report, no, 0, true, true},
		"a report of the current spec with no volume": {roomReport(-1, 0), no, 0, true, false},
		"a report of another template":                {outdated, no, 0, true, false},
		"an agent that cannot be reached":             {report, yes, 0, true, false},
		"polls that got no report for long":           {nil, unknown, statusUnreachableAfter, true, false},
		"a poll that is not known yet":                {report, unknown, 0, false, false},
		"a poll that got no report":                   {nil, no, 0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := syncStatusOf(treebind, c.report, c.unreachable, c.unreadFor, hashOfSpec)

			if got.volumeSaid != c.said || (got.volume != nil) != c.volume {
				t.Errorf("volumeSaid = %t and volume %v, want %t and a volume %t", got.volumeSaid, got.volume, c.said, c.volume)
			}
		})
	}
}
