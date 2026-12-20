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
	"errors"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
)

const volumeClaim = "grafana-data"

// storageClass is the storage class of a claim of the tests of status.volume, and csiDriver the driver of a volume.
const (
	storageClass = "standard"
	csiDriver    = "ebs.csi.aws.com"
)

// asksForBlock is what the message of BlockVolume says of the claim.
const asksForBlock = "asks for volumeMode Block"

// claimWith is a claim of the name volumeClaim that was read and asks for the access modes.
func claimWith(modes ...corev1.PersistentVolumeAccessMode) claimVerdict {
	return claimVerdict{name: volumeClaim, read: true, found: true, modes: modes}
}

// blockClaimWith is a claim like claimWith that asks for volumeMode Block.
func blockClaimWith(modes ...corev1.PersistentVolumeAccessMode) claimVerdict {
	claim := claimWith(modes...)
	claim.block = true
	return claim
}

// sidecarClaimWith is a claim that the Treebind in sidecar mode asks for, with the access modes.
func sidecarClaimWith(modes ...corev1.PersistentVolumeAccessMode) claimVerdict {
	claim := claimWith(modes...)
	claim.sidecar = true
	return claim
}

func TestClaimRefusal(t *testing.T) {
	tests := []struct {
		name   string
		claim  claimVerdict
		reason string
		says   []string
	}{
		{"ReadWriteOnce", claimWith(corev1.ReadWriteOnce), "", nil},
		{"ReadWriteMany", claimWith(corev1.ReadWriteMany), "", nil},
		{"ReadWriteOnce and ReadOnlyMany", claimWith(corev1.ReadOnlyMany, corev1.ReadWriteOnce), "", nil},
		{"ReadWriteMany and ReadOnlyMany", claimWith(corev1.ReadWriteMany, corev1.ReadOnlyMany), "", nil},
		{"no access mode, which says nothing", claimWith(), "", nil},
		{"ReadOnlyMany alone", claimWith(corev1.ReadOnlyMany), treebindv1alpha1.ReasonReadOnlyClaim,
			[]string{volumeClaim, string(corev1.ReadOnlyMany), "ReadWriteOnce or ReadWriteMany"}},
		{"ReadWriteOncePod alone", claimWith(corev1.ReadWriteOncePod), treebindv1alpha1.ReasonReadWriteOncePodClaim,
			[]string{volumeClaim, string(corev1.ReadWriteOncePod), "only one pod", "spec.placement.mode sidecar"}},
		{"ReadWriteOncePod alone, for a sidecar, which is the one pod that uses it", sidecarClaimWith(corev1.ReadWriteOncePod), "", nil},
		{"ReadOnlyMany alone, for a sidecar, is still read-only", sidecarClaimWith(corev1.ReadOnlyMany),
			treebindv1alpha1.ReasonReadOnlyClaim, []string{volumeClaim, string(corev1.ReadOnlyMany)}},
		{"volumeMode Block, for a sidecar, is still not a directory", func() claimVerdict {
			claim := blockClaimWith(corev1.ReadWriteOncePod)
			claim.sidecar = true
			return claim
		}(), treebindv1alpha1.ReasonBlockVolume, []string{asksForBlock}},
		{"a claim that is not there", claimVerdict{name: volumeClaim, read: true}, treebindv1alpha1.ReasonClaimNotFound,
			[]string{volumeClaim, "not there", "30 seconds"}},
		{"a claim of volumeMode Block", blockClaimWith(corev1.ReadWriteOnce), treebindv1alpha1.ReasonBlockVolume,
			[]string{volumeClaim, asksForBlock, "no file system", "files", "volumeMode Filesystem"}},
		{"volumeMode Block comes before the access modes", blockClaimWith(corev1.ReadWriteOncePod),
			treebindv1alpha1.ReasonBlockVolume, []string{asksForBlock}},
		{"volumeMode Block with ReadOnlyMany alone", blockClaimWith(corev1.ReadOnlyMany),
			treebindv1alpha1.ReasonBlockVolume, []string{asksForBlock}},
		{"a claim that was not read, as without a reader", claimVerdict{name: volumeClaim}, "", nil},
		{"a claim that could not be read", claimVerdict{name: volumeClaim, read: true, err: errors.New("timeout")}, "", nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reason, message := test.claim.refusal()

			if reason != test.reason {
				t.Errorf("refusal() = %q, want %q", reason, test.reason)
			}
			for _, want := range test.says {
				if !strings.Contains(message, want) {
					t.Errorf("the message %q does not contain %q", message, want)
				}
			}
		})
	}
}

// quantityOf is the quantity that the text says, for a pointer to it.
func quantityOf(text string) *resource.Quantity {
	quantity := resource.MustParse(text)
	return &quantity
}

