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
	"slices"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

const (
	// appContainerName and appImage are the container of the application in the pods of the tests.
	appContainerName = "grafana"
	appImage         = "grafana:1"
	// appNamespace is where the pods of the tests are made, which is where newTreebind makes its Treebind.
	appNamespace = "default"
	// appInitContainerName is the init container of the application in the pods of the tests.
	appInitContainerName = "migrate"
	// appScratchVolume is a volume that the pod's own annotation names as one the autoscaler may lose.
	appScratchVolume = "scratch"
	// otherNamespace is a namespace that holds no Treebind of the tests.
	otherNamespace = "elsewhere"
	// appTeam is the value of an annotation that the pod's author put on it.
	appTeam = "dashboards"
)

// appPod is a pod of the application that mounts the claim of sidecarTreebind in a volume of its own name, with an init
// container and a container of its own.
func appPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: appContainerName + "-", Namespace: appNamespace,
			Labels:      map[string]string{sidecarLabel(): testTreebindName},
			Annotations: map[string]string{"team": appTeam},
		},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: appInitContainerName, Image: appImage}},
			Containers: []corev1.Container{{
				Name: appContainerName, Image: appImage,
				VolumeMounts: []corev1.VolumeMount{{Name: testClaimVolume, MountPath: "/var/lib/grafana"}},
			}},
			Volumes: []corev1.Volume{{
				Name: testClaimVolume,
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: testClaimName,
				}},
			}},
		},
	}
}

func names(containers []corev1.Container) []string {
	found := make([]string, 0, len(containers))
	for _, container := range containers {
		found = append(found, container.Name)
	}
	return found
}

func TestInjectSidecarAddsTheAgentBeforeTheApplicationsInitContainers(t *testing.T) {
	pod := appPod()
	original := appPod()

	declined, err := injectSidecar(pod, sidecarTreebind(), testAgent)
	if err != nil || declined != "" {
		t.Fatalf("injectSidecar() = %q, %v, want it to inject", declined, err)
	}
	parts := mustDesiredSidecar(t, sidecarTreebind(), testAgent)

	// The sidecar is running before the application's init containers, which may use the volume.
	want := append(names(parts.InitContainers), parts.Container.Name, appInitContainerName)
	if got := names(pod.Spec.InitContainers); !slices.Equal(got, want) {
		t.Errorf("init containers = %v, want %v", got, want)
	}
	if !equality.Semantic.DeepEqual(pod.Spec.Containers, original.Spec.Containers) {
		t.Errorf("the application's containers changed: %+v", pod.Spec.Containers)
	}
	if got, want := len(pod.Spec.Volumes), len(original.Spec.Volumes)+len(parts.Volumes); got != want {
		t.Errorf("the pod has %d volumes, want %d", got, want)
	}
	// The sidecar mounts the pod's own volume of the claim at the place the agent expects it.
	mounted := false
	for _, container := range pod.Spec.InitContainers {
		if container.Name != parts.Container.Name {
			continue
		}
		for _, mount := range container.VolumeMounts {
			mounted = mounted || mount.Name == testClaimVolume
		}
	}
	if !mounted {
		t.Errorf("the sidecar does not mount the pod's volume %q", testClaimVolume)
	}
	if pod.Annotations["team"] != appTeam {
		t.Errorf("an annotation of the pod was lost: %v", pod.Annotations)
	}
	if pod.Annotations[safeToEvictLocalVolumes] == "" {
		t.Errorf("the pod lacks the %s annotation of the sidecar's volumes", safeToEvictLocalVolumes)
	}
}

func TestInjectSidecarMergesTheListOfLocalVolumesTheClusterMayLose(t *testing.T) {
	pod := appPod()
	pod.Annotations[safeToEvictLocalVolumes] = appScratchVolume

	if declined, err := injectSidecar(pod, sidecarTreebind(), testAgent); err != nil || declined != "" {
		t.Fatalf("injectSidecar() = %q, %v, want it to inject", declined, err)
	}

	got := strings.Split(pod.Annotations[safeToEvictLocalVolumes], ",")
	if got[0] != appScratchVolume || len(got) < 2 || !strings.HasPrefix(got[1], sidecarVolumePrefix) {
		t.Errorf("%s = %q, want the pod's own volume first and the sidecar's after it", safeToEvictLocalVolumes, got)
	}
}

