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

package controller

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/status"
)

// The Synced and Conflict conditions and status.lastSyncedCommit and status.lastSyncTime are what the operator makes of
// the report of the sync agent (docs/adr/0004, docs/adr/0015). They are made here, from the report, the Treebind and
// the AgentUnreachable condition of the same poll, by rules that need no clock and no client, so that the poller only
// writes what comes out, in the same write as AgentUnreachable, and only when something changed.
//
// A message is a fixed sentence for the step and the reason, the short id of status.lastSyncedCommit, and where to read
// more: nothing of the agent's own text goes into it, not its messages and not the name of a check that this release
// does not know, because everyone who can read the Treebind reads the message, and the text of a check names files and
// quotes the Git host. A message does not change while its cause stays, and the commit it names is the one of the
// status, which only a newer agreement changes, so that a poll that finds the same thing writes nothing and a restart
// of the agent changes no message.

// The names of the checks of the sync agent's report after the checks of the volume, which preflight names. The agent
// spells them in package app, which the operator does not build in, and a test holds them to the same spelling.
const (
	checkLock     = "Lock"
	checkCheckout = "Checkout"
	checkPull     = "Pull"
	checkChanges  = "Changes"
	checkCommit   = "Commit"
	checkPush     = "Push"
	// checkPullRequest is the check of the pull request of the branch that a Treebind that makes pull requests pushes to (docs/adr/0082).
	checkPullRequest = "PullRequest"
	checkConflict    = "Conflict"
)

// shortCommitLength is how much of a commit id a message shows, which is as much as the messages of the agent show.
const shortCommitLength = 12

// The messages that do not depend on a step.
const (
	syncPendingMessage = "The sync agent has not seen the volume and the repository agree since it started, and no " +
		"step has failed: the lock, the checkout, the first pull or the first push is still to come"
	agentOutdatedMessage = "The sync agent's report is not of the pod template that the spec gives now, as while the " +
		"sync pod is replaced, so it says nothing of the sync of this spec"
	// sidecarOutdatedMessage is the same for a sync container in the pods of the application, which the operator cannot replace: the
	// pods have to be made again.
	sidecarOutdatedMessage = "The sync agent's report is not of the pod template that the spec gives now, which the sync container of " +
		"a pod keeps from the time that the pod was made, so it says nothing of the sync of this spec: restart the pods"
	readMoreSentence  = "The log of the sync pod says more"
	retriesSentence   = "The sync agent tries again by itself"
	noConflictMessage = "The sync agent knows of no conflict between the volume and the repository that waits to be " +
		"resolved, and has resolved none since it started"
	pullOnlyMessage = "The Treebind only pulls, so it has no conflict to resolve: an update that it cannot take makes " +
		"Synced False"
	unresolvedConflictPhrase = "A conflict between the volume and the repository could not be resolved, and no pull " +
		"has passed since"
)

// The message of Conflict False with ConflictResolved says which side won and where the version that lost is, which is
// what a person who finds the volume's version of a file gone looks for. The operator knows the policy from the spec,
// and the agent resolved by that same policy because the policy is part of the pod template that a report has to be of,
// so the sentence is chosen by the policy and nothing of the agent's text goes into it.
const (
	conflictResolvedPhrase = "The last conflict between the volume and the repository that the sync agent found since " +
		"it started was resolved by spec.sync.conflictPolicy"
	// followRemote keeps the commits of the volume in a ref of the Git directory on the volume, which is never pushed.
	// The ref is named by its prefix, because the report does not carry its number: the agent's check does.
	followRemoteResolvedSentence = " (followRemote), so for a file that both sides changed in different ways the repository's version " +
		"was taken. The commits that the volume had are kept only on the volume, as refs/treebind/local/<number> in " +
		".treebind/git, and are not on the Git host: docs/recovering-from-a-conflict-or-a-rejected-push.md says how " +
		"to read a file from one"
	// followLocal keeps the commits of the repository in the history of the branch, which the Git host has.
	followLocalResolvedSentence = " (followLocal), so for a file that both sides changed in different ways the volume's version was " +
		"taken. The repository's version of it stays in the history of the branch on the Git host (see " +
		"docs/recovering-from-a-conflict-or-a-rejected-push.md)"
)

// conflictResolvedMessage is the message of Conflict False with ConflictResolved for the policy of the spec. Any policy
// but followLocal is followRemote, the default of the CRD and of the agent, as the pod template spells it.
func conflictResolvedMessage(policy treebindv1alpha1.ConflictPolicy) string {
	sentence := followRemoteResolvedSentence
	if policy == treebindv1alpha1.ConflictPolicyFollowLocal {
		sentence = followLocalResolvedSentence
	}
	return conflictResolvedPhrase + sentence + ". " + readMoreSentence
}