func TestVolumeStatusOfTheClaim(t *testing.T) {
	// A status.volume that a pass before wrote.
	written := func() *treebindv1alpha1.VolumeStatus {
		return &treebindv1alpha1.VolumeStatus{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			StorageClassName: new("nfs"),
			Capacity:         quantityOf("5Gi"),
		}
	}
	bound := claimWith(corev1.ReadWriteOnce)
	bound.storageClassName, bound.capacity = new(storageClass), quantityOf("10Gi")
	unbound := claimWith(corev1.ReadWriteOnce)
	unbound.storageClassName = new(storageClass)
	noClass := claimWith(corev1.ReadWriteOnce)
	noClass.storageClassName = new("")
	twice := claimWith(corev1.ReadWriteOnce, corev1.ReadOnlyMany, corev1.ReadWriteOnce)
	twice.capacity = quantityOf("1Gi")
	// typed is a status.volume that the status poller has written the type of the file system into.
	typed := written()
	typed.FSType = fsNFS4
	tests := []struct {
		name    string
		claim   claimVerdict
		before  *treebindv1alpha1.VolumeStatus
		want    *treebindv1alpha1.VolumeStatus
		changed bool
	}{
		{"a bound claim", bound, nil, &treebindv1alpha1.VolumeStatus{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: new(storageClass), Capacity: quantityOf("10Gi"),
		}, true},
		{"a claim that is not bound has no capacity", unbound, written(), &treebindv1alpha1.VolumeStatus{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: new(storageClass),
		}, true},
		{"a claim that names no storage class, and lists a mode twice", twice, nil, &treebindv1alpha1.VolumeStatus{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany},
			Capacity:    quantityOf("1Gi"),
		}, true},
		{"the same claim, whose size is written another way", bound, &treebindv1alpha1.VolumeStatus{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: new(storageClass), Capacity: quantityOf("10240Mi"),
		}, &treebindv1alpha1.VolumeStatus{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: new(storageClass), Capacity: quantityOf("10240Mi"),
		}, false},
		{"a claim that names the empty class, which binds only to a volume without one", noClass, nil,
			&treebindv1alpha1.VolumeStatus{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: new(""),
			}, true},
		{"a claim of volumeMode Block, which is refused, is described too", blockClaimWith(corev1.ReadWriteOnce), nil,
			&treebindv1alpha1.VolumeStatus{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}}, true},
		{"a pass keeps the type of the file system, which the status poller writes", bound, typed,
			&treebindv1alpha1.VolumeStatus{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: new(storageClass), Capacity: quantityOf("10Gi"), FSType: fsNFS4,
			}, true},
		{"a claim that is not bound yet has no type of a file system, which is of a claim that it replaced",
			func() claimVerdict {
				claim := unbound
				claim.phase = corev1.ClaimPending
				return claim
			}(), typed, &treebindv1alpha1.VolumeStatus{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: new(storageClass),
			}, true},
		{"nor has a claim of volumeMode Block", blockClaimWith(corev1.ReadWriteOnce), typed,
			&treebindv1alpha1.VolumeStatus{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}}, true},
		{"a claim that is gone", claimVerdict{name: volumeClaim, read: true}, written(), nil, true},
		{"no claim, as before", claimVerdict{name: volumeClaim, read: true}, nil, nil, false},
		{"a claim that could not be read keeps what was found", claimVerdict{
			name: volumeClaim, read: true, err: errors.New("timeout"),
		}, written(), written(), false},
		{"a claim that was not read, as without a reader, keeps it too", claimVerdict{name: volumeClaim}, written(),
			written(), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := &treebindv1alpha1.TreebindStatus{Volume: test.before}

			changed := setVolumeStatus(status, test.claim, driverVerdict{known: true})

			if changed != test.changed {
				t.Errorf("setVolumeStatus() = %t, want %t", changed, test.changed)
			}
			if !reflect.DeepEqual(status.Volume, test.want) {
				t.Errorf("status.volume is %+v, want %+v", status.Volume, test.want)
			}
		})
	}
}

// syncedOf is a Synced condition of the generation with the status and the reason.
func syncedOf(status metav1.ConditionStatus, reason string, generation int64) *metav1.Condition {
	return &metav1.Condition{
		Type: treebindv1alpha1.ConditionSynced, Status: status, Reason: reason, Message: "what Synced says",
		ObservedGeneration: generation,
	}
}

