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
	"fmt"
	"maps"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// podChange is what the sidecar adds to a pod. It is kept apart from the pod so that the webhook can say it as a patch that
// adds, and does not compare the pod it decoded with the one it was sent: the first has only the fields this operator was built
// with, and a patch of the difference would remove the others (admission.PatchResponseFromRaw does).
type podChange struct {
	// InitContainers go before the init containers of the pod: the one that writes the passwd file, and the sidecar.
	InitContainers []corev1.Container
	// Volumes go after the volumes of the pod.
	Volumes []corev1.Volume
	// Annotations are set on the pod, replacing those of the same name.
	Annotations map[string]string
	// RemovedAnnotations are taken off the pod.
	RemovedAnnotations []string
}

// isEmpty says whether the change leaves the pod as it is.
func (c podChange) isEmpty() bool {
	return len(c.InitContainers) == 0 && len(c.Volumes) == 0 && len(c.Annotations) == 0 && len(c.RemovedAnnotations) == 0
}

// apply makes the change in the pod.
func (c podChange) apply(pod *corev1.Pod) {
	pod.Spec.InitContainers = append(slices.Clone(c.InitContainers), pod.Spec.InitContainers...)
	pod.Spec.Volumes = append(pod.Spec.Volumes, c.Volumes...)
	for _, key := range c.RemovedAnnotations {
		delete(pod.Annotations, key)
	}
	if pod.Annotations == nil && len(c.Annotations) > 0 {
		pod.Annotations = map[string]string{}
	}
	maps.Copy(pod.Annotations, c.Annotations)
}

// injectSidecar adds the agent of the Treebind to the pod of the application. It returns the reason in words when it
// leaves the pod as it was, for a warning that says why the pod has no sidecar. The error is one of the operator and not of
// the pod: the parts of the sidecar could not be made.
func injectSidecar(pod *corev1.Pod, treebind *treebindv1alpha1.Treebind, agent agentSettings) (declined string, err error) {
	change, declined, err := planSidecar(pod, treebind, agent)
	if declined != "" || err != nil {
		return declined, err
	}
	change.apply(pod)
	return "", nil
}

// planSidecar decides what the agent of the Treebind adds to the pod of the application, and leaves the pod as it is. It returns
// the reason in words, and no change, for a pod that it gives no sidecar. A pod that has the sidecar already gets no change and
// no reason, since a pod is admitted again by reinvocation, copied with kubectl debug, or applied again.
//
// The sidecar and the container that writes its passwd file go before the init containers of the application, so that the
// sidecar is running while they run, as it is while the application does. The pod keeps everything else it had.
//
// A pod that the kubelet or the API server would not take with the sidecar in it is declined, since the sidecar must never keep
// the application from starting (R-45): one on Windows, one that runs as root where the agent does not, one that takes the claim
// as a block device or read-only, and one whose containers use the status port of the sidecar.
func planSidecar(pod *corev1.Pod, treebind *treebindv1alpha1.Treebind, agent agentSettings) (change podChange, declined string, err error) {
	if hasSidecar(pod) {
		return podChange{}, "", nil
	}
	claim := treebind.Spec.Target.ClaimName
	claimVolume := volumeOfClaim(pod, claim)
	if claimVolume == "" {
		return podChange{}, fmt.Sprintf("the pod does not mount the claim %q of the Treebind in a volume", claim), nil
	}
	if reason := podNotServed(pod, treebind, claimVolume); reason != "" {
		return podChange{}, reason, nil
	}

	parts, err := desiredSidecar(treebind, agent, claimVolume)
	if err != nil {
		return podChange{}, "", err
	}
	if name := nameInUse(pod, parts); name != "" {
		return podChange{}, fmt.Sprintf("the pod already has a container or a volume named %q, which the sidecar needs", name), nil
	}
	if name := runningAsRoot(pod, parts); name != "" {
		return podChange{}, fmt.Sprintf("the pod runs as user 0 and the container %q of the sidecar has no user of its own: "+
			"it would not start, since it never runs as root (set spec.agent.runAsUser, or the pod's runAsUser)", name), nil
	}

	change = podChange{
		InitContainers: append(slices.Clone(parts.InitContainers), parts.Container),
		Volumes:        parts.Volumes,
		Annotations:    maps.Clone(parts.Annotations),
	}
	if held := pod.Annotations[safeToEvictLocalVolumes]; held != "" {
		change.Annotations[safeToEvictLocalVolumes] = held + "," + parts.Annotations[safeToEvictLocalVolumes]
	}
	if _, found := pod.Annotations[sidecarDeclinedAnnotation]; found {
		change.RemovedAnnotations = []string{sidecarDeclinedAnnotation}
	}
	return change, "", nil
}

