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
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const (
	// sidecarContainerName is the name of the sidecar in the pod of the application, which the operator finds it by. It
	// is not the name of the sync pod's container, so that a pod that has a container of that name already does not
	// take the one for the other.
	sidecarContainerName = "treebind-agent"

	// sidecarStatusPort is the port that the sidecar serves its status on. The application's pod shares one network with
	// it, and 8080 is the port that applications use most, so the sidecar does not take it.
	sidecarStatusPort = 18080

	// sidecarPortName names the port in the pod.
	sidecarPortName = "treebind-status"

	// sidecarVolumePrefix is put before the name of every volume that the sidecar adds to the pod of the application, which
	// has volumes of its own, with names such as data and tmp.
	sidecarVolumePrefix = "treebind-"

	// noTokenVolumeName is the name, before the prefix, of the empty directory that hides the token of the pod's
	// service account from the sidecar.
	noTokenVolumeName = "no-token"

	// serviceAccountMountPath is where Kubernetes mounts the token of the service account of a pod, in each of its
	// containers that has no mount there already.
	serviceAccountMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"
)

// sidecarLabel is the label that a pod of the application has to carry, with the name of the Treebind as its value, to
// get the sidecar. It is the group of the API and a fixed word, so that it follows the group when that changes.
func sidecarLabel() string {
	return treebindv1alpha1.GroupVersion.Group + "/treebind"
}

// sidecarMode says whether the agent of the Treebind runs in the pods of the application and not in a pod of its own.
func sidecarMode(treebind *treebindv1alpha1.Treebind) bool {
	return treebind.Spec.Placement.Mode == treebindv1alpha1.PlacementModeSidecar
}

// sidecarParts is what the pod of the application gets of the agent. The operator makes no pod of its own in this mode, so
// these are what someone else puts into one.
type sidecarParts struct {
	// InitContainers come before the sidecar: the one that writes the passwd file, when the agent needs one.
	InitContainers []corev1.Container
	// Container is the sidecar: an init container that keeps running (restartPolicy Always).
	Container corev1.Container
	// Volumes are the volumes to add to the pod. The volume of the claim is not one: the pod has it.
	Volumes []corev1.Volume
	// Annotations are the annotations that the pod needs, for the volumes that are not worth keeping a node for.
	Annotations map[string]string
}

// desiredSidecar returns what the pod of the application gets of the agent of the Treebind. claimVolume is the name of the
// volume of the pod that holds the claim of the Treebind, which the sidecar mounts, and has no other effect: the hash that
// the agent reports does not depend on it.
//
// The container, the environment and the volumes are those of the sync pod (agentPiecesOf), with these differences. It
// serves its status on its own port. It has no readiness and no startup probe, because a standby that waits for the writer
// lock never passes the readiness probe of the agent, and the pod of the application must not wait for it (docs/adr/0012).
// Every volume it adds has a name of its own. It mounts an empty directory over the token of the pod's service account
// (docs/adr/0011). Everything that spec.agent says of the pod, such as where it runs, belongs to the pod of the
// application, and only the user, the resources and the passwd file are the sidecar's.
func desiredSidecar(treebind *treebindv1alpha1.Treebind, agent agentSettings, claimVolume string) (sidecarParts, error) {
	parts, err := sidecarWithoutHash(treebind, agent, claimVolume)
	if err != nil {
		return sidecarParts{}, err
	}
	hash, err := sidecarHash(treebind, agent)
	if err != nil {
		return sidecarParts{}, err
	}
	parts.Container.Env = append(parts.Container.Env, corev1.EnvVar{Name: agentconfig.EnvTemplateHash, Value: hash})
	return parts, nil
}