func TestVolumeReadyCondition(t *testing.T) {
	const generation = 4
	normal := claimWith(corev1.ReadWriteOnce)
	tests := []struct {
		name   string
		claim  claimVerdict
		kept   bool
		synced *metav1.Condition
		status metav1.ConditionStatus
		reason string
		says   []string
	}{
		{"a claim that is refused, whatever Synced says", claimWith(corev1.ReadOnlyMany), false,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonReadOnlyClaim, []string{string(corev1.ReadOnlyMany)}},
		{"a claim of volumeMode Block, whatever Synced says", blockClaimWith(corev1.ReadWriteOnce), false,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonBlockVolume, []string{asksForBlock}},
		{"a refused claim whose sync objects are kept says so", claimWith(corev1.ReadWriteOncePod), true,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonReadWriteOncePodClaim, []string{"kept", "upgrade"}},
		{"a claim that cannot be read", claimVerdict{name: volumeClaim, read: true, err: errors.New("etcd is slow")}, false,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonClaimUnreadable, []string{volumeClaim}},
		{"a check of the volume that failed", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonNotWritable, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonNotWritable, []string{"cannot create a file", readMoreSentence}},
		{"an object store", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonObjectStoreVolume, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonObjectStoreVolume, []string{"object store"}},
		{"a probe that found no atomic rename", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonNoAtomicRename, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonNoAtomicRename, nil},
		{"a full volume, whichever step found it", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonInsufficientSpace, generation),
			metav1.ConditionFalse, treebindv1alpha1.ReasonInsufficientSpace, nil},
		{"a step after the checks that failed for another cause", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonPushRejected, generation),
			metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked, nil},
		{"a sync that agrees", normal, false,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked, []string{"checks of the volume passed"}},
		{"a reason that this release does not define", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonSyncFailed, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncFailed, []string{"does not define"}},
		{"a start that has not got past the checks yet", normal, false,
			syncedOf(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, []string{"checks of the volume"}},
		{"an agent that cannot be read", normal, false,
			syncedOf(metav1.ConditionUnknown, treebindv1alpha1.ReasonAgentUnreachable, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonAgentUnreachable, []string{"what Synced says"}},
		{"an agent of another template", normal, false,
			syncedOf(metav1.ConditionUnknown, treebindv1alpha1.ReasonAgentOutdated, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonAgentOutdated, nil},
		{"no report yet", normal, false,
			syncedOf(metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport, generation),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport, nil},
		{"no Synced at all", normal, false, nil,
			metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport, nil},
		{"a Synced of the spec before, which says nothing of this one", normal, false,
			syncedOf(metav1.ConditionFalse, treebindv1alpha1.ReasonNotWritable, generation-1),
			metav1.ConditionUnknown, treebindv1alpha1.ReasonAwaitingAgentReport, nil},
		{"a claim that was not read, as without a reader, leaves it to Synced", claimVerdict{name: volumeClaim}, false,
			syncedOf(metav1.ConditionTrue, treebindv1alpha1.ReasonInSync, generation),
			metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := volumeReadyCondition(test.claim, test.kept, test.synced, generation)

			if got.Type != treebindv1alpha1.ConditionVolumeReady || got.Status != test.status || got.Reason != test.reason {
				t.Errorf("volumeReadyCondition() = %s %s %s, want %s %s", got.Type, got.Status, got.Reason, test.status,
					test.reason)
			}
			if got.ObservedGeneration != generation {
				t.Errorf("the condition is of generation %d, want %d", got.ObservedGeneration, generation)
			}
			if got.Message == "" {
				t.Error("the condition has no message")
			}
			for _, want := range test.says {
				if !strings.Contains(got.Message, want) {
					t.Errorf("the message %q does not contain %q", got.Message, want)
				}
			}
		})
	}
}

// The reasons of VolumeReady False that come from the agent are the reasons of the checks of the volume, those that the
// package preflight gives, and no others: a reason that is added to a check of the volume is a reason of VolumeReady too.
func TestTheReasonsOfTheVolumeAreThoseOfTheChecksOfTheVolume(t *testing.T) {
	ofTheChecks := map[string]bool{}
	for reason, constants := range agentReasons(t) {
		for _, constant := range constants {
			if strings.HasPrefix(constant, "preflight.") && reason != preflight.ReasonNotChecked {
				ofTheChecks[reason] = true
			}
		}
	}
	for reason := range ofTheChecks {
		if !volumeReasons[reason] {
			t.Errorf("a check of the volume fails with %q, and VolumeReady does not take it", reason)
		}
	}
	for reason := range volumeReasons {
		if !ofTheChecks[reason] {
			t.Errorf("VolumeReady takes %q, which no check of the volume gives", reason)
		}
		if _, defined := failedStepReasons[reason]; !defined {
			t.Errorf("VolumeReady takes %q, which Synced does not define", reason)
		}
	}
}

