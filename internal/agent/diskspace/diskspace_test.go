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

package diskspace

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strings"
	"syscall"
	"testing"
)

func probe(free Free, err error) Probe {
	return func(string) (Free, error) { return free, err }
}

func TestCheckWantsTheReserveBesideWhatTheStepWrites(t *testing.T) {
	enough := Free{Bytes: Reserve + 1000, Files: ReserveFiles + 3, CountsFiles: true, Uncompressed: true}
	for name, tc := range map[string]struct {
		free  Free
		write Need
		short bool
	}{
		"just enough":                         {enough, Need{Bytes: 1000, Files: 3}, false},
		"a byte short":                        {enough, Need{Bytes: 1001, Files: 3}, true},
		"a file short":                        {enough, Need{Bytes: 1000, Files: 4}, true},
		"less than the reserve":               {Free{Bytes: Reserve - 1}, Need{}, true},
		"no inode left":                       {Free{Bytes: 1 << 40, CountsFiles: true}, Need{}, true},
		"a volume that does not count inodes": {Free{Bytes: Reserve}, Need{Files: 1000}, false},
		"a size that would overflow":          {enough, Need{Bytes: math.MaxInt64}, true},
		// A file system that may compress can hold more than its free bytes, and is asked for its reserve only.
		"bytes beyond what may compress":       {Free{Bytes: Reserve + 1000}, Need{Bytes: 1 << 40}, false},
		"the reserve of one that may compress": {Free{Bytes: Reserve - 1}, Need{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(probe(tc.free, nil), "dir", tc.write)

			var short *Shortfall
			if errors.As(err, &short) != tc.short || (!tc.short && err != nil) {
				t.Errorf("Check = %v, want a shortfall: %t", err, tc.short)
			}
		})
	}
}

func TestShortfallSaysWhatIsFreeAndWhatIsNeeded(t *testing.T) {
	err := Check(probe(Free{Bytes: 1 << 20, Uncompressed: true}, nil), "dir", Need{Bytes: 2 << 20})
	for _, want := range []string{"1.0 MiB free", "6.0 MiB"} {
		if !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("%v does not say %q", err, want)
		}
	}
	err = Check(probe(Free{Bytes: 1 << 40, Files: 7, CountsFiles: true}, nil), "dir", Need{Files: 1})
	for _, want := range []string{"7 more files", "257"} {
		if !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("%v does not say %q", err, want)
		}
	}
}

func TestCheckLetsAStepRunOnAVolumeThatCannotBeAsked(t *testing.T) {
	if err := Check(probe(Free{}, fs.ErrNotExist), "dir", Need{}); err != nil {
		t.Errorf("Check = %v, want nil: the step says what the volume refuses", err)
	}
}

func TestOfReadsTheVolumeOfADirectory(t *testing.T) {
	free, err := Of(t.TempDir())
	if err != nil || free.Bytes <= 0 || free.Files < 0 {
		t.Errorf("Of = %+v, %v", free, err)
	}
	if _, err := Of(t.TempDir() + "/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Of a missing directory = %v", err)
	}
}

func TestBlocksAreClampedAndNotWrapped(t *testing.T) {
	// A network file system can report more free blocks than the bytes of an int64 hold.
	if got := product(math.MaxUint64, 4096); got != math.MaxInt64 {
		t.Errorf("product = %d, want the largest int64", got)
	}
	if got := product(3, 4096); got != 12288 {
		t.Errorf("product = %d, want 12288", got)
	}
}

func TestExhausted(t *testing.T) {
	for _, err := range []error{syscall.ENOSPC, fmt.Errorf("write: %w", syscall.EDQUOT)} {
		if !Exhausted(err) {
			t.Errorf("Exhausted(%v) = false", err)
		}
	}
	for _, err := range []error{nil, syscall.EROFS, syscall.EIO} {
		if Exhausted(err) {
			t.Errorf("Exhausted(%v) = true", err)
		}
	}
}

func TestRoomIsWhatIsLeftBesideTheReserve(t *testing.T) {
	room, ok := RoomOf(probe(Free{Bytes: Reserve + 1000, Files: ReserveFiles + 3, CountsFiles: true, Uncompressed: true}, nil), "dir")

	if !ok || room.Bytes != 1000 || room.Files != 3 || !room.Fits(Need{Bytes: 1000, Files: 3}) || room.Fits(Need{Bytes: 1001}) {
		t.Errorf("room = %+v, %t", room, ok)
	}
	// A volume below its reserve has room for nothing, not even for a step that writes nothing.
	room, _ = RoomOf(probe(Free{Bytes: Reserve - 1, Uncompressed: true}, nil), "dir")
	if room.Fits(Need{}) || room.Shortfall(Need{Bytes: 5}).Need.Bytes != Reserve+5 {
		t.Errorf("room = %+v", room)
	}
	// A file system that does not count its files has no limit on them.
	room, _ = RoomOf(probe(Free{Bytes: Reserve}, nil), "dir")
	if !room.Fits(Need{Files: 1 << 40}) {
		t.Errorf("room = %+v", room)
	}
	if _, ok := RoomOf(probe(Free{}, fs.ErrNotExist), "dir"); ok {
		t.Error("a volume that cannot be asked has a room")
	}
}
