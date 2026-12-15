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
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const (
	reachUnsaidMessage = "The sync agent has not said whether the Git host answers: no call to the host has ended " +
		"since the agent started, its probe of the host could not tell, or it is of a release that does not say"
	reachableMessage = "The Git host answered the sync agent's last call to it, or a probe of the host opened a " +
		"connection after a call that failed. Synced says whether the sync works"
	reachRetrySentence = "The sync agent probes the host again after the next call to it that fails, and a call " +
		"that gets an answer makes this True"
	otherUnreachableSentence = "The sync agent found that the Git host cannot be reached, for a cause that this " +
		"release of the operator does not know"
)

// unreachableSentences are the reasons of a host that the probe could not reach that this release knows, as the agent
// spells them, each with the sentence that the message says for it. A reason that is not here, from an agent of another
// release, is written as OtherReason. A test holds them to the reasons of the probe.
var unreachableSentences = map[string]string{
	treebindv1alpha1.ReasonHostNotResolved: "The name of the Git host did not resolve in the sync pod: DNS gave no " +
		"answer in time, answered with an error, or said that there is no such name. A network policy that keeps the " +
		"sync pod from the cluster's DNS, or a host in spec.repository.url that does not exist, does this",
	treebindv1alpha1.ReasonConnectionRefused: "A connection to the port of the Git host was refused: nothing listens " +
		"on it at the address that its name resolved to. A port in spec.repository.url that is not the host's, or a " +
		"host that is down, does this",
	treebindv1alpha1.ReasonNetworkUnreachable: "The sync pod has no route to the address of the Git host, as for an " +
		"IPv6 address in a cluster of IPv4",
	treebindv1alpha1.ReasonConnectionTimedOut: "A connection to the port of the Git host got no answer in time: a " +
		"network policy, a firewall or a host that is down drops it",
}

// proxyUnreachableSentences are the sentences of a Treebind that has a proxy (spec.agent.network.httpsProxy): the probe
// then asks the proxy for the host, so each cause is the proxy's, and the proxy can refuse. The reasons are the ones of
// unreachableSentences and ProxyRefused. A test holds them to the reasons of the probe.
var proxyUnreachableSentences = map[string]string{
	treebindv1alpha1.ReasonHostNotResolved: "The name of the proxy did not resolve in the sync pod: DNS gave no " +
		"answer in time, answered with an error, or said that there is no such name. A network policy that keeps the " +
		"sync pod from the cluster's DNS, or a host in spec.agent.network.httpsProxy that does not exist, does this",
	treebindv1alpha1.ReasonConnectionRefused: "A connection to the port of the proxy was refused: nothing listens " +
		"on it at the address that its name resolved to. A port in spec.agent.network.httpsProxy that is not the " +
		"proxy's, or a proxy that is down, does this",
	treebindv1alpha1.ReasonNetworkUnreachable: "The sync pod has no route to the address of the proxy",
	treebindv1alpha1.ReasonConnectionTimedOut: "The proxy did not answer in time: a network policy, a firewall or a " +
		"proxy that is down drops the connection, or the proxy took too long to answer the request to open a " +
		"connection to the Git host",
	treebindv1alpha1.ReasonProxyRefused: "The proxy answered the request to open a connection to the Git host with an " +
		"error and not with success: it may not allow the host or the port, may ask for a login, which is not " +
		"supported, or may not reach the host. The log of the sync pod has its answer",
}

// gitHostReachableConditionOf is the GitHostReachable condition for a report of the current template, of a Treebind that
// has a proxy when viaProxy is set. The message is a
// fixed sentence for the reason: it names neither the host nor an address, and holds nothing that the agent wrote,
// because everyone who can read the Treebind reads it (docs/adr/0037, docs/adr/0058). It does not depend on Synced: the
// host is known not to answer before any step has passed, as while the first checkout fails.
func gitHostReachableConditionOf(report *status.Report, generation int64, viaProxy bool) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionGitHostReachable, ObservedGeneration: generation}
	set := func(value metav1.ConditionStatus, reason, message string) metav1.Condition {
		condition.Status, condition.Reason, condition.Message = value, reason, message
		return condition
	}
	check := report.Reachability
	switch {
	case check == nil:
		return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, reachUnsaidMessage)
	case check.Outcome == string(preflight.Passed):
		return set(metav1.ConditionTrue, treebindv1alpha1.ReasonReachable, reachableMessage)
	case check.Outcome == string(preflight.Failed):
		sentences := unreachableSentences
		if viaProxy {
			sentences = proxyUnreachableSentences
		}
		reason, sentence := check.Reason, sentences[check.Reason]
		if sentence == "" {
			reason, sentence = treebindv1alpha1.ReasonOtherReason, otherUnreachableSentence
		}
		return set(metav1.ConditionFalse, reason, sentence+". "+reachRetrySentence+". "+readMoreSentence)
	}
	// An outcome that this release does not know says nothing that it can write.
	return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, reachUnsaidMessage)
}

// reachChangeIsNews says whether a change of GitHostReachable is told: that the host cannot be reached, or for another
// cause, and that it can again. That it can from the start, or that the operator cannot tell, is no news.
func reachChangeIsNews(was, now *metav1.Condition) bool {
	switch now.Status {
	case metav1.ConditionFalse:
		return true
	case metav1.ConditionTrue:
		return was != nil && was.Status == metav1.ConditionFalse
	}
	return false
}
