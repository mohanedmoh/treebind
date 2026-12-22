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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/pace"
	"github.com/mohanedmoh/treebind/internal/agent/pull"
	"github.com/mohanedmoh/treebind/internal/agent/push"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
)

// floorFile is a file of the floor under the pull interval, as the operator gives it in the pod, with what it says.
func floorFile(t *testing.T, says string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), pace.Key)
	writeFloor(t, file, says)
	return file
}

func writeFloor(t *testing.T, file, says string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(says), 0o600); err != nil {
		t.Fatal(err)
	}
}

// floorPulls starts an agent that pulls on a clock that moves with its waits, with the floor file that says what it does, and
// gives the time on the clock of each of the first two pulls.
func floorPulls(t *testing.T, file string) (*running, *fakePuller, []time.Duration) {
	t.Helper()
	f := newFakePuller()
	clock := newTickWall()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, func(o *Options) {
		change(o)
		o.SyncClock = clock
		o.Config.PullFloorFile = file
	})
	f.awaitBegun(t)
	first := clock.seconds()
	f.answer(t, upToDate(testCommit))
	return r, f, []time.Duration{first, clock.seconds()}
}

func TestWaitsAtLeastTheFloorThatTheFileSaysBetweenTwoPulls(t *testing.T) {
	r, _, at := floorPulls(t, floorFile(t, "100s\n"))

	if got := at[1] - at[0]; got != 100*time.Second {
		t.Errorf("the second pull came %s after the first, want the floor of 100s and not the interval of %s", got, testInterval)
	}
	if got := r.report(t).PullFloorSeconds; got == nil || *got != 100 {
		t.Errorf("pullFloorSeconds = %v, want 100", got)
	}
}

func TestReportsTheFloorAsTheFileSaysItNow(t *testing.T) {
	file := floorFile(t, "0s")
	r, f, at := floorPulls(t, file)

	if got := at[1] - at[0]; got != testInterval {
		t.Errorf("the second pull came %s after the first with a floor of 0s, want the interval of %s", got, testInterval)
	}
	if got := r.report(t).PullFloorSeconds; got == nil || *got != 0 {
		t.Errorf("pullFloorSeconds = %v, want 0, which says that the agent reads a floor and has none", got)
	}

	// A floor that rises is in the report before the next pull, which the operator does not wait for.
	writeFloor(t, file, "300s")
	if got := r.report(t).PullFloorSeconds; got == nil || *got != 300 {
		t.Errorf("pullFloorSeconds = %v after the file said 300s, want 300", got)
	}
	f.answer(t, upToDate(testCommit))
}

func TestAnAgentWithNoFloorFileSettingSaysNothingOfAFloor(t *testing.T) {
	r, _, at := floorPulls(t, "")

	if got := at[1] - at[0]; got != testInterval {
		t.Errorf("the second pull came %s after the first, want the interval of %s", got, testInterval)
	}
	if got := r.report(t).PullFloorSeconds; got != nil {
		t.Errorf("pullFloorSeconds = %d, want no field for an agent that is given no floor", *got)
	}
	if code, body := r.get(t, "/status", "Bearer "+goodToken); code != 200 || strings.Contains(body, "pullFloorSeconds") {
		t.Errorf("the report is %d %s, want no pullFloorSeconds in it", code, body)
	}
}

// A push that did not work is tried again after the interval that the floor lengthens, so that the floor holds back the
// pushes of an agent too when the host does not answer (R-19).
func TestAPushThatFailedIsTriedAgainAfterTheFlooredInterval(t *testing.T) {
	w := newPushWorld()
	w.pusher.answer = func(n int) (push.Result, error) {
		if n == 1 {
			return push.Result{}, pushFailure(push.ReasonNonFastForward, "the repository refused it")
		}
		return pushed(1), nil
	}
	file := floorFile(t, "100s")
	start(t, w.with(func(o *Options) { o.Config.PullFloorFile = file }))
	w.scanner.awaitBegun(t)

	// The interval of the settings is 30s and the floor 100s, and the scans are 3s apart.
	w.next(t, scanAnswer{})
	for range 32 { // 96s more
		w.next(t, scanAnswer{})
	}
	if n := w.pusher.calls.Load(); n != 1 {
		t.Fatalf("the pusher was called %d times within 100s of a failed push, want 1", n)
	}
	for range 2 {
		w.next(t, scanAnswer{})
	}

	if n := w.pusher.calls.Load(); n != 2 {
		t.Errorf("the pusher was called %d times after the floored interval, want 2", n)
	}
}

