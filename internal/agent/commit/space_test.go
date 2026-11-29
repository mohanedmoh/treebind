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

package commit

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
)

func TestCommitWaitsForTheRoomForTheSettledFiles(t *testing.T) {
	more := int64(-1)
	w := newWorld(t, "grafana", base, func(o *Options) {
		o.Free = func(string) (diskspace.Free, error) { return diskspace.Free{Bytes: diskspace.Reserve + more}, nil }
	})
	w.write("big.bin", strings.Repeat("x", 1<<20))
	before := w.git("rev-parse", "HEAD")

	// Less than the reserve, and then the reserve with less than the file.
	for _, room := range []int64{-1, 512 << 10} {
		more = room
		_, err := w.committer.Commit(context.Background(), w.changes())

		failure, ok := errors.AsType[*Error](err)
		if !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "nothing was committed") {
			t.Fatalf("with %d bytes more than the reserve: %v", room, err)
		}
		if w.git("rev-parse", "HEAD") != before || w.fenced.Load() != 0 {
			t.Error("something was written")
		}
		if _, err := os.Stat(w.path("big.bin")); err != nil {
			t.Errorf("the file of the application: %v", err)
		}
	}

	more = 2 << 20
	if got := w.commit(); got.Outcome != Committed || got.Files != 1 {
		t.Errorf("with room again: %+v", got)
	}
}

func TestACommitThatAFullVolumeRefusesSaysNoRoom(t *testing.T) {
	c := &Committer{}
	for errno, reason := range map[syscall.Errno]string{syscall.ENOSPC: ReasonInsufficientSpace, syscall.EROFS: ReasonCommitFailed} {
		if got := c.fail(&os.PathError{Op: "write", Path: "x", Err: errno}, "cannot"); got.Reason != reason {
			t.Errorf("%v: reason %s, want %s", errno, got.Reason, reason)
		}
	}
}
