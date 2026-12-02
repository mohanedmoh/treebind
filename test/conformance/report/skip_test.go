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

package report

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

const reasonOneNode = "needs two nodes: the cluster has 1 node that a pod can be scheduled on"

func TestSkipReasonTellsASkipFromAnyOtherEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		wantReason string
		wantSkip   bool
	}{
		"a skip":                         {Skip(reasonOneNode), reasonOneNode, true},
		"a skip that a step wrapped":     {fmt.Errorf("place the clients: %w", Skip(reasonOneNode)), reasonOneNode, true},
		"a skip with no reason":          {Skip(""), "", false},
		"a skip with a reason of spaces": {Skip("  "), "", false},
		"no error":                       {nil, "", false},
		"an error of the suite":          {errors.New("kubectl failed"), "", false},
		"the end of the context":         {context.DeadlineExceeded, "", false},
		"an error that only says skip":   {errors.New(reasonOneNode), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			reason, skip := SkipReason(tc.err)
			if reason != tc.wantReason || skip != tc.wantSkip {
				t.Errorf("SkipReason(%v) = %q, %t, want %q, %t", tc.err, reason, skip, tc.wantReason, tc.wantSkip)
			}
		})
	}
	if got := Skip(reasonOneNode).Error(); got != reasonOneNode {
		t.Errorf("the error of a skip says %q, want its reason", got)
	}
}

// A check that skips itself is recorded as the suite records it, with the reason of the skip: it is not a failure, the run ran to the
// end, a required one keeps the status from Supported and names it, and the checks that need it are skipped with the same reason.
func TestARequiredCheckThatSkipsItselfIsPartialAndPassesItsReasonOn(t *testing.T) {
	r := recorder(t, modeRWX)
	record(t, r, Check{Name: nameClaim, Result: Pass})
	record(t, r, Check{Name: nameReady, Result: Pass})
	record(t, r, Check{Name: nameWrite, Result: Pass})
	reason, ok := SkipReason(Skip(reasonOneNode))
	if !ok {
		t.Fatal("a skip is not read as one")
	}
	record(t, r, Check{Name: nameRename, Result: Skipped, Reason: reason, Duration: time.Second})
	record(t, r, Check{Name: nameFacts, Result: Pass})

	checks := r.Checks()
	if got := Assess(checks, true); got != (Verdict{Partial, "skipped: " + nameRename}) {
		t.Errorf("Assess = %+v, want Partial naming %s", got, nameRename)
	}
	report := Report{Checks: checks}
	if !report.Completed() || report.Overall() != SomeFailed {
		t.Errorf("a run with a check that skipped itself is completed %t with %q", report.Completed(), report.Overall())
	}
	if unrun := r.Unrun(); len(unrun) != 0 {
		t.Errorf("a check that skipped itself is one that the run did not get to: %v", unrun)
	}

	// A check that needs it says the same.
	defs := append(definitions(), Definition{Name: "across/after", Kind: Required, Timeout: time.Minute, Needs: []string{nameRename},
		Modes: []string{modeRWX}})
	chained, err := NewRecorder(modeRWX, defs)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []Check{
		{Name: nameClaim, Result: Pass}, {Name: nameReady, Result: Pass}, {Name: nameRename, Result: Skipped, Reason: reason},
	} {
		record(t, chained, check)
	}
	if got := chained.Blocker("across/after"); got != reasonOneNode {
		t.Errorf("the check after a check that skipped itself is held back with %q, want %q", got, reasonOneNode)
	}
}

// An informational check that skips itself decides nothing.
func TestAnInformationalCheckThatSkipsItselfDoesNotChangeSupported(t *testing.T) {
	checks := []Check{c("a/one", Pass), {Name: nameInfo, Kind: Informational, Result: Skipped, Reason: reasonOneNode}}
	if got := Assess(checks, true); got.Status != Supported {
		t.Errorf("Assess = %+v, want Supported", got)
	}
}
