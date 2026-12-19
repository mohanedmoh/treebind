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
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// imageUserID is the user that the agent image runs as, the one user that the image's /etc/passwd has an entry for, and
// imageGroupID its group, which the files of the claim are shared with (docs/pod-security.md).
const (
	imageUserID  int64 = 65532
	imageGroupID int64 = 65532
)

// defaultAgentResources are the resources of the sync container that spec.agent.resources does not set.
//
// The request of ephemeral storage covers what the kubelet counts of the pod, which does not grow with the repository: Git
// writes only to the claim. It is the agent's log, of which the kubelet keeps about 22 MiB with its defaults (two files of
// 10 MiB and three compressed ones) and more for a while after a burst, the passwd volume of 1 MiB, and some KiB of the root
// filesystem, the ConfigMaps and the Secret. A pod within its request is among the last that the kubelet evicts when the
// node runs short of disk, and one without a request among the first. The request leaves room above that because some
// platforms, such as GKE Autopilot, make the limit equal to it. There is no default limit: the log is what would reach it,
// how much of it the kubelet keeps is a setting of the node that the operator cannot read, and a pod over its limit is
// evicted whatever the node has left (docs/adr/0062).
func defaultAgentResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:              resource.MustParse("10m"),
			corev1.ResourceMemory:           resource.MustParse("32Mi"),
			corev1.ResourceEphemeralStorage: resource.MustParse("128Mi"),
		},
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
	}
}

// agentResources returns the resources of the sync container: the defaults, with each request and each limit that set
// has in the place of the default of its resource (docs/adr/0044). A default never makes the result invalid next to
// what was set: a default limit below a request that was set is raised to the request, and a default request above a
// limit that was set is lowered to the limit, which is what the API server does to a request that is not set. A request
// above a limit that were both set is left as it is, for the API server to refuse with its own words. The claims have
// no counterpart in the pod and are left out; SpecSupported reports them.
func agentResources(set *corev1.ResourceRequirements) corev1.ResourceRequirements {
	resources := defaultAgentResources()
	if set == nil {
		return resources
	}
	for name, quantity := range set.Requests {
		resources.Requests[name] = quantity.DeepCopy()
	}
	for name, quantity := range set.Limits {
		resources.Limits[name] = quantity.DeepCopy()
	}
	for name, request := range resources.Requests {
		limit, limited := resources.Limits[name]
		if !limited || request.Cmp(limit) <= 0 {
			continue
		}
		_, requestSet := set.Requests[name]
		_, limitSet := set.Limits[name]
		switch {
		case requestSet && !limitSet:
			resources.Limits[name] = request.DeepCopy()
		case limitSet && !requestSet:
			resources.Requests[name] = limit.DeepCopy()
		}
	}
	return resources
}

// runsAsRoot says whether spec.agent asks for the sync pod to run as root. The sync pod keeps runAsNonRoot, so the
// kubelet would refuse to start it, and the operator makes no pod of it (docs/adr/0044).
func runsAsRoot(agent *treebindv1alpha1.AgentSpec) bool {
	return agent != nil && agent.RunAsUser != nil && *agent.RunAsUser == 0
}

// needsPasswdFile says whether spec.agent runs the sync pod as a user that the image's passwd file has no entry for,
// which ssh refuses to run for, so that the pod is given one whatever the operator's setting (docs/adr/0042, 0044).
func needsPasswdFile(agent *treebindv1alpha1.AgentSpec) bool {
	return agent != nil && agent.RunAsUser != nil && *agent.RunAsUser != imageUserID
}

// agentIDs returns the user and the group that spec.agent says the agent runs as, and nil for one that it leaves to the
// image or to the platform. A user without a group runs in group 0, the default of the runtime, and not in the group that
// the files of the claim are shared with, so a user that is set alone gets the image's group (docs/adr/0044). A pod with a
// group and no user does not start: the runtime refuses it. So a group that is set alone gets the image's user, unless the
// platform gives the pods their users, where it gives this one too.
func agentIDs(agent *treebindv1alpha1.AgentSpec, platformGivesTheUser bool) (user, group *int64) {
	if agent == nil {
		return nil, nil
	}
	if agent.RunAsUser != nil {
		user = new(*agent.RunAsUser)
	}
	switch {
	case agent.RunAsGroup != nil:
		group = new(*agent.RunAsGroup)
	case agent.RunAsUser != nil:
		group = new(imageGroupID)
	}
	if agent.RunAsGroup != nil && agent.RunAsUser == nil && !platformGivesTheUser {
		user = new(imageUserID)
	}
	return user, group
}

