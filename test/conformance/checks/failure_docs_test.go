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

package checks

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// What docs/conformance.md says of the checks of failure and the writer lock is held to the code that they share with this package.

// failureGroup is the group of the names of the checks of failure and the writer lock.
const failureGroup = "failure"

func TestThePageGivesTheReasonOfACheckThatCannotGoOn(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	if reason := "`" + facts.NotBackInSync("<check>") + "`"; !strings.Contains(page, reason) {
		t.Errorf("docs/conformance.md does not give the reason %s", reason)
	}
}

func TestThePageSaysHowLongTheSecondAgentIsWatched(t *testing.T) {
	// The TTL of the lock and two of its looks, a look being a third of the TTL (test/conformance/failure_test.go).
	watch := app.DefaultLockTTL + 2*(app.DefaultLockTTL/3)
	page := squash(read(t, "docs", "conformance.md"))
	if want := fmt.Sprintf("watched for %d seconds, the TTL of the lock and two of its looks", int(watch.Seconds())); !strings.Contains(page, want) {
		t.Errorf("docs/conformance.md does not say %q", want)
	}
}

func TestThePageSaysWhatOfTheFailuresIsNotInTheSuite(t *testing.T) {
	page := squash(read(t, "docs", "conformance.md"))
	for _, want := range []string{"`--grace-period=0 --force`", "`kubectl rollout restart`", "`make test-e2e-failures`", "root_squash"} {
		if !strings.Contains(page, want) {
			t.Errorf("docs/conformance.md does not say %q", want)
		}
	}
}

func TestTheChecksOfFailureAreRequiredOfEveryModeAndNeedTheApplicationWrite(t *testing.T) {
	defs := failureDefinitions()
	if len(defs) != 3 {
		t.Fatalf("group 3 has %d checks, want 3", len(defs))
	}
	for _, def := range defs {
		if group, _, _ := strings.Cut(def.Name, "/"); group != failureGroup {
			t.Errorf("%s is not in the group failure", def.Name)
		}
		if def.Kind != report.Required || len(def.Modes) != 0 {
			t.Errorf("%s is %s for the modes %v, want required for every mode", def.Name, def.Kind, def.Modes)
		}
		// A check that writes and waits for a commit cannot be told from a class that does not commit, which the definition of done
		// checks first.
		if len(def.Needs) != 1 || def.Needs[0] != ApplicationWrite {
			t.Errorf("%s needs %v, want %s", def.Name, def.Needs, ApplicationWrite)
		}
	}
}