// agentUnreachableMessage is the message of both conditions while AgentUnreachable is True, and once no poll has got a
// report for as long.
var agentUnreachableMessage = fmt.Sprintf("The operator has not been able to read the sync agent's report for %d "+
	"minutes or more, so it does not know what the sync does; AgentUnreachable says why",
	int(statusUnreachableAfter.Minutes()))

// stepPhrases are the beginnings of the message of Synced False, for each check of the agent's report. A check that
// is not here is named by unknownStepPhrase and not by the name that the report gives it.
var stepPhrases = map[string]string{
	preflight.CheckMount:    "The check of the volume's mount failed",
	preflight.CheckWritable: "The check that the volume can be written failed",
	preflight.CheckGitDir:   "The check of the Git directory failed",
	preflight.CheckPOSIX:    "The probe of what the volume does with a file failed",
	checkLock:               "The writer lock of the volume could not be taken",
	checkCheckout:           "The checkout of the repository could not be made",
	checkPull:               "The last pull failed",
	checkChanges:            "The last scan for local changes failed",
	checkCommit:             "The last commit failed",
	checkPush:               "The last push failed",
	checkPullRequest:        "The pull request of the agent's own branch could not be made or kept",
	checkConflict:           unresolvedConflictPhrase,
}

// unknownStepPhrase begins the message of Synced False for a check that this release does not know, as an agent of
// another release can report.
const unknownStepPhrase = "A step of the sync that this release of the operator does not name failed"

