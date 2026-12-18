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
	"github.com/mohanedmoh/treebind/internal/agent/githubapp"
)

// refusal is the Ready condition of a Treebind that the operator makes no sync pod for, and nil for one that it does, in the order
// of what is checked: an address that the agent refuses at start, so that a pod made for one would only crash
// (repository_scheme.go), a user that the kubelet would refuse, because the pod keeps runAsNonRoot (agent_overrides.go), and a
// GitHub App on a host that the installation does not allow.
func (r *TreebindReconciler) refusal(treebind *treebindv1alpha1.Treebind) *metav1.Condition {
	var refused metav1.Condition
	switch {
	case usesPlainHTTP(treebind.Spec.Repository.URL):
		refused = unsupportedRepositorySchemeCondition(treebind.Generation)
	case runsAsRoot(treebind.Spec.Agent):
		refused = unsupportedAgentUserCondition(treebind.Generation)
	case usesGitHubAppOnAHostNotAllowed(treebind, r.GitHubAppHosts):
		refused = gitHubAppHostNotAllowedCondition(treebind.Generation)
	default:
		return nil
	}
	return &refused
}

// usesGitHubAppOnAHostNotAllowed says whether the Treebind authenticates as a GitHub App for a repository on a host that the
// installation of the operator does not allow an App to be used with. The JWT that the agent signs with the key of the App is not
// narrowed to a repository, and goes to the API of the host of the repository, which whoever writes a Treebind chooses, so a sync pod
// made for one would send it there (docs/adr/0081). It is false for a Treebind that uses no App.
func usesGitHubAppOnAHostNotAllowed(treebind *treebindv1alpha1.Treebind, hosts []string) bool {
	auth := treebind.Spec.Repository.Auth
	return auth != nil && auth.GitHubApp != nil && !githubapp.HostAllowed(treebind.Spec.Repository.URL, hosts)
}

// gitHubAppHostNotAllowedCondition builds the Ready condition of a Treebind that uses a GitHub App on a host that is not allowed.
// The message does not hold the address, which can name a host that the reader should not see.
func gitHubAppHostNotAllowedCondition(generation int64) metav1.Condition {
	return metav1.Condition{
		Type:   treebindv1alpha1.ConditionReady,
		Status: metav1.ConditionFalse,
		Reason: treebindv1alpha1.ReasonGitHubAppHostNotAllowed,
		Message: "a GitHub App may be used only with github.com, a host under ghe.com, or a host that the installation of the " +
			"operator names in its setting agent.githubAppHosts (the variable AGENT_GITHUB_APP_HOSTS), and the host of " +
			"spec.repository.url is none of them. No sync pod is created or changed until then (docs/credentials.md)",
		ObservedGeneration: generation,
	}
}