func TestInjectSidecarLeavesAPodThatItCannotServeAsItWas(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*corev1.Pod)
		wants  string
	}{
		{"the pod does not mount the claim", func(p *corev1.Pod) {
			p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "another-claim"
		}, testClaimName},
		{"the pod has no volume of a claim at all", func(p *corev1.Pod) {
			p.Spec.Volumes = nil
		}, testClaimName},
		{"a container of the pod has the name of the sidecar", func(p *corev1.Pod) {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: sidecarContainerName})
		}, sidecarContainerName},
		{"a volume of the pod has a name that the sidecar uses", func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: sidecarVolumePrefix + noTokenVolumeName})
		}, sidecarVolumePrefix + noTokenVolumeName},
		{"the pod uses the network of the node", func(p *corev1.Pod) {
			p.Spec.HostNetwork = true
		}, "hostNetwork"},
		// The kubelet refuses these pods once the sidecar is in them, and they would stay in Init or ContainerCreating
		// for good, which is what a sidecar must never do to an application (R-45).
		{"the pod runs as root and the agent has no user of its own", func(p *corev1.Pod) {
			p.Spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: new(int64(0))}
		}, "user 0"},
		{"the pod is a Windows pod", func(p *corev1.Pod) {
			p.Spec.OS = &corev1.PodOS{Name: corev1.Windows}
		}, "Windows"},
		{"the application takes the claim as a block device", func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeDevices = []corev1.VolumeDevice{{Name: testClaimVolume, DevicePath: "/dev/data"}}
		}, "volumeDevices"},
		{"a container of the application declares the port of the sidecar", func(p *corev1.Pod) {
			p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: sidecarStatusPort}}
		}, strconv.Itoa(sidecarStatusPort)},
		{"an init container of the application declares the port of the sidecar", func(p *corev1.Pod) {
			p.Spec.InitContainers[0].Ports = []corev1.ContainerPort{{ContainerPort: sidecarStatusPort}}
		}, strconv.Itoa(sidecarStatusPort)},
		{"the pod mounts the claim read-only", func(p *corev1.Pod) {
			p.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly = true
		}, "readOnly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := appPod()
			tc.change(pod)
			before := pod.DeepCopy()

			declined, err := injectSidecar(pod, sidecarTreebind(), testAgent)

			if err != nil {
				t.Fatalf("injectSidecar() error = %v", err)
			}
			if !strings.Contains(declined, tc.wants) {
				t.Errorf("declined = %q, want it to say %q", declined, tc.wants)
			}
			if !equality.Semantic.DeepEqual(pod, before) {
				t.Errorf("the pod changed although it was declined:\n%+v\nwas\n%+v", pod, before)
			}
		})
	}
}

// A group of the volumes that the pod's author chose and the Treebind did not would hide a difference that decides whether the
// agent can write to the claim, so the Treebind's fsGroup has to be the pod's.
func TestInjectSidecarChecksTheGroupOfTheVolumes(t *testing.T) {
	group, other := int64(2000), int64(3000)
	for _, tc := range []struct {
		name     string
		agent    *int64
		pod      *int64
		declines bool
	}{
		{"the treebind sets none", nil, nil, false},
		{"the treebind sets none and the pod has one", nil, &other, false},
		{"the same group", &group, &group, false},
		{"another group", &group, &other, true},
		{"the pod has no group", &group, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			treebind := sidecarTreebind()
			treebind.Spec.Agent = newAgentSpec()
			treebind.Spec.Agent.FSGroup = tc.agent
			pod := appPod()
			pod.Spec.SecurityContext = &corev1.PodSecurityContext{FSGroup: tc.pod}

			declined, err := injectSidecar(pod, treebind, testAgent)

			if err != nil {
				t.Fatalf("injectSidecar() error = %v", err)
			}
			if (declined != "") != tc.declines {
				t.Errorf("declined = %q, want declined: %v", declined, tc.declines)
			}
			if tc.declines && !strings.Contains(declined, "fsGroup") {
				t.Errorf("declined = %q, want it to name fsGroup", declined)
			}
		})
	}
}

// A pod that has the sidecar is not given a second: a pod that is admitted again, as one is with reinvocation, one that is copied
// with kubectl debug, or one whose manifest is applied again, comes with the container it was given.
func TestInjectSidecarLeavesAPodThatHasItAlone(t *testing.T) {
	pod := appPod()
	if declined, err := injectSidecar(pod, sidecarTreebind(), testAgent); declined != "" || err != nil {
		t.Fatalf("injectSidecar() = %q, %v", declined, err)
	}
	before := pod.DeepCopy()

	declined, err := injectSidecar(pod, sidecarTreebind(), testAgent)

	if err != nil || declined != "" {
		t.Errorf("injectSidecar() of a pod that has the sidecar = %q, %v, want no reason and no error", declined, err)
	}
	if !equality.Semantic.DeepEqual(pod, before) {
		t.Errorf("the pod changed although it had the sidecar already:\n%+v\nwas\n%+v", pod, before)
	}
}

// The user of the sidecar is the one of spec.agent, and the pod's own when that is not set, so a pod that runs as root
// is fine when the Treebind names the user of the agent.
func TestInjectSidecarOfARootPodIsFineWhenTheAgentHasItsOwnUser(t *testing.T) {
	pod := appPod()
	pod.Spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: new(int64(0))}
	treebind := sidecarTreebind()
	treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{RunAsUser: new(int64(65532))}

	declined, err := injectSidecar(pod, treebind, testAgent)

	if err != nil || declined != "" {
		t.Errorf("injectSidecar() = %q, %v, want it to inject", declined, err)
	}
}
