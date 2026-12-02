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

	"github.com/mohanedmoh/treebind/test/conformance/report"
)

func TestTheDefinitionsCanBeRunInBothAccessModes(t *testing.T) {
	for _, mode := range []string{"ReadWriteOnce", "ReadWriteMany"} {
		recorder, err := report.NewRecorder(mode, Definitions())
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		// Nothing has run, so every check that applies to the mode and needs another is held back, and the first is not.
		if reason := recorder.Blocker(ClaimBinds); reason != "" {
			t.Errorf("%s: %s cannot run first: %s", mode, ClaimBinds, reason)
		}
		if reason := recorder.Blocker(VolumeReady); reason == "" {
			t.Errorf("%s: %s can run before the pod mounts the claim", mode, VolumeReady)
		}
	}
}

func TestEveryCheckSaysWhatItProvesAndGivesItsTimeInTheNames(t *testing.T) {
	seen := map[string]bool{}
	for _, def := range Definitions() {
		if strings.TrimSpace(def.Proves) == "" {
			t.Errorf("%s says nothing of what it proves", def.Name)
		}
		if seen[def.Name] {
			t.Errorf("%s is defined twice", def.Name)
		}
		seen[def.Name] = true
		if group, _, ok := strings.Cut(def.Name, "/"); !ok || (group != "volume" && group != "done") {
			t.Errorf("%s is in no group of this suite", def.Name)
		}
	}
}

func TestTheDeletionOfTheTreebindRunsLastBecauseTheOthersNeedIt(t *testing.T) {
	defs := Definitions()
	if last := defs[len(defs)-1].Name; last != DeleteKeepsData {
		t.Errorf("the last check is %s: %s deletes the Treebind that the checks after it use", last, DeleteKeepsData)
	}
}

func TestOnlyTheFactsOfTheClassAreInformational(t *testing.T) {
	for _, def := range Definitions() {
		if (def.Kind == report.Informational) != (def.Name == ClassFacts) {
			t.Errorf("%s is %s", def.Name, def.Kind)
		}
	}
}

func TestTheScopeNamesTheGroupsThatTheSuiteHas(t *testing.T) {
	groups := map[string]bool{}
	for _, def := range Definitions() {
		group, _, _ := strings.Cut(def.Name, "/")
		groups[group] = true
	}
	// A group that is added to the checks is a group that the scope has to say the suite has, and the number that is left is the
	// number of groups that the issue asks for.
	if len(groups) != 2 || !strings.HasPrefix(Scope, "groups 1 (the volume) and 2 (the definition of done) of 4;") {
		t.Errorf("the suite has the groups %v, and Scope says %q: change Scope with the groups", groups, Scope)
	}
}