// failedStepReasons are the reasons of a step that failed that this release defines, as the API names them and the
// agent spells them, each with the sentence that a message says for it. It is the one list of them: Synced False and
// Conflict True take one of these, and a failed step with any other reason, from an agent of another release, is
// written as SyncFailed. A test holds them to the reasons that the agent gives (docs/adr/0009).
var failedStepReasons = map[string]string{
	// Mount, Writable and GitDir.
	treebindv1alpha1.ReasonMountPathInvalid: "the path where the volume is mounted does not exist, cannot be read or " +
		"is not a directory",
	treebindv1alpha1.ReasonNotMounted: "the path is on the container's own filesystem and not on a mounted volume",
	treebindv1alpha1.ReasonObjectStoreVolume: "the volume is an object store mounted through FUSE, which does not rename " +
		"a file atomically, so the agent writes nothing to it: use a claim of block storage or of a network file system",
	// POSIX.
	treebindv1alpha1.ReasonNoExclusiveCreate: "a second exclusive create of a name on the volume did not fail, and the " +
		"writer lock and Git need it to: use a claim of block storage or of a network file system that does",
	treebindv1alpha1.ReasonNoAtomicRename: "a rename over a file on the volume did not replace it, and Git needs a " +
		"rename that replaces a file atomically: use a claim of block storage or of a network file system that does",
	treebindv1alpha1.ReasonNotWritable:    "the user of the sync agent cannot create a file in the directory",
	treebindv1alpha1.ReasonReadOnlyVolume: "the volume refuses writes",
	treebindv1alpha1.ReasonWriteFailed:    "writing to the volume failed, as for an error of its storage",
	// The checks of the volume, Checkout, Pull, Commit and Push.
	treebindv1alpha1.ReasonInsufficientSpace: "the volume has too little room, so the sync agent does not write: make " +
		"the claim larger or free room on it, and the agent goes on by itself",
	treebindv1alpha1.ReasonGitDirUnsafe: "the Git directory, the state directory or a directory on the way to the " +
		"synced directory is not as the agent keeps it, so Git is not run against it",
	treebindv1alpha1.ReasonTimedOut: "the volume did not answer in time",
	// Lock.
	treebindv1alpha1.ReasonLockFailed: "the volume refused the lock, or the lock is held in a format that a newer " +
		"release wrote",
	// Checkout.
	treebindv1alpha1.ReasonDirectoryNotEmpty: "the directory holds files that are not the branch's, and the agent " +
		"does not write over data it did not put there",
	treebindv1alpha1.ReasonRepositoryMismatch: "the Git directory on the volume is of another repository or follows " +
		"another branch",
	treebindv1alpha1.ReasonBranchNotFound: "the repository has no such branch, or no default branch to follow",
	treebindv1alpha1.ReasonReservedPath:   "the branch has a file where the agent keeps its own state",
	treebindv1alpha1.ReasonCaseCollision: "the branch has names that differ only in case, which the volume holds as " +
		"one file: see the log of the sync pod",
	treebindv1alpha1.ReasonFetchFailed: "the repository could not be asked: the host cannot be reached, its host key " +
		"is not trusted, or the repository does not exist",
	treebindv1alpha1.ReasonAuthenticationFailed: "the Git host did not let the agent in: it refused the token, " +
		"the key or the GitHub App of spec.repository.auth, or asked for a credential that the Treebind does not give it",
	treebindv1alpha1.ReasonCertificateNotTrusted: "the certificate of the Git host is not trusted or does not name " +
		"it: see spec.agent.network.caBundleConfigMapRef, and the log of the sync pod",
	treebindv1alpha1.ReasonHostKeyMismatch: "the key that the Git host offered is not one that known_hosts lists for " +
		"it, because the host changed its key or because something else answers in its place: compare the fingerprint " +
		"in the log of the sync pod with the ones that the host publishes before you change the ConfigMap of " +
		"spec.repository.auth.knownHostsConfigMapRef",
	treebindv1alpha1.ReasonHostKeyUnknown: "ssh knows no key for the Git host and its port: compare the fingerprints of " +
		"the keys that the host offers with the ones that it publishes before you add them to the ConfigMap of " +
		"spec.repository.auth.knownHostsConfigMapRef. A key that changed reads like this too where known_hosts lists " +
		"the host without its port, or trusts it through a certificate authority",
	treebindv1alpha1.ReasonCheckoutFailed: "the checkout could not be made on the volume",
	treebindv1alpha1.ReasonPathNotFound:   "the branch has no directory at spec.repository.path",
	treebindv1alpha1.ReasonPathMismatch: "the checkout was made for another directory of the repository than " +
		"spec.repository.path names, and a checkout is not changed to another",
	// Pull.
	treebindv1alpha1.ReasonBlocked: "the update changes a file that has a local edit, or that an untracked file is " +
		"in the way of",
	treebindv1alpha1.ReasonDiverged: "the volume and the repository each have commits that the other lacks, and a " +
		"Treebind that only pulls has no conflict policy to say which wins",
	treebindv1alpha1.ReasonBranchGone: "the repository has no such branch any more",
	treebindv1alpha1.ReasonTooManyDeletions: "more files would be removed than spec.sync.maxDeletions allows at once, or " +
		"all or nearly all files of the branch",
	treebindv1alpha1.ReasonRefused: "the agent stopped the update itself, as when it could not check the writer lock",
	treebindv1alpha1.ReasonTooManyCommits: "the agent has made as many commits in the last hour as " +
		"spec.commit.maxPerHour allows",
	treebindv1alpha1.ReasonPullFailed: "Git failed on the volume, or the checkout is not what a pull expects",
	treebindv1alpha1.ReasonVerificationFailed: "an update was not applied, or a push was not made, because the commit that it is " +
		"about is not signed by a key that the Treebind lists: see spec.repository.verification, and the log of the sync pod",
	// Changes, Commit and Push.
	treebindv1alpha1.ReasonScanFailed: "the agent could not look for the files that changed on the volume",
	treebindv1alpha1.ReasonCommitFailed: "Git refused the commit, the lock could not be checked, or the volume " +
		"refused a write",
	treebindv1alpha1.ReasonSigningFailed: "the commit cannot be signed: see spec.commit.signing, and the log of the " +
		"sync pod",
	treebindv1alpha1.ReasonNonFastForward: "the repository has commits on the branch that the volume lacks, so the " +
		"push is not a fast-forward",
	treebindv1alpha1.ReasonPushRejected: "the repository refused the push, as for a protected branch, a hook or a rule",
	treebindv1alpha1.ReasonPushFailed: "the push could not be made: the repository did not answer, the volume " +
		"refused, or the lock could not be checked",
	treebindv1alpha1.ReasonPushOutOfScope: "the agent did not push, because a commit that it would send changes a path " +
		"that the Treebind does not sync, and the commits that wait have to be taken off the branch",
	// PullRequest.
	treebindv1alpha1.ReasonPullRequestClosed: "a person closed the pull request of the agent's branch with no merge, and the " +
		"agent opens no other for the same change: a change of a file opens one",
}

// syncFailedSentence is what a message says for a failed step whose reason this release does not define.
const syncFailedSentence = "the agent gave a reason that this release of the operator does not define, as an agent " +
	"of another release can"