// sidecarHash is the hash that the agent of a sidecar reports, which says what it was made of. The volume of the claim is
// given a fixed name, since the name that the application chose says nothing of the spec.
func sidecarHash(treebind *treebindv1alpha1.Treebind, agent agentSettings) (string, error) {
	parts, err := sidecarWithoutHash(treebind, agent, dataVolumeName)
	if err != nil {
		return "", err
	}
	return templateHash(corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Annotations: parts.Annotations},
		Spec: corev1.PodSpec{
			InitContainers: append(append([]corev1.Container{}, parts.InitContainers...), parts.Container),
			Volumes:        parts.Volumes,
		},
	})
}

// sidecarWithoutHash is desiredSidecar without the variable that holds the hash.
func sidecarWithoutHash(treebind *treebindv1alpha1.Treebind, agent agentSettings, claimVolume string) (sidecarParts, error) {
	if err := agent.validate(); err != nil {
		return sidecarParts{}, err
	}
	pieces, err := agentPiecesOf(treebind, agent, sidecarStatusPort)
	if err != nil {
		return sidecarParts{}, err
	}

	resources := defaultAgentResources()
	if set := treebind.Spec.Agent; set != nil && set.Resources != nil && (len(set.Resources.Requests) > 0 || len(set.Resources.Limits) > 0) {
		resources = agentResources(set.Resources)
	}
	runAsNonRoot, noEscalation, readOnlyRoot := true, false, true
	always := corev1.ContainerRestartPolicyAlways
	user, group := agentIDs(treebind.Spec.Agent, agent.ArbitraryUserID)
	container := corev1.Container{
		Name:          sidecarContainerName,
		Image:         agent.Image,
		RestartPolicy: &always,
		Env:           pieces.env,
		Ports:         []corev1.ContainerPort{{Name: sidecarPortName, ContainerPort: sidecarStatusPort, Protocol: corev1.ProtocolTCP}},
		LivenessProbe: statusProbeOn(status.HealthPath, intstr.FromInt32(sidecarStatusPort)),
		VolumeMounts:  append([]corev1.VolumeMount{{Name: dataVolumeName, MountPath: pieces.mountPath}}, pieces.mounts...),
		Resources:     resources,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: &noEscalation,
			ReadOnlyRootFilesystem:   &readOnlyRoot,
			RunAsNonRoot:             &runAsNonRoot,
			RunAsUser:                user,
			RunAsGroup:               group,
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
	}

	// The passwd file and the annotation of the volumes are made on a template of their own, as for the sync pod. The file
	// is always made: a pod of the application may run its containers as a user of its own, which the image has no entry
	// for, and which ssh refuses to run for.
	scratch := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}, Volumes: pieces.volumes}}
	withPasswdFile(&scratch, agent.Image)
	markLocalVolumes(&scratch)

	parts := sidecarParts{
		InitContainers: scratch.Spec.InitContainers,
		Container:      scratch.Spec.Containers[0],
		Volumes:        scratch.Spec.Volumes,
		Annotations:    scratch.Annotations,
	}
	parts.withoutTheServiceAccountToken()
	parts.withOptionalSources()
	if err := parts.rename(claimVolume); err != nil {
		return sidecarParts{}, err
	}
	return parts, nil
}

// withOptionalSources makes the Secrets and the ConfigMaps of the sidecar optional. The kubelet holds a pod in
// ContainerCreating for a volume that is not, so one that is misnamed or deleted would keep the application from starting,
// which the application must never wait for (R-45). The agent says in its report which file it lacks.
func (p *sidecarParts) withOptionalSources() {
	optional := true
	for i := range p.Volumes {
		if secret := p.Volumes[i].Secret; secret != nil {
			secret.Optional = &optional
		}
		if configMap := p.Volumes[i].ConfigMap; configMap != nil {
			configMap.Optional = &optional
		}
	}
}

