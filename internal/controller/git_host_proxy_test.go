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
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/reach"
)

// proxiedReachCondition is GitHostReachable for a report of a Treebind that has a proxy, or none.
func proxiedReachCondition(t *testing.T, proxy string, check string) metav1.Condition {
	t.Helper()
	treebind := syncTreebind(bidirectional, treebindv1alpha1.TreebindStatus{})
	if proxy != "" {
		treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: &treebindv1alpha1.NetworkSpec{HTTPSProxy: proxy}}
	}
	report := reachReport(reachCheck(preflight.Failed, check))
	syncStatusOf(treebind, report, no, 0, hashOfSpec).apply(&treebind.Status)
	return reachCondition(t, treebind.Status.Conditions)
}

func TestGitHostReachableNamesTheProxyForATreebindThatHasOne(t *testing.T) {
	for _, reason := range []string{
		reach.ReasonHostNotResolved, reach.ReasonConnectionRefused, reach.ReasonNetworkUnreachable,
		reach.ReasonConnectionTimedOut, reach.ReasonProxyRefused,
	} {
		t.Run(reason, func(t *testing.T) {
			got := proxiedReachCondition(t, testProxyAddress, reason)

			want := proxyUnreachableSentences[reason] + ". " + reachRetrySentence + ". " + readMoreSentence
			if got.Status != metav1.ConditionFalse || got.Reason != reason || got.Message != want {
				t.Errorf("condition = %s %s %q\nwant False %s %q", got.Status, got.Reason, got.Message, reason, want)
			}
			if !strings.Contains(got.Message, "proxy") {
				t.Errorf("the message %q does not say the proxy", got.Message)
			}
			// Neither the proxy nor the host, nor the words of the agent or of the proxy.
			for _, text := range []string{agentText, "git.internal.example", "10.1.2.3", "proxy.corp.example", "3128"} {
				if strings.Contains(got.Message, text) {
					t.Errorf("the message %q holds %q", got.Message, text)
				}
			}
		})
	}
}

func TestGitHostReachableSaysTheHostForATreebindWithNoProxy(t *testing.T) {
	for _, reason := range []string{
		reach.ReasonHostNotResolved, reach.ReasonConnectionRefused, reach.ReasonNetworkUnreachable, reach.ReasonConnectionTimedOut,
	} {
		got := proxiedReachCondition(t, "", reason)
		want := unreachableSentences[reason] + ". " + reachRetrySentence + ". " + readMoreSentence
		if got.Reason != reason || got.Message != want || strings.Contains(got.Message, "proxy") {
			t.Errorf("%s: condition = %s %q, want the sentence of the host, which does not say proxy", reason, got.Reason, got.Message)
		}
	}
	// A Treebind with no proxy has no proxy to refuse: a reason of an agent that is not the one of this Treebind is one
	// that this release does not know.
	got := proxiedReachCondition(t, "", reach.ReasonProxyRefused)
	if got.Reason != treebindv1alpha1.ReasonOtherReason || got.Message != otherUnreachableSentence+". "+reachRetrySentence+". "+readMoreSentence {
		t.Errorf("ProxyRefused without a proxy: %s %q, want OtherReason", got.Reason, got.Message)
	}
}

func TestEveryReasonOfTheProbeThroughAProxyHasASentenceThatSaysTheProxy(t *testing.T) {
	if len(proxyUnreachableSentences) != len(unreachableSentences)+1 {
		t.Errorf("%d sentences for a proxy, want one for each of the %d causes of a host and ProxyRefused",
			len(proxyUnreachableSentences), len(unreachableSentences))
	}
	for reason := range unreachableSentences {
		if proxyUnreachableSentences[reason] == "" || proxyUnreachableSentences[reason] == unreachableSentences[reason] {
			t.Errorf("%s has no sentence of its own for a Treebind with a proxy", reason)
		}
	}
	if treebindv1alpha1.ReasonProxyRefused != reach.ReasonProxyRefused {
		t.Errorf("the API spells the reason %q, the agent %q", treebindv1alpha1.ReasonProxyRefused, reach.ReasonProxyRefused)
	}
}