// WaitsForRepository says whether a step that failed with the reason, as Synced names it, puts itself right without a
// person, so that Ready can stay True while Synced is False with it (docs/adr/0030). It is the case when the Git host
// did not answer, FetchFailed and PushFailed, and for a Treebind that syncs in both directions also NonFastForward and
// Blocked: the next pull brings the commits that the push lacked, and the next scan commits the local edit that was in
// the way of the update, which the next pull then resolves. A Treebind that only pulls has no scan, so a local edit in
// the way waits for a person there. Every other reason, SyncFailed among them, waits for a person: a file, a branch,
// the volume, a limit of the spec or the repository's rules have to change before the next try can pass.
func WaitsForRepository(reason string, direction treebindv1alpha1.SyncDirection) bool {
	switch reason {
	case treebindv1alpha1.ReasonFetchFailed, treebindv1alpha1.ReasonPushFailed:
		return true
	case treebindv1alpha1.ReasonNonFastForward, treebindv1alpha1.ReasonBlocked:
		return direction == treebindv1alpha1.SyncDirectionBidirectional
	}
	return false
}

// syncStatus is what one poll says of the sync: the Synced and Conflict conditions and the agreement that
// status.lastSyncedCommit and status.lastSyncTime record. A condition that is nil is left as the status has it, and an
// empty lastSyncedCommit leaves both fields as they are: they are never cleared. It also holds the type of the file system
// of the volume, for status.volume.fsType, and an empty one leaves that as it is (docs/adr/0066).
type syncStatus struct {
	synced, conflict, filesLeftOut, gitHostReachable, volumeRoomLow, pullsDelayed *metav1.Condition
	// hookFailed is nil too for a Treebind with no call after a pull.
	hookFailed *metav1.Condition
	// volume is what the report of the current template says of the claim, and effectiveInterval how often the agent pulls
	// (0 for a report that says no floor), for the metrics. said says that this poll says them: a poll that says the sync is
	// Unknown says that they are not known, and a poll that says nothing leaves the metrics.
	volume            *status.Volume
	effectiveInterval time.Duration
	said              bool
	lastSyncedCommit  string
	// lastSyncTime is in whole seconds, as the API server keeps it.
	lastSyncTime *metav1.Time
	fsType       string
	// scanInterval and fileEvents are for status.volume.scanInterval and status.volume.fileEvents, nil and empty to leave
	// each as it is (docs/adr/0079).
	scanInterval *metav1.Duration
	fileEvents   string
}