// podNotServed returns why a pod cannot have the sidecar whatever the parts are, or "" when it can.
func podNotServed(pod *corev1.Pod, treebind *treebindv1alpha1.Treebind, claimVolume string) string {
	switch {
	case pod.Spec.HostNetwork:
		return "the pod uses the network of its node (hostNetwork), which the operator cannot ask the agent through"
	case pod.Spec.OS != nil && pod.Spec.OS.Name == corev1.Windows:
		return "the pod is a Windows pod, and the agent is a Linux container"
	}
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == claimVolume && volume.PersistentVolumeClaim.ReadOnly {
			return fmt.Sprintf("the pod mounts the claim in the volume %q with readOnly, and the agent has to write to it", claimVolume)
		}
	}
	for _, container := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		if slices.ContainsFunc(container.VolumeDevices, func(d corev1.VolumeDevice) bool { return d.Name == claimVolume }) {
			return fmt.Sprintf("the container %q takes the claim as a block device (volumeDevices), and the agent needs a file system", container.Name)
		}
		if slices.ContainsFunc(container.Ports, func(p corev1.ContainerPort) bool { return p.ContainerPort == sidecarStatusPort }) {
			return fmt.Sprintf("the container %q declares the port %d, which the sidecar serves its status on", container.Name, sidecarStatusPort)
		}
	}
	if agentSpec := treebind.Spec.Agent; agentSpec != nil && agentSpec.FSGroup != nil {
		if podGroup := podFSGroup(pod); podGroup == nil || *podGroup != *agentSpec.FSGroup {
			return fmt.Sprintf("spec.agent.fsGroup of the Treebind is %d and the pod's fsGroup is %s: the group of the "+
				"volumes is the pod's, so they have to be the same", *agentSpec.FSGroup, describeGroup(podGroup))
		}
	}
	return ""
}

// runningAsRoot returns the name of a container of the sidecar that would run as user 0, because the pod says so and the
// container has no user of its own, or "" when there is none. The kubelet does not start a container that runs as root and has
// runAsNonRoot, which the containers of the sidecar always keep.
func runningAsRoot(pod *corev1.Pod, parts sidecarParts) string {
	var inherited *int64
	if pod.Spec.SecurityContext != nil {
		inherited = pod.Spec.SecurityContext.RunAsUser
	}
	for _, container := range append(slices.Clone(parts.InitContainers), parts.Container) {
		user := inherited
		if container.SecurityContext != nil && container.SecurityContext.RunAsUser != nil {
			user = container.SecurityContext.RunAsUser
		}
		if user != nil && *user == 0 {
			return container.Name
		}
	}
	return ""
}

// volumeOfClaim returns the name of the volume of the pod that holds the claim, or "" when it has none.
func volumeOfClaim(pod *corev1.Pod, claim string) string {
	for _, volume := range pod.Spec.Volumes {
		if source := volume.PersistentVolumeClaim; source != nil && source.ClaimName == claim {
			return volume.Name
		}
	}
	return ""
}

// podFSGroup returns the group that the pod gives its volumes, or nil when it gives none.
func podFSGroup(pod *corev1.Pod) *int64 {
	if pod.Spec.SecurityContext == nil {
		return nil
	}
	return pod.Spec.SecurityContext.FSGroup
}

func describeGroup(group *int64) string {
	if group == nil {
		return "not set"
	}
	return strconv.FormatInt(*group, 10)
}

// nameInUse returns a name that the sidecar needs and the pod has already, as the name of a container, an init container or a
// volume, or "" when there is none. A pod that has one is not given the sidecar, because two of a name make the pod invalid and
// the operator does not decide which of them goes.
func nameInUse(pod *corev1.Pod, parts sidecarParts) string {
	containers := append(slices.Clone(pod.Spec.InitContainers), pod.Spec.Containers...)
	for _, added := range append(slices.Clone(parts.InitContainers), parts.Container) {
		if slices.ContainsFunc(containers, func(c corev1.Container) bool { return c.Name == added.Name }) {
			return added.Name
		}
	}
	for _, added := range parts.Volumes {
		if slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == added.Name }) {
			return added.Name
		}
	}
	return ""
}