// The wait of a push that failed is worked out from the floor as it is when the push is due, so that a floor that falls is not
// waited out, as for a pull.
func TestAFloorThatFallsShortensTheWaitForAPushThatFailed(t *testing.T) {
	w := newPushWorld()
	w.pusher.answer = func(n int) (push.Result, error) {
		if n == 1 {
			return push.Result{}, pushFailure(push.ReasonNonFastForward, "the repository refused it")
		}
		return pushed(1), nil
	}
	file := floorFile(t, "1h")
	start(t, w.with(func(o *Options) { o.Config.PullFloorFile = file }))
	w.scanner.awaitBegun(t)

	// The push of the first scan fails. The interval of the settings is 30s, and the scans are 3s apart.
	w.next(t, scanAnswer{})
	for range 5 {
		w.next(t, scanAnswer{})
	}
	if n := w.pusher.calls.Load(); n != 1 {
		t.Fatalf("the pusher was called %d times within the floor, want 1", n)
	}
	// With the floor gone, the wait is the interval of 30s from the failure, and no shorter.
	writeFloor(t, file, "0s")
	for range 3 {
		w.next(t, scanAnswer{})
	}
	if n := w.pusher.calls.Load(); n != 1 {
		t.Fatalf("the pusher was called %d times within the interval of the settings, want 1", n)
	}
	for range 3 {
		w.next(t, scanAnswer{})
	}

	if n := w.pusher.calls.Load(); n != 2 {
		t.Errorf("the pusher was called %d times after the floor fell and the interval passed, want 2", n)
	}
}

// A push that worked leaves no wait behind it, so that a floor that rises afterwards does not hold back the push of the next
// commit.
func TestAFloorThatRisesAfterAPushThatWorkedDoesNotHoldBackTheNextPush(t *testing.T) {
	w := newPushWorld()
	w.pusher.answer = func(n int) (push.Result, error) {
		if n == 1 {
			return push.Result{}, pushFailure(push.ReasonNonFastForward, "the repository refused it")
		}
		return pushed(1), nil
	}
	file := floorFile(t, "0s")
	start(t, w.with(func(o *Options) { o.Config.PullFloorFile = file }))
	w.scanner.awaitBegun(t)
	for w.pusher.calls.Load() < 2 {
		w.next(t, scanAnswer{})
	}

	writeFloor(t, file, "1h")
	w.settleNext(t, changed(fileOne, scan.Modified, 1))

	if n := w.pusher.calls.Load(); n != 3 {
		t.Errorf("the pusher was called %d times, want 3: the commit is pushed at once", n)
	}
}

// What a resolution made is pushed at the next scan: the wait of the push that failed ends with it, however long the floor
// would make it.
func TestAResolutionEndsTheWaitOfAFailedPushWhateverTheFloor(t *testing.T) {
	w := newPushWorld()
	w.pusher.answer = func(n int) (push.Result, error) {
		if n == 1 {
			return push.Result{}, pushFailure(push.ReasonPushFailed, "no route to host")
		}
		return pushed(1), nil
	}
	puller := &scriptedPuller{answer: func(int) (pull.Result, error) { return resolution(pull.FollowLocal), nil }}
	file := floorFile(t, "1h")
	start(t, w.with(func(o *Options) {
		o.NewPuller = func(pull.Options) (Puller, error) { return puller, nil }
		o.Config.PullFloorFile = file
	}))
	w.scanner.awaitBegun(t)
	for puller.calls.Load() < 1 {
		w.next(t, scanAnswer{})
	}
	if n := w.pusher.calls.Load(); n != 1 {
		t.Fatalf("the pusher was called %d times before the resolution, want once", n)
	}

	w.next(t, scanAnswer{})
	w.next(t, scanAnswer{})

	if n := w.pusher.calls.Load(); n != 2 {
		t.Errorf("the pusher was called %d times, want 2: what the resolution made is pushed at once", n)
	}
}
