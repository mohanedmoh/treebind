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

// Package checks defines the checks of the storage conformance suite (test/conformance): each one's stable name, whether it is
// required, which access modes ask for it, which checks it needs, how long it has, and what it proves. The suite runs them, and
// docs/conformance.md lists them from here. It has no build tag, so that `make test` holds the definitions and the page to each
// other.
package checks

import (
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// Scope says which of the four groups of the suite this version of it has (docs/conformance.md). The report carries it, so that a
// report that is accepted into the matrix says what it was measured against, and a status of Supported is read for those groups. It
// changes with the pull request that adds a group.
const Scope = "all four groups: 1 (the volume), 2 (the definition of done), 3 (failure and the writer lock) and 4 (several " +
	"clients, for ReadWriteMany)"

// The names of the checks. A report is compared with another by them, so a name is never reused for another thing.
const (
	ClaimBinds       = "volume/claim-binds"
	PodMountsClaim   = "volume/pod-mounts-the-claim"
	ClassFacts       = "volume/class-facts"
	VolumeReady      = "volume/volume-ready"
	AgentProbe       = "volume/agent-probe"
	FirstPull        = "done/first-pull"
	ApplicationWrite = "done/application-write-is-a-commit"
	GitPush          = "done/git-push-reaches-the-application"
	BothSidesChanged = "done/same-file-changed-on-both-sides"
	DeleteKeepsData  = "done/deleting-the-treebind-keeps-the-data"
)

// VolumeProbeMeasure is what the sync agent measured of the volume, which decides nothing.
const VolumeProbeMeasure = "volume.probe"

// Definitions are the checks of the suite in the order they run in. Group 1 is the volume, and group 2 the definition of done,
// the release scenarios that need no access to a node (test/e2e/definition_of_done_test.go); group 3, failure and the writer lock,
// is in failure.go, and group 4, several clients, in clients.go. A timeout is the longest wait of the check and a minute more for
// the steps around it, so that the wait ends first and says what it waited for; it is for a class that is not quick, and the run on
// kind with local-path takes a fraction of it.
func Definitions() []report.Definition {
	return append([]report.Definition{
		{
			Name: ClaimBinds, Kind: report.Required, Timeout: 6 * time.Minute,
			Proves: "A claim of the class and the access mode is bound to a volume, once a pod uses it when the class binds at the first use.",
		},
		{
			Name: PodMountsClaim, Kind: report.Required, Timeout: 6 * time.Minute, Needs: []string{ClaimBinds},
			Proves: "The pod of an application that uses the claim starts, so that the volume is attached to its node and mounted.",
		},
		{
			Name: ClassFacts, Kind: report.Informational, Timeout: time.Minute, Needs: []string{PodMountsClaim},
			Proves: "What the class is: its provisioner, its binding mode and reclaim policy, and the type of the file system as the pod mounts it.",
		},
		{
			Name: VolumeReady, Kind: report.Required, Timeout: 6 * time.Minute, Needs: []string{PodMountsClaim},
			Proves: "VolumeReady of a Treebind on the claim is True: the sync agent found a volume that creates a file exclusively, " +
				"renames over a file in one step and lets it write. A refusal fails the check with the reason of the agent, and the rest of the run is skipped.",
		},
		{
			Name: AgentProbe, Kind: report.Informational, Timeout: time.Minute, Needs: []string{VolumeReady},
			Proves: "What the sync agent measured of the volume: symlinks, the executable bit, case, its own file events and whether " +
				"the events cover other clients: the measure volume.probe.",
		},
		{
			Name: FirstPull, Kind: report.Required, Timeout: 4 * time.Minute, Needs: []string{VolumeReady},
			Proves: "A file of the repository becomes a file in the pod of the application.",
		},
		{
			Name: ApplicationWrite, Kind: report.Required, Timeout: 4 * time.Minute, Needs: []string{FirstPull},
			Proves: "A file that the pod of the application writes becomes a commit on the remote, with the content that was written.",
		},
		{
			Name: GitPush, Kind: report.Required, Timeout: 4 * time.Minute, Needs: []string{FirstPull},
			Proves: "A commit that is pushed from Git becomes a file in the pod of the application.",
		},
		{
			Name: BothSidesChanged, Kind: report.Required, Timeout: 5 * time.Minute, Needs: []string{FirstPull},
			Proves: "A file that the application and the repository both changed between two syncs is settled by the default policy: " +
				"the pod has the repository's version, and Conflict says ConflictResolved.",
		},
		{
			Name: DeleteKeepsData, Kind: report.Required, Timeout: 5 * time.Minute, Needs: []string{FirstPull},
			Proves: "Deleting the Treebind removes its sync pod and leaves the claim, bound, with the files on it.",
		},
	}, append(failureDefinitions(), clientsDefinitions()...)...)
}
