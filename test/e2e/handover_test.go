//go:build e2e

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

package e2e

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

// These tests need no cluster: they run expectHandedOver on slots that a watch could have seen, with
// `go test -tags e2e ./test/e2e -run TestHandover`. The specs of the writer lock (nodes_lock_test.go) read the
// slots from a pod that looks once a second, and a slot that lives for less than that is not seen (#422).

const (
	handoverFirst  = "agent-a"
	handoverSecond = "agent-b"
	// The tenure of the first holder begins with the slot 1, and the one of the second with the slot 5.
	handoverFrom, handoverTo = 1, 5
)

// seen is a slot, as the watch prints it.
func seen(number, epoch uint64, holder string, released bool) lockSlot {
	return lockSlot{number: number, Epoch: epoch, Holder: holder, Released: released}
}

// watched is the slots of a watch, by number.
func watched(slots ...lockSlot) map[uint64]lockSlot {
	out := map[uint64]lockSlot{}
	for _, slot := range slots {
		out[slot.number] = slot
	}
	return out
}

// handover runs expectHandedOver and returns the last slot that it found, and what it complained of.
func handover(slots map[uint64]lockSlot, released bool) (last lockSlot, complaints []string) {
	g := NewGomega(func(message string, _ ...int) { complaints = append(complaints, message) })
	last = expectHandedOver(g, slots, handoverFrom, handoverTo, released)
	return last, complaints
}

func wantNoComplaint(t *testing.T, complaints []string) {
	t.Helper()
	if len(complaints) > 0 {
		t.Errorf("expectHandedOver complained of a handover that the agents made as they promise: %s",
			strings.Join(complaints, "; "))
	}
}

func wantComplaint(t *testing.T, complaints []string, text string) {
	t.Helper()
	if !strings.Contains(strings.Join(complaints, "; "), text) {
		t.Errorf("expectHandedOver did not complain of %q, it said %q", text, complaints)
	}
}

func TestHandoverOfARunSeenWholeIsAccepted(t *testing.T) {
	slots := watched(
		seen(1, 1, handoverFirst, false), seen(3, 1, handoverFirst, false), seen(4, 1, handoverFirst, true),
		seen(5, 5, handoverSecond, false), seen(7, 5, handoverSecond, false))

	last, complaints := handover(slots, true)

	wantNoComplaint(t, complaints)
	if last.number != 4 || !last.Released {
		t.Errorf("the last slot of the first holder is %+v, want the slot 4 that gave the lock up", last)
	}
}

// An agent that already waits for the lock takes it as soon as the release is written, and the slots below its own are
// removed in its first step, so a release that lives for less than a look of the watch is not seen.
func TestHandoverOfAReleaseThatAWaitingAgentRemovedBeforeTheWatchLookedIsAccepted(t *testing.T) {
	slots := watched(
		seen(1, 1, handoverFirst, false), seen(3, 1, handoverFirst, false),
		seen(5, 5, handoverSecond, false), seen(7, 5, handoverSecond, false))

	_, complaints := handover(slots, true)

	wantNoComplaint(t, complaints)
}

func TestHandoverThatShouldHaveBeenAReleaseButWasNotIsRefused(t *testing.T) {
	// A holder that went without a release leaves its last slot for a TTL, which the watch sees many times over.
	slots := watched(
		seen(1, 1, handoverFirst, false), seen(3, 1, handoverFirst, false), seen(4, 1, handoverFirst, false),
		seen(5, 5, handoverSecond, false))

	_, complaints := handover(slots, true)

	wantComplaint(t, complaints, "the last slot of the first holder says released")
}

func TestHandoverOfAHolderThatWasLostNeedsItsLastSlot(t *testing.T) {
	slots := watched(
		seen(1, 1, handoverFirst, false), seen(3, 1, handoverFirst, false),
		seen(5, 5, handoverSecond, false))

	_, complaints := handover(slots, false)

	wantComplaint(t, complaints, "the watch did not see the slot 4, just below the epoch 5")
}

func TestHandoverOfAHolderThatWasLostGivesItsLastSlot(t *testing.T) {
	slots := watched(
		seen(1, 1, handoverFirst, false), seen(4, 1, handoverFirst, false),
		seen(5, 5, handoverSecond, false))

	last, complaints := handover(slots, false)

	wantNoComplaint(t, complaints)
	if last.number != 4 {
		t.Errorf("the last slot of the first holder is %+v, want the slot 4", last)
	}
}

func TestHandoverRefusesASlotOfTheFirstHolderAfterTheTakeover(t *testing.T) {
	for _, released := range []bool{true, false} {
		slots := watched(
			seen(1, 1, handoverFirst, false), seen(4, 1, handoverFirst, released),
			seen(5, 5, handoverSecond, false), seen(6, 1, handoverFirst, false))

		_, complaints := handover(slots, released)

		wantComplaint(t, complaints, `the slot 6, after the takeover, is of "agent-a"`)
	}
}

func TestHandoverRefusesAWatchThatDidNotSeeTheTenureOfEitherHolderBegin(t *testing.T) {
	_, complaints := handover(watched(seen(4, 1, handoverFirst, true)), true)

	wantComplaint(t, complaints, "where the tenure of the first holder began")
	wantComplaint(t, complaints, "where the tenure of the second holder began")
}