// The reasons that the operator gives VolumeReady of its own are not reasons of a step of the agent, so that a user who
// matches on one can tell the claim from the volume.
func TestTheReasonsOfTheClaimAreTheOperatorsOwn(t *testing.T) {
	for _, reason := range []string{
		treebindv1alpha1.ReasonVolumeChecked, treebindv1alpha1.ReasonClaimNotFound, treebindv1alpha1.ReasonReadOnlyClaim,
		treebindv1alpha1.ReasonReadWriteOncePodClaim, treebindv1alpha1.ReasonBlockVolume,
		treebindv1alpha1.ReasonClaimUnreadable, treebindv1alpha1.ReasonVolumeNotReady,
	} {
		if _, listed := failedStepReasons[reason]; listed {
			t.Errorf("the operator's reason %q is also the reason of a step of the agent", reason)
		}
	}
}

func TestReadyOfAVolumeThatIsNotReady(t *testing.T) {
	volume := metav1.Condition{
		Type: treebindv1alpha1.ConditionVolumeReady, Status: metav1.ConditionFalse,
		Reason: treebindv1alpha1.ReasonReadOnlyClaim,
	}

	t.Run("a sync pod that is not ready", func(t *testing.T) {
		ready := metav1.Condition{
			Type: treebindv1alpha1.ConditionReady, Status: metav1.ConditionFalse,
			Reason: treebindv1alpha1.ReasonSyncPodNotReady, Message: "0 of 1 sync pods ready", ObservedGeneration: 3,
		}

		got := volumeNotReadyCondition(ready, volume)

		if got.Status != metav1.ConditionFalse || got.Reason != treebindv1alpha1.ReasonVolumeNotReady ||
			got.ObservedGeneration != 3 {
			t.Errorf("volumeNotReadyCondition() = %+v", got)
		}
		if got.Message != "0 of 1 sync pods ready, and VolumeReady is False: ReadOnlyClaim" {
			t.Errorf("the message is %q", got.Message)
		}
	})

	t.Run("no sync pod, because the claim is refused", func(t *testing.T) {
		got := refusedReadyCondition(volume, 3)

		if got.Type != treebindv1alpha1.ConditionReady || got.Status != metav1.ConditionFalse ||
			got.Reason != treebindv1alpha1.ReasonVolumeNotReady || got.ObservedGeneration != 3 {
			t.Errorf("refusedReadyCondition() = %+v", got)
		}
		if got.Message != "No sync pod is made while VolumeReady is False: ReadOnlyClaim" {
			t.Errorf("the message is %q", got.Message)
		}
	})
}

func TestVolumeEventsOf(t *testing.T) {
	volume := func(status metav1.ConditionStatus, reason string) []metav1.Condition {
		return []metav1.Condition{{
			Type: treebindv1alpha1.ConditionVolumeReady, Status: status, Reason: reason, Message: "the volume",
		}}
	}
	notWritable := volume(metav1.ConditionFalse, treebindv1alpha1.ReasonNotWritable)
	checked := volume(metav1.ConditionTrue, treebindv1alpha1.ReasonVolumeChecked)
	pending := volume(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending)
	tests := []struct {
		name          string
		before, after []metav1.Condition
		eventType     string
		reason        string
	}{
		{"to False from nothing", nil, notWritable, corev1.EventTypeWarning, treebindv1alpha1.ReasonNotWritable},
		{"to False from True", checked, notWritable, corev1.EventTypeWarning, treebindv1alpha1.ReasonNotWritable},
		{"to another reason while False", volume(metav1.ConditionFalse, treebindv1alpha1.ReasonReadOnlyVolume),
			notWritable, corev1.EventTypeWarning, treebindv1alpha1.ReasonNotWritable},
		{"back to True from False", notWritable, checked, corev1.EventTypeNormal, treebindv1alpha1.ReasonVolumeChecked},
		{"to True from Unknown, as after every start, as Synced does", pending, checked, corev1.EventTypeNormal,
			treebindv1alpha1.ReasonVolumeChecked},
		// The first pass of an operator that is upgraded finds no VolumeReady on a Treebind that has been in sync for a day,
		// and says that it is True: that is the upgrade and not a change, and a cluster of a hundred would have a hundred.
		{"to True from nothing, as after an upgrade of the operator", nil, checked, "", ""},
		{"to Unknown from False", notWritable, pending, "", ""},
		{"to Unknown", checked, pending, "", ""},
		{"no change", notWritable, notWritable, "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			events := volumeEventsOf(test.before, test.after)

			if test.eventType == "" {
				if len(events) != 0 {
					t.Errorf("volumeEventsOf() = %+v, want none", events)
				}
				return
			}
			if len(events) != 1 {
				t.Fatalf("volumeEventsOf() = %+v, want one", events)
			}
			event := events[0]
			if event.eventType != test.eventType || event.reason != test.reason ||
				event.condition != treebindv1alpha1.ConditionVolumeReady {
				t.Errorf("the event is %+v", event)
			}
			if !strings.HasPrefix(event.note, "VolumeReady is ") || !strings.HasSuffix(event.note, ": the volume") {
				t.Errorf("the note is %q", event.note)
			}
		})
	}
}