// withoutTheServiceAccountToken puts an empty directory over the place of the token of the service account in the sidecar
// and in the init containers before it. Kubernetes adds the token to a container that has no mount in that place, so the
// sidecar does not get it, whatever the pod says of its service account.
func (p *sidecarParts) withoutTheServiceAccountToken() {
	p.Volumes = append(p.Volumes, corev1.Volume{Name: noTokenVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	mount := corev1.VolumeMount{Name: noTokenVolumeName, MountPath: serviceAccountMountPath, ReadOnly: true}
	p.Container.VolumeMounts = append(p.Container.VolumeMounts, mount)
	for i := range p.InitContainers {
		p.InitContainers[i].VolumeMounts = append(p.InitContainers[i].VolumeMounts, mount)
	}
	local := noTokenVolumeName
	if held := p.Annotations[safeToEvictLocalVolumes]; held != "" {
		local = held + "," + local
	}
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	p.Annotations[safeToEvictLocalVolumes] = local
}

// rename gives every volume of the sidecar and every init container the prefix that keeps it from meeting one of the pod, and
// the mount of the claim the name that the pod gave its volume of the claim. A mount of a volume that the sidecar does not
// have is an error.
func (p *sidecarParts) rename(claimVolume string) error {
	names := map[string]string{dataVolumeName: claimVolume}
	for i := range p.Volumes {
		names[p.Volumes[i].Name] = sidecarVolumePrefix + p.Volumes[i].Name
		p.Volumes[i].Name = names[p.Volumes[i].Name]
	}
	for i := range p.InitContainers {
		p.InitContainers[i].Name = sidecarVolumePrefix + p.InitContainers[i].Name
	}
	containers := append([]*corev1.Container{&p.Container}, pointersTo(p.InitContainers)...)
	for _, container := range containers {
		for i := range container.VolumeMounts {
			renamed, found := names[container.VolumeMounts[i].Name]
			if !found {
				return fmt.Errorf("the sidecar mounts %q, which is no volume of it", container.VolumeMounts[i].Name)
			}
			container.VolumeMounts[i].Name = renamed
		}
	}
	if held := p.Annotations[safeToEvictLocalVolumes]; held != "" {
		var renamed []string
		for name := range strings.SplitSeq(held, ",") {
			renamed = append(renamed, names[name])
		}
		p.Annotations[safeToEvictLocalVolumes] = strings.Join(renamed, ",")
	}
	return nil
}

func pointersTo(containers []corev1.Container) []*corev1.Container {
	pointers := make([]*corev1.Container, len(containers))
	for i := range containers {
		pointers[i] = &containers[i]
	}
	return pointers
}

// sidecarIgnoredFields returns the paths of the fields that the spec sets and a sidecar does not use. They say where a pod
// runs, how it is made ready to run, its security context at the level of the pod, and which pods it is placed beside, and
// the pod of a sidecar is the application's. The user, the group and the resources are the sidecar's own, and the network
// settings are the agent's. The group of the volumes is not among them: it is the pod's too, and the webhook gives a pod that
// differs from spec.agent.fsGroup no sidecar (injectSidecar), so it is checked and not ignored.
func sidecarIgnoredFields(spec *treebindv1alpha1.TreebindSpec) []string {
	var fields []string
	if selector := spec.Placement.AppSelector; selector != nil && (len(selector.MatchLabels) > 0 || len(selector.MatchExpressions) > 0) {
		fields = append(fields, "spec.placement.appSelector")
	}
	agent := spec.Agent
	if agent == nil {
		return fields
	}
	for _, field := range []struct {
		path string
		set  bool
	}{
		{"nodeSelector", len(agent.NodeSelector) > 0},
		{"tolerations", len(agent.Tolerations) > 0},
		{"priorityClassName", agent.PriorityClassName != ""},
		{"imagePullSecrets", len(agent.ImagePullSecrets) > 0},
		{"labels", len(agent.Labels) > 0},
		{"annotations", len(agent.Annotations) > 0},
		{"seLinuxOptions", agent.SELinuxOptions != nil && *agent.SELinuxOptions != (corev1.SELinuxOptions{})},
		{"seLinuxChangePolicy", agent.SELinuxChangePolicy != nil && *agent.SELinuxChangePolicy != ""},
	} {
		if field.set {
			fields = append(fields, "spec.agent."+field.path)
		}
	}
	return fields
}
