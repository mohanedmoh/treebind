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
	"errors"
	"os"
	"slices"
	"syscall"
	"testing"
)

// noRoomFor makes every record that the configuration writes fail with the error, as on a volume that is full to the last
// block, on which a file can still be made and nothing can be written to it.
func noRoomFor(cfg Config, refused *error) Config {
	cfg.write = func(file *os.File, data []byte) error {
		if *refused != nil {
			return &os.PathError{Op: "write", Path: file.Name(), Err: *refused}
		}
		return writeRecord(file, data)
	}
	return cfg
}

func TestAHeartbeatWhoseRecordFindsNoRoomRenewsTheLock(t *testing.T) {
	for _, errno := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		t.Run(errno.Error(), func(t *testing.T) {
			dir, clock := lockDir(t), newFakeClock(epochStart)
			var refused error
			l := mustAcquire(t, noRoomFor(testConfig(dir, "sync-0", clock), &refused))
			refused = errno

			var contender watch
			other := testConfig(dir, "other", clock)
			// Three TTLs of beats, in which a contender looks after each.
			for range 3 * int(testTTL/testInterval) {
				clock.advance(testInterval)
				if err := l.Check(); err != nil {
					t.Fatalf("Check on a full volume = %v, want the lock renewed", err)
				}
				if free, err := contender.free(other, highest(slotsIn(t, dir))); free || err != nil {
					t.Fatalf("a contender judges the holder gone: %t, %v", free, err)
				}
			}
			// The slots that were replaced are removed, so that they do not use up the files of the volume.
			if slots := slotsIn(t, dir); len(slots) != 2 || !slices.Contains(slots, l.Epoch()) {
				t.Errorf("the slots are %v, want the first of the tenure and the last", slots)
			}
		})
	}
}

func TestAnotherFailureOfTheRecordIsNoRenewal(t *testing.T) {
	dir, clock := lockDir(t), newFakeClock(epochStart)
	var refused error
	l := mustAcquire(t, noRoomFor(testConfig(dir, "sync-0", clock), &refused))
	refused = syscall.EIO

	if err := l.Check(); !errors.Is(err, syscall.EIO) || errors.Is(err, ErrLost) {
		t.Fatalf("Check = %v, want the failure of the volume", err)
	}
	clock.advance(testTTL)
	if err := l.Check(); !errors.Is(err, ErrNotRenewed) {
		t.Errorf("Check after a TTL of failures = %v, want ErrNotRenewed", err)
	}
}

func TestTheLockIsTakenOnAVolumeWithNoRoomForTheRecord(t *testing.T) {
	refused := error(syscall.ENOSPC)

	l, err := Acquire(soon(t), noRoomFor(testConfig(lockDir(t), "sync-0", newFakeClock(epochStart)), &refused))

	if err != nil || l == nil {
		t.Fatalf("Acquire = %v, %v, want the lock", l, err)
	}
}

func TestAHolderThatWakesUpOnAFullVolumeAfterATakeoverIsStillLost(t *testing.T) {
	dir, clock := lockDir(t), newFakeClock(epochStart)
	var refused error
	l := mustAcquire(t, noRoomFor(testConfig(dir, "sync-0", clock), &refused))
	refused = syscall.ENOSPC
	writeSlot(t, dir, 7, "")

	wantLost(t, l.Check())
}

func TestAReleaseWhoseRecordFindsNoRoomSaysSo(t *testing.T) {
	var refused error
	l := mustAcquire(t, noRoomFor(testConfig(lockDir(t), "sync-0", newFakeClock(epochStart)), &refused))
	refused = syscall.ENOSPC

	if err := l.Release(); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("Release = %v, want the failure: nobody can read that the lock was released", err)
	}
}
