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
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/app"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
)

func TestAVolumeWithoutRoomIsAReasonOfItsOwnThatWaitsForAPerson(t *testing.T) {
	for _, direction := range []treebindv1alpha1.SyncDirection{pullOnly, bidirectional} {
		if WaitsForRepository(treebindv1alpha1.ReasonInsufficientSpace, direction) {
			t.Errorf("%s: Ready would stay True on a volume that has no room", direction)
		}
		for _, name := range []string{preflight.CheckWritable, app.CheckCheckout, app.CheckPull} {
			report := syncReport(direction, commitOne, failedCheck(name, "InsufficientSpace"))

			got := syncedConditionOf(report, direction, testSyncInterval, commitOne, syncGeneration)

			if got.Status != metav1.ConditionFalse || got.Reason != "InsufficientSpace" ||
				!strings.Contains(got.Message, "the volume has too little room") ||
				!strings.Contains(got.Message, "make the claim larger or free room on it") {
				t.Errorf("%s, %s: Synced = %s %s %q", direction, name, got.Status, got.Reason, got.Message)
			}
		}
	}
}