// syncStatusOf returns what the poll of the agent of treebind says of the sync. report is the agent's report as the
// client accepted it, nil when the poll did not get one; unreachable is the status of the AgentUnreachable condition
// that the same poll makes; unreadFor is how long the polls have got no report, for any reason, since one was read, 0
// for a poll that got one and for a Treebind that has never been read; templateHash is the hash of the pod template that a
// report of the current spec is of, the value of the variable that desiredPodTemplate gives the agent: the template that the
// spec gives, or the one that the StatefulSet keeps for the spec while a change of the operator's own waits
// (expectedTemplateHash).
//
//   - While AgentUnreachable is True, and once no poll has got a report for statusUnreachableAfter, both conditions are
//     Unknown with the reason AgentUnreachable: what they said is no longer known to hold (docs/adr/0015). The second
//     is the case of a sync pod that does not run, whose name does not resolve, and of an operator that cannot make
//     the call, which leave AgentUnreachable Unknown for ever (docs/adr/0040). Otherwise, while AgentUnreachable is
//     Unknown, or when there is no report, nothing changes: the poll says nothing of the sync.
//   - A report of another template than the spec gives, or of none, as from an agent of the release before, says
//     nothing of the sync of this spec: both conditions are Unknown with the reason AgentOutdated, and the agreement it
//     reports is not taken either, because it can be of the repository or the branch of the spec before. Neither is the
//     type of the file system, which can be of the claim of a Treebind that was deleted and made again under its name.
//   - Otherwise the report is of the current spec, and the agreement it reports is taken when its commit is not the one
//     of the status. A report with no agreement, as after a restart of the agent, and one at the commit of the status,
//     as from a pull that found nothing new, change neither field. Synced is False when a step failed, True with InSync
//     when none did and the report has an agreement, and Unknown with SyncPending when it has none yet. Conflict is
//     Unknown whenever Synced is, with its reason, in both directions. Otherwise it is False with NoConflict for a
//     Treebind that only pulls, and what the Conflict check says for one that syncs in both directions: True when a
//     conflict could not be resolved, False with ConflictResolved when the last conflict since the agent started was
//     resolved, and False with NoConflict when none was, or when the agent has not come to the checkout. The type of
//     the file system of the volume is taken from it when status.volume can hold it (fsTypeOfStatus).
//
// Every condition it makes carries the generation of the Treebind: the ones made from the report because the report is
// of the current template, and the Unknown ones because they say what the operator knows of the current spec. A
// condition that it leaves keeps the generation its last write gave it. The commit of the report is a full object name,
// which the client checks before the report gets here.
func syncStatusOf(
	treebind *treebindv1alpha1.Treebind, report *status.Report, unreachable metav1.ConditionStatus,
	unreadFor time.Duration, templateHash string,
) syncStatus {
	generation := treebind.Generation
	switch {
	case unreachable == metav1.ConditionTrue, unreadFor >= statusUnreachableAfter:
		return unknownSyncStatus(treebind, treebindv1alpha1.ReasonAgentUnreachable, agentUnreachableMessage)
	case unreachable == metav1.ConditionUnknown || report == nil:
		return syncStatus{}
	case report.TemplateHash == "" || report.TemplateHash != templateHash:
		// An empty hash of the spec, which no caller passes, matches no report rather than the reports that have none.
		if sidecarMode(treebind) {
			return unknownSyncStatus(treebind, treebindv1alpha1.ReasonAgentOutdated, sidecarOutdatedMessage)
		}
		return unknownSyncStatus(treebind, treebindv1alpha1.ReasonAgentOutdated, agentOutdatedMessage)
	}

	result := syncStatus{fsType: fsTypeOfStatus(report.FSType)}
	if treebind.Spec.Sync.Direction == treebindv1alpha1.SyncDirectionBidirectional {
		result.scanInterval, result.fileEvents = localChangesOfStatus(report.LocalChanges)
	}
	agreedCommit := treebind.Status.LastSyncedCommit
	if agreed := report.LastSynced; agreed.Commit != "" && agreed.Commit != agreedCommit {
		result.lastSyncedCommit, result.lastSyncTime = agreed.Commit, wholeSeconds(agreed.Time)
		agreedCommit = agreed.Commit
	}
	direction := treebind.Spec.Sync.Direction
	// Synced holds a failure that waits for the repository for four tries, and a try is no sooner than the floor.
	synced := syncedConditionOf(report, direction, flooredInterval(syncInterval(treebind), report), agreedCommit, generation)
	conflict := conflictConditionOf(report, direction, treebind.Spec.Sync.ConflictPolicy, synced, generation)
	leftOut := filesLeftOutConditionOf(report, direction, generation)
	reachable := gitHostReachableConditionOf(report, generation, httpsProxyOf(treebind) != "")
	result.synced, result.conflict, result.filesLeftOut, result.gitHostReachable = &synced, &conflict, &leftOut, &reachable
	previous := meta.FindStatusCondition(treebind.Status.Conditions, treebindv1alpha1.ConditionVolumeRoomLow)
	room := volumeRoomLowConditionOf(report, generation, previous)
	result.volumeRoomLow, result.volume, result.said = &room, report.Volume, true
	if report.PullFloorSeconds != nil {
		result.effectiveInterval = flooredInterval(syncInterval(treebind), report)
	}
	delayed := pullsDelayedConditionOf(report, syncInterval(treebind), generation)
	result.pullsDelayed = &delayed
	if postPullOf(treebind) != nil {
		failed := hookFailedConditionOf(report, generation)
		result.hookFailed = &failed
	}
	return result
}

// apply writes what the poll says into the status and reports whether that changed anything, so that the poller
// writes the status only when it did. A condition is set as meta.SetStatusCondition sets it, which moves its
// lastTransitionTime only when its status changes, and the two fields are written only for another commit. The type of
// the file system is written only into a status.volume that is there: the reconcile of the spec makes it and takes it
// away with the claim.
func (s syncStatus) apply(st *treebindv1alpha1.TreebindStatus) bool {
	changed := false
	for _, condition := range []*metav1.Condition{s.synced, s.conflict, s.filesLeftOut, s.gitHostReachable, s.volumeRoomLow,
		s.pullsDelayed, s.hookFailed} {
		if condition != nil {
			changed = meta.SetStatusCondition(&st.Conditions, *condition) || changed
		}
	}
	if s.lastSyncedCommit != "" && s.lastSyncedCommit != st.LastSyncedCommit {
		st.LastSyncedCommit = s.lastSyncedCommit
		st.LastSyncTime = s.lastSyncTime.DeepCopy()
		changed = true
	}
	if s.fsType != "" && st.Volume != nil && s.fsType != st.Volume.FSType {
		st.Volume.FSType = s.fsType
		changed = true
	}
	return s.applyLocalChanges(st.Volume) || changed
}

