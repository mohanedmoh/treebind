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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// Synced says a step that failed with a reason that waits for the repository only once the step has failed with it for four
// sync intervals, from the since of its check to the time of the report, both by the agent's clock (docs/adr/0090). A reason
// that waits for a person is said at once, and so is a failure whose since is not there or cannot be measured.
func TestSyncedHoldsAFailureThatPutsItselfRightForFourIntervals(t *testing.T) {
	reportAt := syncReport(bidirectional, commitOne).Time
	failingFor := func(check status.Check, length time.Duration) status.Check {
		check.Since = reportAt.Add(-length)
		return check
	}
	interval := func(length time.Duration) *metav1.Duration { return &metav1.Duration{Duration: length} }

	nonFastForward := failedCheck(app.CheckPush, reasonNonFastForward)
	fetchFailed := failedCheck(app.CheckPull, reasonFetchFailed)
	inSync := &wantCondition{status: yes, reason: reasonInSync, message: "No step of the sync failed. " + msgAgreedOne}
	nonFastForwardSaid := falseCondition(reasonNonFastForward, "The last push failed: the repository has commits on the branch "+
		"that the volume lacks, so the push is not a fast-forward. "+msgRetries+". "+msgAgreedOne+". "+msgReadMore)
	fetchFailedSaid := falseCondition(reasonFetchFailed, "The last pull failed: the repository could not be asked: the host "+
		"cannot be reached, its host key is not trusted, or the repository does not exist. "+msgRetries+". "+msgAgreedOne+". "+
		msgReadMore)
	blockedConflict := &wantCondition{status: yes, reason: reasonBlocked}

	tests := []struct {
		name      string
		direction treebindv1alpha1.SyncDirection
		// interval is spec.sync.interval, which the CRD defaults to 30 seconds when it is nil.
		interval *metav1.Duration
		// agreed is the commit of the lastSynced of the report, and none when it is empty.
		agreed string
		checks []status.Check
		// noTime takes the time of the report away.
		noTime bool
		// floor is the pullFloorSeconds of the report, which is left out when nil.
		floor  *int64
		synced *wantCondition
		// conflict is compared when it is set.
		conflict *wantCondition
	}{
		{
			name:      "a NonFastForward that began less than four intervals before the report",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(nonFastForward, 2*time.Minute-time.Second)},
			synced: inSync,
		},
		{
			name:      "a NonFastForward that began four intervals before the report",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(nonFastForward, 2*time.Minute)},
			synced: nonFastForwardSaid,
		},
		{
			name:      "a NonFastForward that began an hour before the report",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(nonFastForward, time.Hour)},
			synced: nonFastForwardSaid,
		},
		{
			name:      "a NonFastForward with no since, as from an agent of an earlier release",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{nonFastForward},
			synced: nonFastForwardSaid,
		},
		{
			name:      "a since after the time of the report, as when the clock of the agent was set back",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(nonFastForward, -time.Second)},
			synced: nonFastForwardSaid,
		},
		{
			name:      "a report with no time",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(nonFastForward, time.Second)},
			noTime: true,
			synced: nonFastForwardSaid,
		},
		{
			name:      "a PushRejected that began a second before the report, which waits for a person",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{failingFor(failedCheck(app.CheckPush, reasonPushRejected), time.Second)},
			synced: falseCondition(reasonPushRejected, "The last push failed: the repository refused the push, as for a "+
				"protected branch, a hook or a rule. "+msgAgreedOne+". "+msgReadMore),
		},
		{
			name:      "a Diverged of a Treebind that only pulls that began a second before the report",
			direction: pullOnly, agreed: commitOne,
			checks: []status.Check{failingFor(failedCheck(app.CheckPull, treebindv1alpha1.ReasonDiverged), time.Second)},
			synced: falseCondition(treebindv1alpha1.ReasonDiverged, ""),
		},
		{
			name:      "a Blocked of a Treebind that only pulls that began a second before the report, which waits for a person there",
			direction: pullOnly, agreed: commitOne,
			checks: []status.Check{failingFor(failedCheck(app.CheckPull, reasonBlocked), time.Second)},
			synced: falseCondition(reasonBlocked, ""),
		},
		{
			name:      "a FetchFailed of a Treebind that only pulls that began a second before the report",
			direction: pullOnly, agreed: commitOne,
			checks: []status.Check{failingFor(fetchFailed, time.Second)},
			synced: inSync,
		},
		{
			name:      "a Blocked of a Treebind that syncs in both directions leaves the Conflict that the agent says",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{
				failingFor(failedCheck(app.CheckPull, reasonBlocked), time.Second),
				failingFor(failedCheck(app.CheckConflict, reasonBlocked), time.Second),
			},
			synced: inSync, conflict: blockedConflict,
		},
		{
			name:      "an interval of 30 seconds holds a failure of a minute and 59 seconds",
			direction: bidirectional, interval: interval(30 * time.Second), agreed: commitOne,
			checks: []status.Check{failingFor(fetchFailed, 2*time.Minute-time.Second)},
			synced: inSync,
		},
		{
			name:      "an interval of 30 seconds says a failure of 2 minutes",
			direction: bidirectional, interval: interval(30 * time.Second), agreed: commitOne,
			checks: []status.Check{failingFor(fetchFailed, 2*time.Minute)},
			synced: fetchFailedSaid,
		},
		{
			name:      "an interval of a minute holds a failure of 3 minutes and 59 seconds",
			direction: bidirectional, interval: interval(time.Minute), agreed: commitOne,
			checks: []status.Check{failingFor(fetchFailed, 4*time.Minute-time.Second)},
			synced: inSync,
		},
		{
			name:      "an interval of a minute says a failure of 4 minutes",
			direction: bidirectional, interval: interval(time.Minute), agreed: commitOne,
			checks: []status.Check{failingFor(fetchFailed, 4*time.Minute)},
			synced: fetchFailedSaid,
		},
		{
			name:      "a floor above the interval lengthens the grace: four of the floor are held",
			direction: bidirectional, agreed: commitOne, floor: new(int64(100)),
			checks: []status.Check{failingFor(fetchFailed, 400*time.Second-time.Second)},
			synced: inSync,
		},
		{
			name:      "and said when the floored interval has passed four times",
			direction: bidirectional, agreed: commitOne, floor: new(int64(100)),
			checks: []status.Check{failingFor(fetchFailed, 400*time.Second)},
			synced: fetchFailedSaid,
		},
		{
			name:      "a floor below the interval, or none, changes nothing",
			direction: bidirectional, agreed: commitOne, floor: new(int64(10)),
			checks: []status.Check{failingFor(fetchFailed, 2*time.Minute)},
			synced: fetchFailedSaid,
		},
		{
			name:      "a floor below zero is not one",
			direction: bidirectional, agreed: commitOne, floor: new(int64(-100)),
			checks: []status.Check{failingFor(fetchFailed, 2*time.Minute)},
			synced: fetchFailedSaid,
		},
		{
			name:      "a floor longer than a day, which no operator gives, counts as a day",
			direction: bidirectional, agreed: commitOne, floor: new(int64(math.MaxInt64)),
			checks: []status.Check{failingFor(fetchFailed, 4*24*time.Hour)},
			synced: fetchFailedSaid,
		},
		{
			name:      "and a failure a second short of four such days is held",
			direction: bidirectional, agreed: commitOne, floor: new(int64(math.MaxInt64)),
			checks: []status.Check{failingFor(fetchFailed, 4*24*time.Hour-time.Second)},
			synced: inSync,
		},
		{
			name:      "of two failures the one that has lasted four intervals, though it is not the first",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{
				failingFor(fetchFailed, 10*time.Second),
				failingFor(failedCheck(app.CheckPush, reasonPushFailed), 3*time.Minute),
			},
			synced: falseCondition(reasonPushFailed, ""),
		},
		{
			name:      "two failures that have both lasted less than four intervals",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{
				failingFor(fetchFailed, 10*time.Second),
				failingFor(failedCheck(app.CheckPush, reasonPushFailed), time.Minute),
			},
			synced: inSync,
		},
		{
			name:      "a failure that is held while the commits wait in a pull request",
			direction: bidirectional, agreed: commitOne,
			checks: []status.Check{openPullRequest(), failingFor(fetchFailed, 10*time.Second)},
			synced: &wantCondition{status: yes, reason: treebindv1alpha1.ReasonPullRequestOpen},
		},
		{
			name:      "a failure before the agent has seen the two agree since it started, which no True holds",
			direction: bidirectional,
			checks:    []status.Check{failingFor(fetchFailed, 10*time.Second)},
			synced:    fetchFailedSaid,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			treebind := syncTreebind(tc.direction, agreedStatus(commitOne))
			treebind.Spec.Sync.Interval = tc.interval
			report := syncReport(tc.direction, tc.agreed, tc.checks...)
			if tc.noTime {
				report.Time = time.Time{}
			}
			report.PullFloorSeconds = tc.floor

			got := syncStatusOf(treebind, report, no, 0, hashOfSpec)

			expectCondition(t, treebindv1alpha1.ConditionSynced, got.synced, tc.synced)
			if tc.conflict != nil {
				expectCondition(t, treebindv1alpha1.ConditionConflict, got.conflict, tc.conflict)
			}
		})
	}
}

// The CRD takes an interval too long to be multiplied by four, and its grace is the longest there is, and not one that wrapped
// round to a failure said at once.
func TestTheGraceIsFourIntervalsAndAnIntervalTooLongForItHasTheLongest(t *testing.T) {
	for interval, want := range map[time.Duration]time.Duration{
		30 * time.Second:  2 * time.Minute,
		time.Minute:       4 * time.Minute,
		math.MaxInt64 / 3: math.MaxInt64,
		math.MaxInt64 / 4: math.MaxInt64 / 4 * 4,
		time.Second:       4 * time.Second,
	} {
		if got := healGrace(interval); got != want {
			t.Errorf("healGrace(%s) = %s, want %s", interval, got, want)
		}
	}
}
