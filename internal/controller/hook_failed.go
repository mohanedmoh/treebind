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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/status"
)

const (
	hookUnsaidMessage    = "The sync agent has not said how the call of spec.hooks.postPull went: it has not come to it since it started"
	hookSucceededMessage = "The application of spec.hooks.postPull has been told of every pull that changed files for it"
	hookRetrySentence    = "The files are on the volume all the same, and the sync agent makes the call again until it goes well, " +
		"after 5 minutes at the most"
	otherHookSentence = "The call of spec.hooks.postPull failed for a cause that this release of the operator does not know"
)

// hookFailedSentences are the reasons of a call that failed that this release knows, as the agent spells them, each with the sentence
// that the message says for it. A reason that is not here, from an agent of another release, is written as OtherReason.
var hookFailedSentences = map[string]string{
	treebindv1alpha1.ReasonHookUnreachable: "The Service of spec.hooks.postPull cannot be reached: its name does not resolve, nothing listens " +
		"on its port, or what listens does not speak HTTP. A name or a port that is not the application's, or an application that is " +
		"down or still starting, does this",
	treebindv1alpha1.ReasonHookTimedOut: "The application did not answer within spec.hooks.postPull.timeout: it takes longer to read its " +
		"files again, or a network policy drops the connection",
	treebindv1alpha1.ReasonHookUnauthorized: "The application answered 401 or 403, or the Secret of spec.hooks.postPull.auth is not there, has " +
		"no such key or holds what cannot be sent, and the call was not made",
	treebindv1alpha1.ReasonHookRefused: "The application answered the call of spec.hooks.postPull with a status that is not 2xx: it could not " +
		"read the files, or the path or the method is not the one that it takes. No redirect is followed",
	treebindv1alpha1.ReasonHookNotRun: "The sync agent could not make the call of spec.hooks.postPull: it could not read or write on the volume " +
		"what the application is to be told, or could not check that it is the only writer of the volume",
}

// hookFailedConditionOf is the HookFailed condition for a report of the current template, of a Treebind with a call. The message is a
// fixed sentence for the reason and holds nothing that the agent wrote or the application answered, because everyone who can read
// the Treebind reads it (docs/adr/0037, docs/adr/0094). It does not depend on Synced: the files are in step whether or not the
// application read them.
func hookFailedConditionOf(report *status.Report, generation int64) metav1.Condition {
	condition := metav1.Condition{
		Type: treebindv1alpha1.ConditionHookFailed, Status: metav1.ConditionUnknown, Reason: treebindv1alpha1.ReasonSyncPending,
		Message: hookUnsaidMessage, ObservedGeneration: generation,
	}
	if report.Hook == nil {
		return condition
	}
	switch report.Hook.Outcome {
	case string(preflight.Passed):
		condition.Status, condition.Reason = metav1.ConditionFalse, treebindv1alpha1.ReasonHookSucceeded
		condition.Message = hookSucceededMessage
	case string(preflight.Failed):
		reason, sentence := report.Hook.Reason, hookFailedSentences[report.Hook.Reason]
		if sentence == "" {
			reason, sentence = treebindv1alpha1.ReasonOtherReason, otherHookSentence
		}
		condition.Status, condition.Reason = metav1.ConditionTrue, reason
		condition.Message = sentence + ". " + hookRetrySentence + ". " + readMoreSentence
	}
	return condition
}

// dropHookFailed removes the condition from a Treebind that asks for no call any more, and says whether it was there. The reconcile
// does it, as it adds it.
func dropHookFailed(treebind *treebindv1alpha1.Treebind) bool {
	return postPullOf(treebind) == nil && meta.RemoveStatusCondition(&treebind.Status.Conditions, treebindv1alpha1.ConditionHookFailed)
}
