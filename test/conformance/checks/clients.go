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
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// The checks of group 4, several clients: two pods on two nodes that mount the claim of the run at once, which only a ReadWriteMany
// claim can be, so the group is not applicable to a ReadWriteOnce run.
const (
	ClientsMountTheClaim = "clients/two-nodes-mount-the-claim"
	ExclusiveCreate      = "clients/exclusive-create-across-nodes"
	RenameIsWhole        = "clients/rename-is-whole-across-nodes"
	ListingDelay         = "clients/listing-delay"
	FileEvents           = "clients/file-events"
)

// The measures of group 4, which decide nothing.
const (
	RaceSplitMeasure    = "clients.race-split"
	ListingDelayMeasure = "clients.listing-delay"
	FileEventsMeasure   = "clients.file-events"
)

// RaceNames is how many names the two clients race to create, and Versions how many versions one renames over the file that the
// other reads.
//
// RaceMinimum is how many of the names each client has to create for the race to have been contested, 5% of them. On a kind
// cluster of two nodes with an NFS server, three races were split 260 and 240, 264 and 236, 234 and 266: two clients that race
// create about half each, as the one that is behind finds the files of the other quickly and catches up, and one that creates fewer
// than the minimum began when the other had made almost all of them. A race that was not contested is run again, with fresh names,
// up to RaceTries races in all, and then the check is skipped.
const (
	RaceNames   = 500
	RaceMinimum = 25
	RaceTries   = 3
	Versions    = 100
)

// clientsDefinitions are the checks of group 4. None of them uses the Treebind, and they work in a directory of the claim that it
// does not sync, so they do not need the checks before them to have passed beyond the volume being accepted; they run last. The first places the two clients and is needed by the others, so that a cluster that cannot
// have them is told once, as needing two nodes, and the others are skipped with the same reason.
func clientsDefinitions() []report.Definition {
	many := []string{facts.ReadWriteMany}
	return []report.Definition{
		{
			Name: ClientsMountTheClaim, Kind: report.Required, Modes: many, Timeout: 6 * time.Minute, Needs: []string{VolumeReady},
			Proves: "Two pods on two different nodes, which a required anti-affinity keeps apart, mount the claim at once. " +
				"A cluster with fewer than two nodes that a pod can be scheduled on skips it, and the group, as needing two nodes.",
		},
		{
			// One race: the two clients ready (1) and done (2) together, and what each read (1). The suite races again only while
			// the time of the check has room for one more.
			Name: ExclusiveCreate, Kind: report.Required, Modes: many, Timeout: 5 * time.Minute, Needs: []string{ClientsMountTheClaim},
			Proves: "The two pods, started at one moment, create the same 500 names exclusively (open with O_CREAT and O_EXCL): each name is created " +
				"by one of them, never by both or neither, and holds what that one wrote, as both read it. The writer lock counts on it. " +
				"How many each created is the measure clients.race-split. A race in which one created fewer than 25 was not contested: " +
				"the suite races up to 3 times, with fresh names, and then skips the check.",
		},
		{
			// The writer ready (1), the reader ready (1.5), and the renames (2) with the reader's two minutes after them and the end
			// of its reads (2.5).
			Name: RenameIsWhole, Kind: report.Required, Modes: many, Timeout: 8 * time.Minute, Needs: []string{ClientsMountTheClaim},
			Proves: "While one pod renames 100 versions of 128 KiB, one after the other, over a file, the other reads it whole each " +
				"time: one version and all of it, never a mix, an empty or a missing file, and the last version in the end. Git counts on it.",
		},
		{
			// The two clients ready (2), and each of three files made and seen (2).
			Name: ListingDelay, Kind: report.Informational, Modes: many, Timeout: 9 * time.Minute, Needs: []string{ClientsMountTheClaim},
			Proves: "How long a new file that one pod makes takes to be in a listing of the directory on the other node, " +
				"for three files: the measure clients.listing-delay.",
		},
		{
			Name: FileEvents, Kind: report.Informational, Modes: many, Timeout: 2 * time.Minute, Needs: []string{ClientsMountTheClaim},
			Proves: "Whether a watch of the directory (inotify) on one node has an event of a file that the other node makes: " +
				"the measure clients.file-events.",
		},
	}
}