// applyLocalChanges writes how the agent finds the local changes into status.volume, when there is one, each as the report
// gives it and only when it is one that the CRD takes, and says whether that changed it.
func (s syncStatus) applyLocalChanges(volume *treebindv1alpha1.VolumeStatus) bool {
	if volume == nil {
		return false
	}
	changed := false
	if s.scanInterval != nil && (volume.ScanInterval == nil || *volume.ScanInterval != *s.scanInterval) {
		volume.ScanInterval, changed = s.scanInterval.DeepCopy(), true
	}
	if s.fileEvents != "" && volume.FileEvents != s.fileEvents {
		volume.FileEvents, changed = s.fileEvents, true
	}
	return changed
}

// dropLocalChangesOfPull removes how the local changes are found from status.volume of a Treebind that only pulls, which looks
// for none, and says whether that changed it. The reconcile does it, so that it holds while the sync pod is not yet of the new
// spec.
func dropLocalChangesOfPull(treebind *treebindv1alpha1.Treebind) bool {
	volume := treebind.Status.Volume
	if treebind.Spec.Sync.Direction == treebindv1alpha1.SyncDirectionBidirectional || volume == nil ||
		volume.ScanInterval == nil && volume.FileEvents == "" {
		return false
	}
	volume.ScanInterval, volume.FileEvents = nil, ""
	return true
}

// maxScanInterval is the longest interval that status.volume takes from a report: the agent waits 5 minutes at most today.
const maxScanInterval = 24 * time.Hour

// localChangesOfStatus returns how the agent finds the local changes as status.volume can hold each of them, and nothing for one
// that the report does not say or that the CRD would not take.
func localChangesOfStatus(reported *status.LocalChanges) (interval *metav1.Duration, events string) {
	if reported == nil {
		return nil, ""
	}
	if seconds := reported.ScanIntervalSeconds; seconds > 0 && seconds <= int64(maxScanInterval/time.Second) {
		interval = &metav1.Duration{Duration: time.Duration(seconds) * time.Second}
	}
	switch reported.FileEvents {
	case status.EventsAll, status.EventsThisNodeOnly, status.EventsNone:
		events = reported.FileEvents
	}
	return interval, events
}

// fsTypeOfVolume is the fsType of status.volume, and empty while there is no status.volume.
func fsTypeOfVolume(volume *treebindv1alpha1.VolumeStatus) string {
	if volume == nil {
		return ""
	}
	return volume.FSType
}

// maxFSTypeLength is the most characters of status.volume.fsType that the CRD takes: fuseblk, a dot and a subtype of 255
// bytes (docs/adr/0066).
const maxFSTypeLength = 263

// fsTypeOfStatus returns the type of the file system that a report gives as status.volume.fsType can hold it: printable
// ASCII with no space, of at most maxFSTypeLength characters, as the CRD takes it. It returns nothing for any other, so
// that the write of the status is not refused for what a report holds.
func fsTypeOfStatus(reported string) string {
	if len(reported) > maxFSTypeLength || strings.ContainsFunc(reported, func(c rune) bool { return c < '!' || c > '~' }) {
		return ""
	}
	return reported
}

// unknownSyncStatus is the conditions of the Treebind Unknown with the reason, and no agreement.
func unknownSyncStatus(treebind *treebindv1alpha1.Treebind, reason, message string) syncStatus {
	synced := metav1.Condition{
		Type: treebindv1alpha1.ConditionSynced, Status: metav1.ConditionUnknown,
		Reason: reason, Message: message, ObservedGeneration: treebind.Generation,
	}
	conflict := synced
	conflict.Type = treebindv1alpha1.ConditionConflict
	leftOut := synced
	leftOut.Type = treebindv1alpha1.ConditionFilesLeftOut
	reachable := synced
	reachable.Type = treebindv1alpha1.ConditionGitHostReachable
	room := synced
	room.Type = treebindv1alpha1.ConditionVolumeRoomLow
	delayed := synced
	delayed.Type = treebindv1alpha1.ConditionPullsDelayed
	unknown := syncStatus{synced: &synced, conflict: &conflict, filesLeftOut: &leftOut, gitHostReachable: &reachable, volumeRoomLow: &room,
		pullsDelayed: &delayed, said: true}
	if postPullOf(treebind) != nil {
		failed := synced
		failed.Type = treebindv1alpha1.ConditionHookFailed
		unknown.hookFailed = &failed
	}
	return unknown
}

