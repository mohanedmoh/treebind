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
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// roomOf is the volume and the Git directory of a test: what the probe says, what the measure of the objects says, and how
// often each was asked.
type roomOf struct {
	mu      sync.Mutex
	free    diskspace.Free
	freeErr error
	objects int64
	failing bool
	probed  int
	counted int
	dirs    []string
	now     time.Time
}

func (r *roomOf) probe(string) (diskspace.Free, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probed++
	return r.free, r.freeErr
}

func (r *roomOf) measure(dir string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counted++
	r.dirs = append(r.dirs, dir)
	if r.failing {
		return 0, errors.New("the objects cannot be read")
	}
	return r.objects, nil
}

func (r *roomOf) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// pastTheMinute moves the clock of the test beyond the minute after which the objects are read again.
func (r *roomOf) pastTheMinute() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(61 * time.Second)
}

func (r *roomOf) counts() (probed, counted int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probed, r.counted
}

func newRoomOf() *roomOf {
	return &roomOf{
		free:    diskspace.Free{Size: 10 << 30, Bytes: 4 << 30},
		objects: 50 << 20,
		now:     time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
	}
}

// withRoom gives the agent the room of the test, on top of the puller of the test.
func withRoom(r *roomOf, p *askingPuller) func(*Options) {
	puller := withAskingPuller(p, nil)
	return func(o *Options) {
		puller(o)
		o.Free, o.GitDirBytes, o.Now = r.probe, r.measure, r.clock
	}
}

func TestTheReportSaysTheSizeOfTheClaimItsFreeRoomAndTheObjectsOfTheGitDirectory(t *testing.T) {
	room, p := newRoomOf(), newAskingPuller()
	r := start(t, withRoom(room, p))
	p.awaitBegun(t)

	p.try(t, upToDate(testCommit))

	want := &status.Volume{SizeBytes: 10 << 30, FreeBytes: 4 << 30, GitDirBytes: 50 << 20}
	if got := r.report(t).Volume; got == nil || *got != *want {
		t.Errorf("volume = %+v, want %+v", got, want)
	}
	room.mu.Lock()
	dirs := room.dirs
	room.mu.Unlock()
	if len(dirs) == 0 || dirs[0] == "" {
		t.Errorf("the objects were measured in %q, want the Git directory of the checkout", dirs)
	}
}

func TestTheFreeRoomIsAskedAtEveryPullAndTheObjectsOnceAMinute(t *testing.T) {
	room, p := newRoomOf(), newAskingPuller()
	r := start(t, withRoom(room, p))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit))
	probed, counted := room.counts()

	room.mu.Lock()
	room.free.Bytes = 1 << 30
	room.mu.Unlock()
	p.try(t, upToDate(testCommit))

	if got := r.report(t).Volume; got == nil || got.FreeBytes != 1<<30 {
		t.Errorf("volume = %+v, want the new free room at the next pull", got)
	}
	if again, countedAgain := room.counts(); again <= probed || countedAgain != counted {
		t.Errorf("probed %d then %d, counted %d then %d: want the free room asked again and the objects not within a minute",
			probed, again, counted, countedAgain)
	}

	room.pastTheMinute()
	room.mu.Lock()
	room.objects = 70 << 20
	room.mu.Unlock()
	p.try(t, upToDate(testCommit))
	if got := r.report(t).Volume; got == nil || got.GitDirBytes != 70<<20 {
		t.Errorf("volume = %+v, want the objects measured again after a minute", got)
	}
}

func TestAMeasureOfTheObjectsThatFailsKeepsTheLastValueAndIsNotTriedAtEveryPull(t *testing.T) {
	room, p := newRoomOf(), newAskingPuller()
	r := start(t, withRoom(room, p))
	p.awaitBegun(t)
	p.try(t, upToDate(testCommit))
	room.pastTheMinute()
	room.mu.Lock()
	room.failing = true
	room.mu.Unlock()
	p.try(t, upToDate(testCommit))
	_, counted := room.counts()

	p.try(t, upToDate(testCommit))

	if got := r.report(t).Volume; got == nil || got.GitDirBytes != 50<<20 {
		t.Errorf("volume = %+v, want the last value of the objects", got)
	}
	if _, again := room.counts(); again != counted {
		t.Errorf("the objects were measured %d times, want %d: a measure that failed is not tried at every pull", again, counted)
	}
}

