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

package facts

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// What the checks of failure and the writer lock decide about where they begin and what the application writes.

// SyncState is what a Treebind says of the sync in one read: Synced with its reason, the commit that it says the volume and the
// repository agree at, and Ready.
type SyncState struct {
	Synced, Reason, Commit, Ready string
}

// SyncStatePath is the jsonpath of a Treebind that ParseSyncState reads.
const SyncStatePath = `{.status.conditions[?(@.type=="Synced")].status}{"|"}{.status.conditions[?(@.type=="Synced")].reason}{"|"}` +
	`{.status.lastSyncedCommit}{"|"}{.status.conditions[?(@.type=="Ready")].status}`

// ParseSyncState reads what kubectl printed for SyncStatePath. A field that the status does not have is empty.
func ParseSyncState(output string) SyncState {
	fields := strings.SplitN(strings.TrimSpace(output), "|", 4)
	for len(fields) < 4 {
		fields = append(fields, "")
	}
	return SyncState{Synced: fields[0], Reason: fields[1], Commit: fields[2], Ready: fields[3]}
}

// InSync says whether the Treebind says that the volume and the repository agree at the tip of the remote, and that it is ready:
// nothing that it knows of waits to be synced. A tip that was not read is never agreed at.
func InSync(state SyncState, tip string) bool {
	return tip != "" && state.Synced == string(metav1.ConditionTrue) && state.Reason == treebindv1alpha1.ReasonInSync &&
		state.Commit == tip && state.Ready == string(metav1.ConditionTrue)
}

// LastFailed is the check of the group that failed last, when no check of the group passed after it, or nothing. A check that passed
// after it began with the Treebind in sync, so a later check that cannot begin fails on its own, as the first check of a group does:
// a check of another group answers for nothing of this one.
func LastFailed(checks []report.Check, group string) string {
	last := ""
	for _, check := range checks {
		if !strings.HasPrefix(check.Name, group+"/") {
			continue
		}
		switch check.Result {
		case report.Fail:
			last = check.Name
		case report.Pass:
			last = ""
		}
	}
	return last
}

// BurstWriteFailed is the code that a burst ends with when the application could not write one of its files: the volume refused
// it, which is the class's doing and not the suite's.
const BurstWriteFailed = 3

// BurstFile is the path, relative to the directory that the application writes in, of the file i of a burst in dir.
func BurstFile(dir string, i int) string { return fmt.Sprintf("%s/%d.txt", dir, i) }

// BurstContent is what the burst in dir writes in its file i, which BurstScript writes with a newline.
func BurstContent(dir string, i int) string { return fmt.Sprintf("file %d of %s", i, dir) }

// BurstScript is the shell that writes a burst: the files BurstFile of dir under root, one every interval, each with BurstContent,
// and the number of each on a line once it is written, until the stop file is there or it has written most. It removes a stop file
// that an earlier burst left first. A file that cannot be written ends it with BurstWriteFailed, so that the numbers it printed are
// those of the files it wrote, from 0 on.
func BurstScript(root, dir, stop string, most int, every time.Duration) string {
	target := root + "/" + dir
	return fmt.Sprintf(`rm -f %[1]s; mkdir -p %[2]s || exit %[6]d; i=0; while [ "$i" -lt %[3]d ] && [ ! -e %[1]s ]; do `+
		`echo "file $i of "%[4]s > %[2]s/"$i".txt || exit %[6]d; echo "$i"; i=$((i + 1)); sleep %[5]g; done`,
		quote(stop), quote(target), most, quote(dir), every.Seconds(), BurstWriteFailed)
}

// quote makes a word of the shell of a string, whatever it holds.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
