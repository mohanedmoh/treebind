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

	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// The names of the checks of group 3, failure and the writer lock.
const (
	SyncPodDeleted   = "failure/sync-pod-deleted-in-a-burst"
	RolloutOneWriter = "failure/rollout-in-a-burst-has-one-writer"
	SecondAgentWaits = "failure/second-agent-waits-for-the-lock"
)

// failureDefinitions are the checks of group 3, failure and the writer lock, the ones that need no access to a node
// (test/e2e/failures_test.go has the others). They run after the definition of done, on its claim and its remote, and each makes its
// Treebind again first, as the last check of the definition of done deleted it. Each has the sum of the waits that it can make
// (test/conformance/failure_test.go) and a minute more.
func failureDefinitions() []report.Definition {
	return []report.Definition{
		{
			// The Treebind made again (3), the first commit of the burst (2), the new agent with the lock (2), the burst after it (1),
			// the burst stopped (1), and the sync settled (3).
			Name: SyncPodDeleted, Kind: report.Required, Timeout: 13 * time.Minute, Needs: []string{ApplicationWrite},
			Proves: "The sync pod deleted at once, forced with a grace period of 0, while the application writes a burst of files and " +
				"the agent commits it, is replaced by one whose agent takes the writer lock again at a higher epoch, and every file " +
				"of the burst is on the remote with what was written, added by one commit.",
		},
		{
			// As the deletion, the pod that lists the lock (2), and the listing of the lock before the rollout (half a minute).
			Name: RolloutOneWriter, Kind: report.Required, Timeout: 16 * time.Minute, Needs: []string{ApplicationWrite},
			Proves: "A rollout of the StatefulSet of the Treebind while the application writes a burst of files has one writer at " +
				"every look, a second apart: never two sync pods ready, never a slot of the writer lock that an agent made after " +
				"another took the lock over, and never a tip of the branch that does not descend from the one before. Every file " +
				"of the burst is on the remote once.",
		},
		{
			// The Treebind made again (3), the pod that lists the lock (2), the second agent past its checks of the volume (2), the
			// watch of the lock's TTL and two looks and the read after it (1.5), the status of the second (1), the sync settled (3),
			// the second deleted (2) and its sync pod gone (2), the sync settled again (3), and the reads of the first agent and the
			// lock (1).
			Name: SecondAgentWaits, Kind: report.Required, Timeout: 22 * time.Minute, Needs: []string{ApplicationWrite},
			Proves: "A second Treebind on the claim and the subPath of the first does not get the writer lock while the first holds " +
				"it: for longer than the TTL of the lock it takes no slot and does no step, is not ready and says SyncPending, " +
				"while the first commits what the application writes, once. When it is deleted, the first goes on with the lock " +
				"that it had.",
		},
	}
}
