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
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// measured is a probe of a volume that keeps case and the executable bit, with the events that the test says.
func measured(own preflight.Answer, others preflight.Coverage) preflight.Probe {
	return preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OwnEvents: own, OtherClientsEvents: others}
}

// pass lets the time on the clock pass, as a scan that takes it does.
func (c *tickWall) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// scanTaking answers the scan that waits with one that took so long, and returns how long after its end the next began.
func (w *world) scanTaking(t *testing.T, took time.Duration) time.Duration {
	t.Helper()
	w.clock.pass(took)
	ended := w.clock.seconds()
	return w.scanner.answer(t, scanAnswer{}) - ended
}

func wantLocalChanges(t *testing.T, r *running, interval time.Duration, events string) {
	t.Helper()
	want := status.LocalChanges{ScanIntervalSeconds: int64(interval / time.Second), FileEvents: events}
	if got := r.report(t).LocalChanges; got == nil || *got != want {
		t.Errorf("the report says %+v of the local changes, want %+v", got, want)
	}
}

// Where the events do not cover the writes of the other clients, only a scan finds them: the scans come as often as ever,
// until one is slow. Then they come twenty times its length apart, in steps, and go back once the slow scan is five behind.
func TestSlowScansComeLessOftenWhereEventsDoNotCoverTheOtherClients(t *testing.T) {
	w := newWorld()
	r := start(t, w.with(probedAs(measured(preflight.Yes, preflight.CoverageThisNodeOnly))))
	w.scanner.awaitBegun(t)

	for _, step := range []struct {
		took, wait time.Duration
	}{
		{100 * time.Millisecond, scanEvery},
		{200 * time.Millisecond, 2 * scanEvery},
		{500 * time.Millisecond, 4 * scanEvery},
		{time.Second, 10 * scanEvery},
		{time.Minute, 10 * scanEvery},
	} {
		if got := w.scanTaking(t, step.took); got != step.wait {
			t.Errorf("after a scan of %v the next began %v later, want %v", step.took, got, step.wait)
		}
	}
	wantLocalChanges(t, r, 10*scanEvery, "ThisNodeOnly")
	// The slow scan counts until five have come after it.
	for range 4 {
		if got := w.scanTaking(t, 0); got != 10*scanEvery {
			t.Errorf("a quick scan after a slow one is followed %v later, want %v", got, 10*scanEvery)
		}
	}
	if got := w.scanTaking(t, 0); got != scanEvery {
		t.Errorf("the fifth quick scan is followed %v later, want %v", got, scanEvery)
	}
	wantLocalChanges(t, r, scanEvery, "ThisNodeOnly")
}

func TestASlowScanComesAsOftenWhereTheEventsCoverEveryWriter(t *testing.T) {
	w := newWorld()
	r := start(t, w.with(probedAs(measured(preflight.Yes, preflight.CoverageComplete))))
	w.scanner.awaitBegun(t)

	if got := w.scanTaking(t, time.Minute); got != scanEvery {
		t.Errorf("after a slow scan the next began %v later, want %v", got, scanEvery)
	}
	wantLocalChanges(t, r, scanEvery, "All")
}

// A volume that delivers no events is not watched: the watches come from a limit that every pod of the node shares.
func TestNoWatcherIsMadeForAVolumeThatDeliversNoEvents(t *testing.T) {
	w := newWorld()
	r := start(t, w.with(probedAs(measured(preflight.No, preflight.CoverageComplete))))
	w.scanner.awaitBegun(t)
	w.next(t, scanAnswer{})

	if len(w.watchOpt) != 0 {
		t.Error("a watcher was made")
	}
	got, _ := changesCheck(t, r)
	if !strings.Contains(got.Message, "the volume delivers no file events") || !strings.Contains(got.Message, scanEvery.String()) {
		t.Errorf("message = %q, want that the volume delivers none, and the interval", got.Message)
	}
	wantLocalChanges(t, r, scanEvery, "None")
}
