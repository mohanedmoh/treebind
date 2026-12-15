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
	"errors"
	"sync"
	"testing"
	"time"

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

func (r *roomOf) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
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

	room.advance(61 * time.Second)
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
	room.advance(61 * time.Second)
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