// wholeSeconds is the time as the status keeps it. metav1.Time is written in whole seconds, so a time with a fraction
// is not equal to itself once it has been through the API server, and writing it as it is would leave the status that
// the poller holds unlike the one that is stored.
func wholeSeconds(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	kept := metav1.NewTime(t.UTC().Truncate(time.Second))
	return &kept
}

// healGrace is how long a step may fail with a reason that waits for the repository before Synced says so: four sync
// intervals, 2 minutes with the default of 30 seconds (docs/adr/0090). The step is tried again about once an interval, less
// often while pulls fail and their wait grows, so a failure that lasts this long has outlived about four tries. In a soak of
// 9.3 days a NonFastForward was over in 16 seconds at the median, 41 at the 99th percentile and 268 at the most, a
// FetchFailed in 49 at the median and 62 at the 90th percentile, and a PushFailed in 115 at the 90th percentile; Synced
// turned False and back about 20 times a day for them, each time with an event. An interval too long to be multiplied gives
// the longest grace there is.
func healGrace(interval time.Duration) time.Duration {
	const tries = 4
	if interval > math.MaxInt64/tries {
		return math.MaxInt64
	}
	return tries * interval
}

// heldAt says of a failed check whether Synced holds its failure in a report made at the time at: whether the check has failed
// with its reason since a time less than grace before at, both by the agent's clock. A check with no since, as from an agent of
// an earlier release, one whose since is after at, as when the clock of the agent was set back, and any check of a report with
// no time are not held, so that a failure that cannot be measured is said at once.
func heldAt(at time.Time, grace time.Duration) func(status.Check) bool {
	return func(check status.Check) bool {
		if check.Since.IsZero() || at.IsZero() || at.Before(check.Since) {
			return false
		}
		return at.Sub(check.Since) < grace
	}
}

// syncedConditionOf is the Synced condition for a report of the current template. interval is spec.sync.interval, as the
// CRD defaults it, and agreedCommit is the commit of status.lastSyncedCommit once this poll has written it.
//
// A step that failed with a reason that waits for the repository is held for healGrace: Synced does not say it while it is
// True without it, as InSync or PullRequestOpen. Before the agent has seen the two agree since it started Synced would say
// SyncPending, that no step has failed, so a failure that is held there is said at once, as it was before.
func syncedConditionOf(
	report *status.Report, direction treebindv1alpha1.SyncDirection, interval time.Duration, agreedCommit string, generation int64,
) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionSynced, ObservedGeneration: generation}
	failedCondition := func(check status.Check, reason string) metav1.Condition {
		condition.Status, condition.Reason = metav1.ConditionFalse, reason
		condition.Message = failureMessage(stepPhrase(check.Name), reason, direction) + ". " +
			agreementSentence(agreedCommit) + ". " + readMoreSentence
		return condition
	}
	if check, reason, failed := failedStep(report.Checks, direction, heldAt(report.Time, healGrace(interval))); failed {
		return failedCondition(check, reason)
	}
	if pullRequestIsOpen(report.Checks) {
		// The commits of the volume wait in a pull request for a person, so the two do not agree until it is merged, and Synced says why
		// and not that they agree or that nothing is known. The number and the address of the pull request are in the check.
		condition.Status, condition.Reason = metav1.ConditionTrue, treebindv1alpha1.ReasonPullRequestOpen
		condition.Message = "No step of the sync failed. The commits of the volume wait in a pull request that a person has to merge, " +
			"and the volume and the repository do not agree until they do. " + agreementSentence(agreedCommit)
		return condition
	}
	if report.LastSynced.Commit != "" {
		condition.Status, condition.Reason = metav1.ConditionTrue, treebindv1alpha1.ReasonInSync
		condition.Message = "No step of the sync failed. " + agreementSentence(agreedCommit)
		return condition
	}
	if check, reason, failed := failedStep(report.Checks, direction, nil); failed {
		return failedCondition(check, reason)
	}
	condition.Status, condition.Reason, condition.Message =
		metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, syncPendingMessage
	return condition
}

