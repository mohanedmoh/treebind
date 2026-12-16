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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// The lines of VolumeRoomLow (docs/adr/0074): the condition turns True when less than 10% of the claim is free, and False again
// when 12% or more is, so that a claim that is at the line does not make the condition and its events flap. Between the two it
// keeps what it said.
const (
	roomLowBelowPercent   = 10
	roomEnoughFromPercent = 12
)

// The messages of VolumeRoomLow are fixed sentences without a number that drifts: the status is written when the condition
// changes, and not at every poll, and the numbers are in the metrics (docs/adr/0037, docs/adr/0054).
const (
	roomLowMessage = "The claim has little room left: less than 10% of it was free, and it is not 12% free again. The sync stops " +
		"when 4 MiB are left, and so may your application. Make the claim larger or free room on it. The sync agent measures again " +
		"at every pull, and the metrics have the numbers"
	roomEnoughMessage = "The claim has 10% or more of its room free"
	roomUnsaidMessage = "The sync agent has not said how much room the claim has, or the file system of the claim does not say its size"
)

// maxCounted is the size that the comparison below counts exactly: a file system can say a size that is nearly the largest
// int64, and times 100 that would wrap around.
const maxCounted = 1 << 52

// volumeRoomLowConditionOf is the VolumeRoomLow condition for a report of the current template. previous is the condition that
// the Treebind has now, nil when it has none: it is what the room has to come back to be 12% for the condition to turn False
// when it was True. A report with no volume, one that says a size of zero, or numbers that no file system gives (a negative size
// or free room, or more free than the size) says nothing, and the condition is Unknown.
func volumeRoomLowConditionOf(report *status.Report, generation int64, previous *metav1.Condition) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionVolumeRoomLow, ObservedGeneration: generation}
	volume := report.Volume
	if volume == nil || volume.SizeBytes <= 0 || volume.FreeBytes < 0 || volume.FreeBytes > volume.SizeBytes {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, roomUnsaidMessage
		return condition
	}
	size, free := volume.SizeBytes, volume.FreeBytes
	for size > maxCounted {
		size, free = size>>1, free>>1
	}
	low := free*100 < size*roomLowBelowPercent
	if previous != nil && previous.Status == metav1.ConditionTrue {
		low = free*100 < size*roomEnoughFromPercent
	}
	if low {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionTrue, treebindv1alpha1.ReasonRoomLow, roomLowMessage
		return condition
	}
	condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, treebindv1alpha1.ReasonRoomEnough, roomEnoughMessage
	return condition
}