// withAgentPodSpec applies to the template what spec.agent says of the pod: the resources of the sync container, where the
// pod may run, its priority, the Secrets to pull the image with, its user and group, the group of the claim, and its SELinux
// options and their change policy. It adds to the pod security context and never takes from it: runAsNonRoot, the seccomp
// profile, the change policy of fsGroup and the security context of the container stay. A field that is not set, or a
// collection, SELinux options or a policy that are empty, change nothing, so that the template of a Treebind without
// spec.agent is the one it was.
func withAgentPodSpec(template *corev1.PodTemplateSpec, agent *treebindv1alpha1.AgentSpec, platformGivesTheUser bool) {
	if agent == nil {
		return
	}
	spec := &template.Spec
	if resources := agent.Resources; resources != nil && (len(resources.Requests) > 0 || len(resources.Limits) > 0) {
		spec.Containers[0].Resources = agentResources(resources)
	}
	if len(agent.NodeSelector) > 0 {
		spec.NodeSelector = maps.Clone(agent.NodeSelector)
	}
	if len(agent.Tolerations) > 0 {
		spec.Tolerations = slices.Clone(agent.Tolerations)
	}
	spec.PriorityClassName = agent.PriorityClassName
	if len(agent.ImagePullSecrets) > 0 {
		spec.ImagePullSecrets = slices.Clone(agent.ImagePullSecrets)
	}
	spec.SecurityContext.RunAsUser, spec.SecurityContext.RunAsGroup = agentIDs(agent, platformGivesTheUser)
	// The group that the kubelet gives the claim, and every container of the pod as a supplementary group, whatever the
	// user and the group above (#96). With the change policy of every sync pod the kubelet walks the claim only while its
	// root does not have the group, and the agent takes its state directory back after such a walk (docs/adr/0045, 0061).
	if agent.FSGroup != nil {
		group := *agent.FSGroup
		spec.SecurityContext.FSGroup = &group
	}
	// The SELinux options go into the pod security context, so that every container has them, the passwd init container
	// too, and the claim is labelled for the level of the pod. The security context of the container sets none, so it does
	// not take their place (docs/adr/0063).
	if options := agent.SELinuxOptions; options != nil && *options != (corev1.SELinuxOptions{}) {
		spec.SecurityContext.SELinuxOptions = options.DeepCopy()
	}
	// How the label is applied to the claim, which has to be the policy of the other pods that mount it on the node. It is
	// passed on with SELinux options or without, since a platform may give the pod its level after the operator has written
	// the template (docs/adr/0063).
	if policy := agent.SELinuxChangePolicy; policy != nil && *policy != "" {
		changePolicy := *policy
		spec.SecurityContext.SELinuxChangePolicy = &changePolicy
	}
}

// insecureAnnotationPrefixes are the annotations of the deprecated security fields, AppArmor and seccomp, which a
// cluster that still reads them would take over the security context of the pod. spec.agent cannot set them, so that
// the sync pod keeps its own profile (docs/adr/0044).
var insecureAnnotationPrefixes = []string{
	"container.apparmor.security.beta.kubernetes.io/",
	"seccomp.security.alpha.kubernetes.io/",
	"container.seccomp.security.alpha.kubernetes.io/",
}

// securityAnnotation says whether the key is one of insecureAnnotationPrefixes.
func securityAnnotation(key string) bool {
	return slices.ContainsFunc(insecureAnnotationPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
}

// withAgentMetadata adds the labels and the annotations of spec.agent to the template, after the operator has put its
// own there: a key that the operator sets keeps the operator's value, so that the selector of the StatefulSet still
// selects the pod, and a key that it does not set has the value of spec.agent. The annotations of the deprecated security
// fields are left out (insecureAnnotationPrefixes).
func withAgentMetadata(meta *metav1.ObjectMeta, agent *treebindv1alpha1.AgentSpec) {
	if agent == nil {
		return
	}
	meta.Labels = withoutOverriding(meta.Labels, agent.Labels)
	annotations := maps.Clone(agent.Annotations)
	maps.DeleteFunc(annotations, func(key, _ string) bool { return securityAnnotation(key) })
	meta.Annotations = withoutOverriding(meta.Annotations, annotations)
}

// withoutOverriding adds to dst each entry of src whose key dst does not have. It makes dst only when there is
// something to add, so that a template without annotations stays without them.
func withoutOverriding(dst, src map[string]string) map[string]string {
	for key, value := range src {
		if _, set := dst[key]; set {
			continue
		}
		if dst == nil {
			dst = make(map[string]string, len(src))
		}
		dst[key] = value
	}
	return dst
}
