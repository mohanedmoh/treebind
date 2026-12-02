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
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// A run on ReadWriteMany with one node skips the first check of the group as needing two nodes, and the others say the same reason;
// the required ones keep the status from Supported, and the measures do not.
func TestOneNodeOnReadWriteManyIsPartialAndNamesTheRequiredChecksOfTheGroup(t *testing.T) {
	recorder, err := report.NewRecorder(facts.ReadWriteMany, Definitions())
	if err != nil {
		t.Fatal(err)
	}
	reason, _ := report.SkipReason(report.Skip(facts.TooFewNodes(1, 1)))
	for _, def := range Definitions() {
		ended := report.Check{Name: def.Name, Result: report.Pass}
		switch {
		case def.Name == ClientsMountTheClaim:
			ended.Result, ended.Reason = report.Skipped, reason
		case recorder.Blocker(def.Name) != "":
			if got := recorder.Blocker(def.Name); got != reason {
				t.Errorf("%s is held back with %q, want %q", def.Name, got, reason)
			}
			ended.Result, ended.Reason = report.Skipped, recorder.Blocker(def.Name)
		}
		if err := recorder.Record(ended); err != nil {
			t.Fatal(err)
		}
	}
	verdict := report.Assess(recorder.Checks(), true)
	if want := "skipped: " + strings.Join([]string{ClientsMountTheClaim, ExclusiveCreate, RenameIsWhole}, ", "); verdict !=
		(report.Verdict{Status: report.Partial, Reason: want}) {
		t.Errorf("the verdict is %+v, want Partial with %q", verdict, want)
	}
}

// The same run on ReadWriteOnce does not ask for the group: it is not applicable, and decides nothing.
func TestTheGroupIsNotApplicableToAReadWriteOnceRun(t *testing.T) {
	recorder, err := report.NewRecorder(facts.ReadWriteOnce, Definitions())
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range Definitions() {
		ended := report.Check{Name: def.Name, Result: report.Pass}
		if reason := recorder.Blocker(def.Name); reason != "" {
			ended.Result, ended.Reason = report.Skipped, reason
		}
		if err := recorder.Record(ended); err != nil {
			t.Fatal(err)
		}
	}
	for _, check := range recorder.Checks() {
		if group, _, _ := strings.Cut(check.Name, "/"); (group == groupClients) != (check.Kind == report.NotApplicable) {
			t.Errorf("%s is %s on a ReadWriteOnce run", check.Name, check.Kind)
		}
	}
	if verdict := report.Assess(recorder.Checks(), true); verdict.Status != report.Supported {
		t.Errorf("the verdict is %+v, want Supported", verdict)
	}
}
