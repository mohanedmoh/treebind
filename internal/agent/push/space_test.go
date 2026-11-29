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

package push

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestAPushThatAFullVolumeRefusesSaysNoRoom(t *testing.T) {
	p := &Pusher{}
	for errno, reason := range map[syscall.Errno]string{syscall.EDQUOT: ReasonInsufficientSpace, syscall.EROFS: ReasonPushFailed} {
		if got := p.fail(&os.PathError{Op: "write", Path: "x", Err: errno}, "cannot"); got.Reason != reason {
			t.Errorf("%v: reason %s, want %s", errno, got.Reason, reason)
		}
	}
}

func TestAWriterLockThatAFullVolumeDoesNotLetBeCheckedSaysNoRoom(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "a\n"})
	w.commit("b", "b\n")
	w.fence = func(context.Context) error { return &os.PathError{Op: "open", Path: "slot", Err: syscall.ENOSPC} }

	_, err := w.push()

	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Reason != ReasonInsufficientSpace || !strings.Contains(failure.Message, "writer lock could not be checked") {
		t.Errorf("push: %v, want InsufficientSpace for the writer lock", err)
	}
}