// failedStep returns the failed check that Synced takes its reason from, with the reason as Synced names it, and false
// when no check failed. It is the first that failed in the order of the report, which is the order of the steps, except
// that a reason that waits for a person comes before one that waits for the repository: Ready acts on the reason of
// Synced, and a Git host that does not answer must not hide a file that a person has to move. The Conflict check is a
// step like the others, so a conflict that could not be resolved keeps its reason while a later pull fails for the
// host. A failure that waits for the repository is passed over when held says that it is held, and held is nil for none.
func failedStep(
	checks []status.Check, direction treebindv1alpha1.SyncDirection, held func(status.Check) bool,
) (status.Check, string, bool) {
	var first status.Check
	var firstReason string
	for _, check := range checks {
		if check.Outcome != string(preflight.Failed) {
			continue
		}
		reason := knownReason(check.Reason)
		if !WaitsForRepository(reason, direction) {
			return check, reason, true
		}
		if held != nil && held(check) {
			continue
		}
		if firstReason == "" {
			first, firstReason = check, reason
		}
	}
	return first, firstReason, firstReason != ""
}

// pullRequestIsOpen says whether the agent's check of the pull request passed with the reason that says the pull request waits.
func pullRequestIsOpen(checks []status.Check) bool {
	return slices.ContainsFunc(checks, func(check status.Check) bool {
		return check.Name == checkPullRequest && check.Outcome == string(preflight.Passed) &&
			check.Reason == treebindv1alpha1.ReasonPullRequestOpen
	})
}

// knownReason is the reason of a failed step as the conditions name it: the agent's when this release defines it, and
// SyncFailed otherwise, so that the operator writes no reason it did not define.
func knownReason(reason string) string {
	if _, known := failedStepReasons[reason]; known {
		return reason
	}
	return treebindv1alpha1.ReasonSyncFailed
}

// stepPhrase begins the message of Synced False for the check.
func stepPhrase(check string) string {
	if phrase, known := stepPhrases[check]; known {
		return phrase
	}
	return unknownStepPhrase
}

// failureMessage is the phrase of the step, the sentence of the reason and, for a reason that waits for the repository,
// that the agent tries again by itself.
func failureMessage(phrase, reason string, direction treebindv1alpha1.SyncDirection) string {
	sentence, known := failedStepReasons[reason]
	if !known {
		sentence = syncFailedSentence
	}
	message := phrase + ": " + sentence
	if WaitsForRepository(reason, direction) {
		message += ". " + retriesSentence
	}
	return message
}

// agreementSentence says at which commit the volume and the repository last agreed, as the status records it.
func agreementSentence(commit string) string {
	if commit == "" {
		return "The operator has not seen the volume and the repository agree yet"
	}
	if len(commit) > shortCommitLength {
		commit = commit[:shortCommitLength]
	}
	return "The volume and the repository last agreed at commit " + commit
}

// conflictConditionOf is the Conflict condition for a report of the current template, with the Synced condition that
// the same report makes. policy is spec.sync.conflictPolicy, which the message of a resolved conflict is chosen by.
func conflictConditionOf(
	report *status.Report, direction treebindv1alpha1.SyncDirection, policy treebindv1alpha1.ConflictPolicy,
	synced metav1.Condition, generation int64,
) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionConflict, ObservedGeneration: generation}
	set := func(value metav1.ConditionStatus, reason, message string) metav1.Condition {
		condition.Status, condition.Reason, condition.Message = value, reason, message
		return condition
	}
	if synced.Status == metav1.ConditionUnknown {
		return set(metav1.ConditionUnknown, synced.Reason, synced.Message)
	}
	if direction != treebindv1alpha1.SyncDirectionBidirectional {
		return set(metav1.ConditionFalse, treebindv1alpha1.ReasonNoConflict, pullOnlyMessage)
	}

	var check *status.Check
	for i := range report.Checks {
		if report.Checks[i].Name == checkConflict {
			check = &report.Checks[i]
			break
		}
	}
	switch {
	case check == nil:
		// The checks of the volume failed, and the agent has not come to the checkout since it started.
	case check.Outcome == string(preflight.Failed):
		reason := knownReason(check.Reason)
		return set(metav1.ConditionTrue, reason, failureMessage(unresolvedConflictPhrase, reason, direction)+". "+
			readMoreSentence)
	case check.Outcome == string(preflight.Passed) && check.Reason == treebindv1alpha1.ReasonConflictResolved:
		return set(metav1.ConditionFalse, treebindv1alpha1.ReasonConflictResolved, conflictResolvedMessage(policy))
	}
	// Skipped, which the check is until a conflict is resolved, or absent.
	return set(metav1.ConditionFalse, treebindv1alpha1.ReasonNoConflict, noConflictMessage)
}
