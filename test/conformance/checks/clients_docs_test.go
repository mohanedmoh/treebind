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
	"strconv"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
)

// What docs/conformance.md says of the checks of several clients is held to the code: the reason of a cluster without two nodes, the
// measures and their values, and the numbers of the checks.
func TestThePageSaysWhatTheChecksOfSeveralClientsDoAndRecord(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	flat := squash(page)
	for _, want := range []string{
		"### Several clients, on `ReadWriteMany`", "(#several-clients-on-readwritemany)",
		"`" + facts.NeedsTwoNodes + ": ...`", "`" + facts.TooFewNodes(1, 1) + "`",
		"`" + ListingDelayMeasure + "`", "`" + FileEventsMeasure + "`", "`" + RaceSplitMeasure + "`",
		"`" + facts.NotContested + ": ...`", "fewer than " + strconv.Itoa(RaceMinimum) + " of the names",
		"up to " + strconv.Itoa(RaceTries) + " races", "a race that was not contested",
		"`" + facts.EventsArrive + "`", "`" + facts.EventsDoNotArrive + "`", "`" + facts.EventsCannotBeTried + "`",
		"The listing delay and the file events, which decide nothing.", "Neither fails a class",
		"create the same " + strconv.Itoa(RaceNames) + " names", "writes " + strconv.Itoa(Versions) + " versions",
		"`O_CREAT|O_EXCL`", "a `ReadWriteMany` run on one node is `Partial`",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("docs/conformance.md does not say %q", want)
		}
	}
}
