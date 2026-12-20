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

package lock

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
)

// A listing of a directory that changes while it runs may miss an entry that was made or removed
// during it, and in a run of #442 it found no slot at all. These tests give the lock such
// listings and look at what it does with them (#443).

// withoutSlots is a listing that leaves out the slots it is told to, as one that was held up
// while the directory changed does.
func withoutSlots(missed ...uint64) func(string) ([]uint64, error) {
	return func(dir string) ([]uint64, error) {
		slots, err := listSlots(dir)
		if err != nil {
			return nil, err
		}
		return slices.DeleteFunc(slots, func(n uint64) bool { return slices.Contains(missed, n) }), nil
	}
}

func TestAHolderThatDoesNotFindItsOwnSlotHasLostTheLock(t *testing.T) {
	// A slot is its maker's from the create until a successor removes it, and a successor is
	// above it. A listing made after the create that has not got the slot is wrong or was
	// made after a takeover, and both ways the safe thing is to stop writing.
	t.Run("a listing that is empty", func(t *testing.T) {
		dir := lockDir(t)
		var blind atomic.Bool
		cfg := testConfig(dir, "sync-0", newFakeClock(epochStart))
		cfg.list = func(dir string) ([]uint64, error) {
			if blind.Load() {
				return nil, nil
			}
			return listSlots(dir)
		}
		l := mustAcquire(t, cfg)

		blind.Store(true)
		wantLost(t, l.Check())
		wantLost(t, l.Check())
	})

	t.Run("a listing that has the slot of the tenure and not the new one", func(t *testing.T) {
		dir := lockDir(t)
		cfg := testConfig(dir, "sync-0", newFakeClock(epochStart))
		l := mustAcquire(t, cfg)
		l.cfg.list = withoutSlots(2)

		wantLost(t, l.Check())
	})

	t.Run("a listing that misses a slot below the new one is no loss", func(t *testing.T) {
		dir := lockDir(t)
		cfg := testConfig(dir, "sync-0", newFakeClock(epochStart))
		l := mustAcquire(t, cfg)
		l.cfg.list = withoutSlots(1)

		if err := l.Check(); err != nil {
			t.Fatalf("a check whose listing missed the old slots failed: %v", err)
		}
		if err := l.Check(); err != nil {
			t.Fatalf("the next check failed: %v", err)
		}
	})
}

func TestAContenderThatIsToldThereIsNoSlotDoesNotTakeALockThatIsHeld(t *testing.T) {
	dir := lockDir(t)
	// Another agent holds the lock: its tenure began with slot 5, and slot 6 is its heartbeat.
	writeSlot(t, dir, 5, "")
	writeSlot(t, dir, 6, "")

	// The first listing of the contender is empty, so that it takes the lock for one that nobody
	// held, and so is the one after it makes slot 1. Later ones are right.
	var listings atomic.Int32
	clock := newFakeClock(epochStart)
	cfg := testConfig(dir, "contender", clock)
	cfg.list = func(dir string) ([]uint64, error) {
		if listings.Add(1) <= 2 {
			return nil, nil
		}
		return listSlots(dir)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := acquireAsync(ctx, cfg)

	for i := range 2 {
		if !clock.step(t, a.done) {
			t.Fatalf("the contender stopped waiting after %d intervals with lock %v and error %v", i, a.lock, a.err)
		}
	}

	// The contender made slot 1, found it missing from the listing that followed, and backed off.
	// Slot 1 stays behind, below the holder's, and the holder removes it at its next heartbeat.
	if got := listings.Load(); got < 3 {
		t.Errorf("the contender listed %d times, so the empty listings did not both happen", got)
	}
	if slots, want := slotsIn(t, dir), []uint64{1, 5, 6}; !slices.Equal(slots, want) {
		t.Errorf("the slots are %v, want %v", slots, want)
	}
}
