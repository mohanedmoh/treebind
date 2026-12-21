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

func TestARefusedHostKeyIsAReasonThatWaitsForAPersonAndSaysWhatToDo(t *testing.T) {
	says := map[string][]string{
		treebindv1alpha1.ReasonHostKeyMismatch: {
			"not one that known_hosts lists", "log of the sync pod", "compare", "knownHostsConfigMapRef",
		},
		treebindv1alpha1.ReasonHostKeyUnknown: {
			"knows no key for the Git host and its port", "compare", "knownHostsConfigMapRef", "A key that changed reads like this too",
		},
	}
	for reason, wants := range says {
		for _, direction := range []treebindv1alpha1.SyncDirection{pullOnly, bidirectional} {
			if WaitsForRepository(reason, direction) {
				t.Errorf("%s, %s: Ready would stay True while a person has to change known_hosts", reason, direction)
			}
			for _, name := range []string{app.CheckCheckout, app.CheckPull, app.CheckPush} {
				failed := failedCheck(name, reason)
				failed.Message = "the words of the host, with SHA256:from-the-agent"
				report := syncReport(direction, commitOne, failed)

				got := syncedConditionOf(report, direction, testSyncInterval, commitOne, syncGeneration)

				if got.Status != metav1.ConditionFalse || got.Reason != reason {
					t.Errorf("%s, %s, %s: Synced = %s %s", reason, direction, name, got.Status, got.Reason)
				}
				for _, want := range wants {
					if !strings.Contains(got.Message, want) {
						t.Errorf("%s: the message %q does not say %q", reason, got.Message, want)
					}
				}
				if strings.Contains(got.Message, "SHA256:") {
					t.Errorf("%s: the message %q holds text of the agent", reason, got.Message)
				}
			}
		}
	}
}