func TestAFileSystemThatSaysNoSizeOrFailsLeavesTheReportWithoutAVolume(t *testing.T) {
	for name, set := range map[string]func(*roomOf){
		"no size":            func(r *roomOf) { r.free.Size = 0 },
		"a probe that fails": func(r *roomOf) { r.freeErr = errors.New("the room cannot be read") },
	} {
		t.Run(name, func(t *testing.T) {
			room, p := newRoomOf(), newAskingPuller()
			set(room)
			r := start(t, withRoom(room, p))
			p.awaitBegun(t)

			p.try(t, upToDate(testCommit))

			if got := r.report(t).Volume; got != nil {
				t.Errorf("volume = %+v, want none", got)
			}
		})
	}
}

func TestTheLogSaysTheNumbersWhenTheFreeShareChangesByAWholePercentAtMostOnceAMinute(t *testing.T) {
	room, p := newRoomOf(), newAskingPuller()
	r := start(t, withRoom(room, p))
	p.awaitBegun(t)
	set := func(free int64) {
		room.mu.Lock()
		room.free.Bytes = free
		room.mu.Unlock()
	}

	// 40% free, at the first pull: said.
	set(4 << 30)
	p.try(t, upToDate(testCommit))
	if got := r.logs.count("claim has room"); got != 1 {
		t.Fatalf("the log has %d lines for the first measure, want 1:\n%s", got, r.logs.String())
	}
	if line := r.logs.String(); !strings.Contains(line, "freePercent=40") || !strings.Contains(line, "sizeBytes=10737418240") ||
		!strings.Contains(line, "freeBytes=4294967296") || !strings.Contains(line, "gitDirBytes=52428800") {
		t.Errorf("the line does not say the numbers:\n%s", line)
	}

	// The same share, and another share within the minute: not said again.
	p.try(t, upToDate(testCommit))
	set(3 << 30)
	p.try(t, upToDate(testCommit))
	if got := r.logs.count("claim has room"); got != 1 {
		t.Errorf("the log has %d lines within the minute, want 1", got)
	}

	// Another share after the minute: said. The same share after another minute: not said.
	room.pastTheMinute()
	p.try(t, upToDate(testCommit))
	if got := r.logs.count("claim has room"); got != 2 || !strings.Contains(r.logs.String(), "freePercent=30") {
		t.Errorf("the log has %d lines after the minute, want 2 and the share of 30%%:\n%s", got, r.logs.String())
	}
	room.pastTheMinute()
	p.try(t, upToDate(testCommit))
	if got := r.logs.count("claim has room"); got != 2 {
		t.Errorf("the log has %d lines for a share that did not change, want 2", got)
	}
}

// The checkout is a try of its own, and the report says the room from the first of its tries, so that a Treebind whose checkout
// takes long, or fails, is not without a word of its claim.
func TestTheRoomIsMeasuredWhileTheCheckoutIsBeingMade(t *testing.T) {
	room := newRoomOf()
	failing := func(context.Context, checkout.Options) (checkout.Result, error) {
		return checkout.Result{}, &checkout.Error{Reason: checkout.ReasonFetchFailed, Message: "the host does not answer"}
	}
	r := start(t, func(o *Options) {
		withRepository(failing)(o)
		o.Free, o.GitDirBytes, o.Now = room.probe, room.measure, room.clock
	})

	eventually(t, "the room to be in the report of a checkout that failed", func() bool { return r.report(t).Volume != nil })
	if got := r.report(t).Volume; got.SizeBytes != 10<<30 {
		t.Errorf("volume = %+v, want the size of the claim", got)
	}
}
