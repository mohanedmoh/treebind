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
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// groupClients is the group of the checks of several clients.
const groupClients = "clients"

func TestTheChecksOfSeveralClientsAreForReadWriteManyOnly(t *testing.T) {
	for _, def := range clientsDefinitions() {
		if group, _, _ := strings.Cut(def.Name, "/"); group != groupClients {
			t.Errorf("%s is not in the group clients", def.Name)
		}
		if !slices.Equal(def.Modes, []string{facts.ReadWriteMany}) {
			t.Errorf("%s is for %v, and two nodes can mount only a claim of ReadWriteMany", def.Name, def.Modes)
		}
		if def.KindFor(facts.ReadWriteOnce) != report.NotApplicable || def.KindFor(facts.ReadWriteMany) != def.Kind {
			t.Errorf("%s is %s on ReadWriteOnce and %s on ReadWriteMany", def.Name, def.KindFor(facts.ReadWriteOnce),
				def.KindFor(facts.ReadWriteMany))
		}
	}
}

func TestTheExclusiveCreateAndTheRenameAreRequiredAndTheMeasuresAreNot(t *testing.T) {
	want := map[string]report.Kind{
		ClientsMountTheClaim: report.Required, ExclusiveCreate: report.Required, RenameIsWhole: report.Required,
		ListingDelay: report.Informational, FileEvents: report.Informational,
	}
	defs := clientsDefinitions()
	if len(defs) != len(want) {
		t.Fatalf("the group has %d checks, want %d", len(defs), len(want))
	}
	for _, def := range defs {
		if def.Kind != want[def.Name] {
			t.Errorf("%s is %s, want %s", def.Name, def.Kind, want[def.Name])
		}
	}
}

// The first check of the group places the clients, so a cluster that cannot have them is told once, at it, and every other check of
// the group needs it. It needs the volume to have been accepted.
func TestTheChecksOfSeveralClientsNeedTheClientsAndTheClientsNeedTheVolume(t *testing.T) {
	defs := clientsDefinitions()
	if defs[0].Name != ClientsMountTheClaim || !slices.Equal(defs[0].Needs, []string{VolumeReady}) {
		t.Errorf("the group begins with %s, which needs %v", defs[0].Name, defs[0].Needs)
	}
	for _, def := range defs[1:] {
		if !slices.Equal(def.Needs, []string{ClientsMountTheClaim}) {
			t.Errorf("%s needs %v, want %s", def.Name, def.Needs, ClientsMountTheClaim)
		}
	}
}

func TestWhatTheChecksOfSeveralClientsProveSaysTheirNumbersAndMeasures(t *testing.T) {
	for name, wants := range map[string][]string{
		ExclusiveCreate: {strconv.Itoa(RaceNames) + " names", RaceSplitMeasure, "fewer than " + strconv.Itoa(RaceMinimum),
			"up to " + strconv.Itoa(RaceTries) + " times"},
		RenameIsWhole: {strconv.Itoa(Versions) + " versions"},
		ListingDelay:  {ListingDelayMeasure}, FileEvents: {FileEventsMeasure},
	} {
		def := findDefinition(t, name)
		for _, want := range wants {
			if !strings.Contains(def.Proves, want) {
				t.Errorf("%s says %q, and not %q", name, def.Proves, want)
			}
		}
	}
}

// A client that created fewer than the minimum of the names did not race the other for them: the minimum is a few of the names, far
// from the half that each created in a race that was contested, and more races than one leave a race that the lag of a node lost.
func TestARaceIsContestedWhenEachClientCreatedAFewOfTheNamesAndIsRunAFewTimes(t *testing.T) {
	if RaceMinimum < 1 || RaceMinimum*10 > RaceNames {
		t.Errorf("the minimum of a contested race is %d of %d names", RaceMinimum, RaceNames)
	}
	if RaceTries < 2 {
		t.Errorf("a race that was not contested is run %d times", RaceTries)
	}
}

// docs/conformance.md has a table of the checks that is made from what they prove, and a bar ends a cell of a table.
func TestWhatTheChecksOfSeveralClientsProveFitsInACellOfTheTable(t *testing.T) {
	for _, def := range clientsDefinitions() {
		if strings.ContainsAny(def.Proves, "|\n") {
			t.Errorf("what %s proves has a bar or a line break, which the table of the page cannot hold: %s", def.Name, def.Proves)
		}
	}
}

func findDefinition(t *testing.T, name string) report.Definition {
	t.Helper()
	for _, def := range clientsDefinitions() {
		if def.Name == name {
			return def
		}
	}
	t.Fatalf("%s is not defined", name)
	return report.Definition{}
}
