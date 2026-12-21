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
)

func TestARefusedCertificateIsAReasonThatWaitsForAPersonAndSaysWhatToDo(t *testing.T) {
	const reason = treebindv1alpha1.ReasonCertificateNotTrusted
	for _, direction := range []treebindv1alpha1.SyncDirection{pullOnly, bidirectional} {
		if WaitsForRepository(reason, direction) {
			t.Errorf("%s: Ready would stay True while a person has to name the authority", direction)
		}
		for _, name := range []string{app.CheckCheckout, app.CheckPull, app.CheckPush} {
			failed := failedCheck(name, reason)
			failed.Message = "the words of the host"

			got := syncedConditionOf(syncReport(direction, commitOne, failed), direction, testSyncInterval, commitOne, syncGeneration)

			if got.Status != metav1.ConditionFalse || got.Reason != reason {
				t.Errorf("%s, %s: Synced = %s %s", direction, name, got.Status, got.Reason)
			}
			for _, want := range []string{
				"certificate of the Git host", "spec.agent.network.caBundleConfigMapRef", "log of the sync pod",
			} {
				if !strings.Contains(got.Message, want) {
					t.Errorf("the message %q does not say %q", got.Message, want)
				}
			}
			if strings.Contains(got.Message, "the words of the host") {
				t.Errorf("the message %q holds text of the agent", got.Message)
			}
		}
	}
}
