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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

// The values more than one test uses.
const (
	testImage        = "example.com/treebind-agent:v1"
	testSSHKeyName   = "dashboards-deploy-key"
	testSSHKeyKey    = "id_ed25519"
	testTokenName    = "dashboards-token"
	testTokenKey     = "token"
	testAppKeyName   = "dashboards-app"
	testAppKeyKey    = "private-key.pem"
	testHostsName    = "git-known-hosts"
	testHostsKey     = "known_hosts"
	testClaimName    = "grafana-data"
	testTreebindName = "grafana"
	testSyncName     = "grafana-sync"
	testCustomPath   = "/data/grafana"
	testNamespace    = "apps"
	testPodName      = "grafana-sync-0"
	// The field of the pod that the downward API gives its name from.
	fieldPodName = "metadata.name"
	testIssuer   = "https://kubernetes.default.svc.cluster.local"
	testSubject  = "system:serviceaccount:treebind-system:treebind-controller-manager"
)

func mustDesiredStatefulSet(t *testing.T, treebind *treebindv1alpha1.Treebind, image string) *appsv1.StatefulSet {
	t.Helper()
	statefulSet, err := desiredStatefulSet(treebind,
		agentSettings{Image: image, StatusIssuer: testIssuer, StatusSubject: testSubject})
	if err != nil {
		t.Fatalf("desiredStatefulSet() error = %v", err)
	}
	return statefulSet
}

func sshKeyRef() *treebindv1alpha1.KeySelector {
	return &treebindv1alpha1.KeySelector{Name: testSSHKeyName, Key: testSSHKeyKey}
}

func tokenRef() *treebindv1alpha1.KeySelector {
	return &treebindv1alpha1.KeySelector{Name: testTokenName, Key: testTokenKey}
}

func appKeyRef() *treebindv1alpha1.KeySelector {
	return &treebindv1alpha1.KeySelector{Name: testAppKeyName, Key: testAppKeyKey}
}

// gitHubApp is a GitHub App with a key in a Secret.
func gitHubApp() *treebindv1alpha1.GitHubAppSpec {
	return &treebindv1alpha1.GitHubAppSpec{AppID: 123456, InstallationID: 7890123, PrivateKeySecretRef: *appKeyRef()}
}

func knownHostsRef() *treebindv1alpha1.KeySelector {
	return &treebindv1alpha1.KeySelector{Name: testHostsName, Key: testHostsKey}
}

func TestDesiredStatefulSetVolumes(t *testing.T) {
	// Not 0400: the kubelet gives Secret files to root, so a non-root agent
	// without an fsGroup could not read a key with that mode (ADR 0007).
	mode := int32(0o444)
	dataVolume := corev1.Volume{
		Name: dataVolumeName,
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: testClaimName},
		},
	}
	sshVolume := corev1.Volume{
		Name: sshVolumeName,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  testSSHKeyName,
			Items:       []corev1.KeyToPath{{Key: testSSHKeyKey, Path: testSSHKeyKey}},
			DefaultMode: &mode,
		}},
	}
	hostsVolume := corev1.Volume{
		Name: knownHostsVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: testHostsName},
			Items:                []corev1.KeyToPath{{Key: testHostsKey, Path: testHostsKey}},
		}},
	}
	// The keys of the cluster come from a ConfigMap that may not exist yet.
	optional := true
	keysVolume := corev1.Volume{
		Name: statusKeysVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: testSyncName + "-keys"},
			Items:                []corev1.KeyToPath{{Key: "jwks.json", Path: "jwks.json"}, {Key: "pull-floor", Path: "pull-floor"}},
			Optional:             &optional,
		}},
	}
	tokenVolume := corev1.Volume{
		Name: tokenVolumeName,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  testTokenName,
			Items:       []corev1.KeyToPath{{Key: testTokenKey, Path: testTokenKey}},
			DefaultMode: &mode,
		}},
	}
	tokenMount := corev1.VolumeMount{Name: tokenVolumeName, MountPath: "/etc/treebind/token", ReadOnly: true}
	keysMount := corev1.VolumeMount{Name: statusKeysVolumeName, MountPath: "/etc/treebind/status", ReadOnly: true}
	sshMount := corev1.VolumeMount{Name: sshVolumeName, MountPath: sshMountPath, ReadOnly: true}
	hostsMount := corev1.VolumeMount{Name: knownHostsVolumeName, MountPath: knownHostsMountPath, ReadOnly: true}

	tests := []struct {
		name        string
		mountPath   string
		auth        *treebindv1alpha1.AuthSpec
		wantVolumes []corev1.Volume
		wantMounts  []corev1.VolumeMount
	}{
		{
			name:        "the claim is mounted at /work by default and nothing else is",
			wantVolumes: []corev1.Volume{dataVolume, keysVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: defaultMountPath}, keysMount},
		},
		{
			name:        "a custom mountPath is used as given",
			mountPath:   testCustomPath,
			wantVolumes: []corev1.Volume{dataVolume, keysVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: testCustomPath}, keysMount},
		},
		{
			name:        "a mountPath that is not in its shortest form is cleaned, as the agent needs it",
			mountPath:   "/data//grafana/",
			wantVolumes: []corev1.Volume{dataVolume, keysVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: testCustomPath}, keysMount},
		},
		{
			name:        "an empty auth block mounts nothing",
			auth:        &treebindv1alpha1.AuthSpec{},
			wantVolumes: []corev1.Volume{dataVolume, keysVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: defaultMountPath}, keysMount},
		},
		{
			name:        "an SSH key Secret is mounted read-only with mode 0444",
			auth:        &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef()},
			wantVolumes: []corev1.Volume{dataVolume, keysVolume, sshVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: defaultMountPath}, keysMount, sshMount},
		},
		{
			// A directory and no subPath, so that the kubelet updates the token when the Secret changes (docs/adr/0049).
			name:        "a token Secret is mounted read-only as a directory with mode 0444",
			auth:        &treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()},
			wantVolumes: []corev1.Volume{dataVolume, keysVolume, tokenVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: defaultMountPath}, keysMount, tokenMount},
		},
		{
			name:        "a known hosts ConfigMap is mounted read-only",
			auth:        &treebindv1alpha1.AuthSpec{KnownHostsConfigMapRef: knownHostsRef()},
			wantVolumes: []corev1.Volume{dataVolume, keysVolume, hostsVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: defaultMountPath}, keysMount, hostsMount},
		},
		{
			name:        "both are mounted next to a custom mountPath",
			mountPath:   testCustomPath,
			auth:        &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef()},
			wantVolumes: []corev1.Volume{dataVolume, keysVolume, sshVolume, hostsVolume},
			wantMounts:  []corev1.VolumeMount{{Name: dataVolumeName, MountPath: testCustomPath}, keysMount, sshMount, hostsMount},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			treebind := newTreebind(testTreebindName)
			treebind.Spec.Target.MountPath = tt.mountPath
			treebind.Spec.Repository.Auth = tt.auth

			pod := mustDesiredStatefulSet(t, treebind, testImage).Spec.Template.Spec
			if !reflect.DeepEqual(pod.Volumes, tt.wantVolumes) {
				t.Errorf("volumes = %+v, want %+v", pod.Volumes, tt.wantVolumes)
			}
			if got := pod.Containers[0].VolumeMounts; !reflect.DeepEqual(got, tt.wantMounts) {
				t.Errorf("volume mounts = %+v, want %+v", got, tt.wantMounts)
			}
		})
	}
}

// The key of a GitHub App is mounted as a directory, read-only, for the agent to read when it makes a token, and the agent is told
// the App and the file by the environment and never the key. The pod gets the volume of temporary files, where the agent keeps
// the token that it makes (docs/adr/0080).
func TestDesiredStatefulSetMountsTheKeyOfAGitHubAppAndGivesTheAgentItsSettings(t *testing.T) {
	plain := newTreebind(testTreebindName)
	app := newTreebind(testTreebindName)
	app.Spec.Repository.URL = httpsRepositoryURL
	app.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}

	pod := mustDesiredStatefulSet(t, app, testImage).Spec.Template.Spec

	mode := sshKeyFileMode
	wantKey := corev1.Volume{Name: githubAppVolumeName, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
		SecretName: testAppKeyName, Items: []corev1.KeyToPath{{Key: testAppKeyKey, Path: testAppKeyKey}}, DefaultMode: &mode,
	}}}
	if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return reflect.DeepEqual(v, wantKey) }) {
		t.Errorf("volumes = %+v, want the Secret of the key as a directory, with mode 0444", pod.Volumes)
	}
	mounts := pod.Containers[0].VolumeMounts
	hasMount := func(want corev1.VolumeMount) bool {
		return slices.ContainsFunc(mounts, func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, want) })
	}
	if !hasMount(corev1.VolumeMount{Name: githubAppVolumeName, MountPath: "/etc/treebind/github-app", ReadOnly: true}) {
		t.Errorf("volume mounts = %+v, want the key mounted read-only at /etc/treebind/github-app", mounts)
	}
	// The token that the agent makes is in memory and not on the disk of the node, in a volume of its own that nothing else uses, and
	// the pod has no volume of temporary files for it that a Treebind with no signing key does not have.
	size := resource.MustParse("64Ki")
	wantToken := corev1.Volume{Name: githubAppTokenVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
		Medium: corev1.StorageMediumMemory, SizeLimit: &size,
	}}}
	if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return reflect.DeepEqual(v, wantToken) }) ||
		!hasMount(corev1.VolumeMount{Name: githubAppTokenVolumeName, MountPath: agentconfig.GitHubAppTokenDir}) {
		t.Errorf("the pod has no volume in memory for the token: %+v, %+v", pod.Volumes, mounts)
	}
	if slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == tmpVolumeName }) {
		t.Errorf("a Treebind that does not sign has the volume of temporary files that is on the disk of the node: %+v", pod.Volumes)
	}
	env := map[string]string{}
	for _, v := range pod.Containers[0].Env {
		env[v.Name] = v.Value
		if v.ValueFrom != nil && strings.Contains(v.Name, "GITHUB_APP") {
			t.Errorf("%s is taken from a Secret, and the key and the numbers are not", v.Name)
		}
	}
	for name, want := range map[string]string{
		agentconfig.EnvGitHubAppID: "123456", agentconfig.EnvGitHubAppInstallationID: "7890123",
		agentconfig.EnvGitHubAppKeyFile: "/etc/treebind/github-app/" + testAppKeyKey,
	} {
		if env[name] != want {
			t.Errorf("%s = %q, want %q", name, env[name], want)
		}
	}
	if _, ok := env[agentconfig.EnvTokenFile]; ok {
		t.Error("the agent is told a token file as well")
	}

	// A Treebind that has none has none of it, and is the pod that it was before.
	before := mustDesiredStatefulSet(t, plain, testImage).Spec.Template
	withApp := mustDesiredStatefulSet(t, app, testImage).Spec.Template
	if reflect.DeepEqual(before, withApp) {
		t.Error("an App changes nothing of the pod")
	}
	app.Spec.Repository.Auth = nil
	app.Spec.Repository.URL = plain.Spec.Repository.URL
	if after := mustDesiredStatefulSet(t, app, testImage).Spec.Template; !reflect.DeepEqual(before, after) {
		t.Errorf("a Treebind with no App has another pod than before:\n%+v\n%+v", before, after)
	}
}

// A Treebind that makes pull requests tells the agent the branch of its own, which is treebind/<namespace>/<name> unless the spec names
// one, and the pod is the same in everything else: a Treebind that does not ask has no such variable and keeps its pod (docs/adr/0082).
func TestDesiredStatefulSetTellsTheAgentTheBranchOfItsPullRequestsAndNothingElseChanges(t *testing.T) {
	app := newTreebind(testTreebindName)
	app.Spec.Repository.URL = httpsRepositoryURL
	app.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}
	before := mustDesiredStatefulSet(t, app, testImage).Spec.Template
	envOf := func(template corev1.PodTemplateSpec) map[string]string {
		env := map[string]string{}
		for _, v := range template.Spec.Containers[0].Env {
			env[v.Name] = v.Value
		}
		return env
	}
	if _, set := envOf(before)[agentconfig.EnvPullRequestBranch]; set {
		t.Fatal("a Treebind that does not ask for pull requests is told a branch for them")
	}

	for name, tt := range map[string]struct {
		spec treebindv1alpha1.PullRequestSpec
		want string
	}{
		"no branch is named": {treebindv1alpha1.PullRequestSpec{}, "treebind/" + app.Namespace + "/" + app.Name},
		"a branch is named":  {treebindv1alpha1.PullRequestSpec{Branch: "sync/docs"}, "sync/docs"},
	} {
		t.Run(name, func(t *testing.T) {
			asking := app.DeepCopy()
			asking.Spec.Sync.PullRequest = &tt.spec

			after := mustDesiredStatefulSet(t, asking, testImage).Spec.Template

			if got := envOf(after)[agentconfig.EnvPullRequestBranch]; got != tt.want {
				t.Errorf("%s = %q, want %q", agentconfig.EnvPullRequestBranch, got, tt.want)
			}
			// Everything else of the pod is what it was: take out the variable, and the hash of the template, which is of the spec that has
			// the setting and so is another, and the templates are the same.
			dropped := func(template corev1.PodTemplateSpec) corev1.PodSpec {
				spec := *template.Spec.DeepCopy()
				spec.Containers[0].Env = slices.DeleteFunc(spec.Containers[0].Env, func(v corev1.EnvVar) bool {
					return v.Name == agentconfig.EnvPullRequestBranch || v.Name == agentconfig.EnvTemplateHash
				})
				return spec
			}
			if without := dropped(after); !reflect.DeepEqual(dropped(before), without) {
				t.Errorf("the pod changed in more than the branch of the pull requests:\n%+v\n%+v", dropped(before), without)
			}
		})
	}
}

// wantPodLabels and wantObjectLabels spell out the labels the objects of the
// Treebind with the given name must carry.
func wantPodLabels(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "treebind",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "sync-agent",
	}
}

func wantObjectLabels(name string) map[string]string {
	labels := wantPodLabels(name)
	labels["app.kubernetes.io/managed-by"] = "treebind-operator"
	return labels
}

func TestDesiredStatefulSetShape(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	statefulSet := mustDesiredStatefulSet(t, treebind, testImage)

	if statefulSet.Name != testSyncName || statefulSet.Namespace != treebind.Namespace {
		t.Errorf("name = %s/%s, want %s/%s", statefulSet.Namespace, statefulSet.Name, treebind.Namespace, testSyncName)
	}
	if want := wantObjectLabels(testTreebindName); !reflect.DeepEqual(statefulSet.Labels, want) {
		t.Errorf("labels = %v, want %v", statefulSet.Labels, want)
	}
	if want := wantObjectLabels(testTreebindName); !reflect.DeepEqual(statefulSet.Spec.Template.Labels, want) {
		t.Errorf("pod template labels = %v, want %v", statefulSet.Spec.Template.Labels, want)
	}
	if want := wantPodLabels(testTreebindName); !reflect.DeepEqual(statefulSet.Spec.Selector.MatchLabels, want) {
		t.Errorf("selector = %v, want %v", statefulSet.Spec.Selector.MatchLabels, want)
	}

	spec := statefulSet.Spec
	if spec.Replicas == nil || *spec.Replicas != 1 {
		t.Errorf("replicas = %v, want 1", spec.Replicas)
	}
	if spec.ServiceName != testSyncName {
		t.Errorf("serviceName = %q, want %s", spec.ServiceName, testSyncName)
	}
	if spec.UpdateStrategy.Type != appsv1.RollingUpdateStatefulSetStrategyType {
		t.Errorf("updateStrategy = %q, want RollingUpdate", spec.UpdateStrategy.Type)
	}
	if spec.PodManagementPolicy != appsv1.ParallelPodManagement {
		t.Errorf("podManagementPolicy = %q, want Parallel", spec.PodManagementPolicy)
	}
	if len(spec.VolumeClaimTemplates) != 0 {
		t.Errorf("volumeClaimTemplates = %v, want none", spec.VolumeClaimTemplates)
	}
}

func TestDesiredStatefulSetAgentContainer(t *testing.T) {
	pod := mustDesiredStatefulSet(t, newTreebind(testTreebindName), testImage).Spec.Template.Spec

	if pod.SecurityContext == nil || pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot ||
		pod.SecurityContext.SeccompProfile == nil ||
		pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("pod securityContext = %+v, want runAsNonRoot and the RuntimeDefault seccomp profile",
			pod.SecurityContext)
	}
	if len(pod.Containers) != 1 {
		t.Fatalf("containers = %d, want 1", len(pod.Containers))
	}
	container := pod.Containers[0]
	if container.Name != agentContainerName || container.Image != testImage {
		t.Errorf("container = %s with image %s, want %s with image %s",
			container.Name, container.Image, agentContainerName, testImage)
	}
	if len(container.Command) != 0 || len(container.Args) != 0 {
		t.Errorf("command = %v, args = %v, want neither", container.Command, container.Args)
	}
	security := container.SecurityContext
	if security == nil || security.AllowPrivilegeEscalation == nil || *security.AllowPrivilegeEscalation ||
		security.ReadOnlyRootFilesystem == nil || !*security.ReadOnlyRootFilesystem ||
		security.Capabilities == nil || !reflect.DeepEqual(security.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Errorf("container securityContext = %+v, want no privilege escalation, a read-only root and ALL dropped",
			security)
	}
	// A request of ephemeral storage and no limit of it (docs/adr/0062).
	wantResources := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:              resource.MustParse("10m"),
			corev1.ResourceMemory:           resource.MustParse("32Mi"),
			corev1.ResourceEphemeralStorage: resource.MustParse("128Mi"),
		},
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
	}
	if !reflect.DeepEqual(container.Resources, wantResources) {
		t.Errorf("resources = %+v, want %+v", container.Resources, wantResources)
	}
}

func TestTemplateHash(t *testing.T) {
	hashOf := func(mutate func(*treebindv1alpha1.Treebind), image string) string {
		t.Helper()
		treebind := newTreebind(testTreebindName)
		mutate(treebind)
		return mustDesiredStatefulSet(t, treebind, image).Annotations[templateHashAnnotation]
	}
	none := func(*treebindv1alpha1.Treebind) {}

	base := hashOf(none, testImage)
	if base == "" {
		t.Fatalf("annotation %s is empty", templateHashAnnotation)
	}

	tests := []struct {
		name       string
		mutate     func(*treebindv1alpha1.Treebind)
		image      string
		wantChange bool
	}{
		{name: "the same input gives the same hash", mutate: none, image: testImage},
		{
			name:   "the default mountPath and an explicit /work are the same template",
			mutate: func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.MountPath = defaultMountPath },
			image:  testImage,
		},
		{
			name:       "another image changes it",
			mutate:     none,
			image:      "example.com/treebind-agent:v2",
			wantChange: true,
		},
		{
			name:       "another mountPath changes it",
			mutate:     func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.MountPath = testCustomPath },
			image:      testImage,
			wantChange: true,
		},
		{
			name: "an SSH key Secret changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef()}
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "the repository changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "https://example.com/other/repository.git"
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "the branch changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.Branch = "release"
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "the direction of the sync changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.Direction = treebindv1alpha1.SyncDirectionPull
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "the interval of the sync changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name:   "a spec.paths without lists leaves it alone",
			mutate: func(tb *treebindv1alpha1.Treebind) { tb.Spec.Paths = &treebindv1alpha1.PathsSpec{} },
			image:  testImage,
		},
		{
			name: "empty lists leave it alone",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Include: []string{}, Exclude: []string{}}
			},
			image: testImage,
		},
		{
			name: "an include list changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Include: []string{pathsJSON}}
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "an exclude list changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Exclude: []string{pathsTmp}}
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "the default conflict policy, said out, leaves it alone",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.ConflictPolicy = treebindv1alpha1.ConflictPolicyFollowRemote
			},
			image: testImage,
		},
		{
			name: "followLocal changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.ConflictPolicy = treebindv1alpha1.ConflictPolicyFollowLocal
			},
			image:      testImage,
			wantChange: true,
		},
		{
			name: "a settle time changes it",
			mutate: func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.SettleTime = &metav1.Duration{Duration: time.Minute}
			},
			image:      testImage,
			wantChange: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hashOf(tt.mutate, tt.image)
			if changed := got != base; changed != tt.wantChange {
				t.Errorf("hash changed = %v, want %v", changed, tt.wantChange)
			}
		})
	}
}

// A change of a list replaces the sync pod, and so does taking a list away.
func TestTemplateHashFollowsTheLists(t *testing.T) {
	states := []*treebindv1alpha1.PathsSpec{
		nil,
		{Include: []string{pathsJSON}},
		{Include: []string{pathsJSON, "*.yaml"}},
		{Include: []string{pathsJSON, "*.yaml"}, Exclude: []string{pathsTmp}},
		{Exclude: []string{pathsTmp}},
		{Exclude: []string{"*.bak"}},
		{Include: []string{pathsTmp}},
		nil,
	}
	hashes := make([]string, len(states))
	for i, paths := range states {
		treebind := newTreebind(testTreebindName)
		treebind.Spec.Paths = paths
		hashes[i] = mustDesiredStatefulSet(t, treebind, testImage).Annotations[templateHashAnnotation]
		if i > 0 && hashes[i] == hashes[i-1] {
			t.Errorf("going from %+v to %+v leaves the hash as it was, so the pod is not replaced", states[i-1], paths)
		}
	}
	if hashes[0] != hashes[len(hashes)-1] {
		t.Errorf("a Treebind whose lists are taken away has the hash %s, and %s before it had any",
			hashes[len(hashes)-1], hashes[0])
	}
}

func TestTemplateHashFollowsTheConflictPolicyThroughFollowLocalOnly(t *testing.T) {
	// The default is not a state of the pod: "" and followRemote are the template of the operator before.
	hashOf := func(policy treebindv1alpha1.ConflictPolicy) string {
		treebind := newTreebind(testTreebindName)
		treebind.Spec.Sync.ConflictPolicy = policy
		return mustDesiredStatefulSet(t, treebind, testImage).Annotations[templateHashAnnotation]
	}
	unset, remote, local := hashOf(""), hashOf(treebindv1alpha1.ConflictPolicyFollowRemote), hashOf(treebindv1alpha1.ConflictPolicyFollowLocal)

	if unset != remote {
		t.Errorf("a Treebind that says followRemote has the hash %s, and %s when it says nothing: the pod would be replaced for the default", remote, unset)
	}
	if local == remote {
		t.Error("followLocal leaves the hash as it was, so the pod is not replaced and keeps the old policy")
	}
	if again := hashOf(treebindv1alpha1.ConflictPolicyFollowRemote); again != unset {
		t.Errorf("going back to followRemote gives the hash %s, and %s before: the pod would not be put back", again, unset)
	}
}

func TestTemplateHashFollowsTheCapOnDeletions(t *testing.T) {
	limit := func(n int32) *int32 { return &n }
	states := []*int32{nil, limit(100), limit(250), limit(1), nil}
	hashes := make([]string, len(states))
	for i, state := range states {
		treebind := newTreebind(testTreebindName)
		treebind.Spec.Sync.MaxDeletions = state
		hashes[i] = mustDesiredStatefulSet(t, treebind, testImage).Annotations[templateHashAnnotation]
		if i > 0 && hashes[i] == hashes[i-1] {
			t.Errorf("going from %v to %v leaves the hash as it was, so the pod is not replaced and keeps the old cap", states[i-1], state)
		}
	}
	if hashes[0] != hashes[len(hashes)-1] {
		t.Errorf("a Treebind whose cap is taken away has the hash %s, and %s before it had one", hashes[len(hashes)-1], hashes[0])
	}
}

// The pod template of a Treebind without lists is the one that the operator wrote before it passed
// the lists on, byte for byte, so that upgrading the operator replaces none of those sync pods
// (#87). The hashes are those of commit 2eb611c. A change that alters them replaces every such pod,
// and has to say so.
//
// The template is now given its own hash as a variable (#214), which replaces every sync pod once, so
// the hash of the whole template, in the annotation, is no longer the one of that commit. The hash of
// the rest of it is, and that is the value of the variable: the annotation that a StatefulSet of the
// operator before has is the value that the new one gives the agent, and so it differs from the new
// annotation and the template is rewritten, once.
//
// Every sync pod now says fsGroupChangePolicy: OnRootMismatch (docs/adr/0061), and its sync container
// requests ephemeral storage (docs/adr/0062). Each replaces every sync pod once more, and the hashes
// are those of both.
//
// Every sync pod now mounts the floor under its pull interval and is told where it is (docs/adr/0091), which
// replaces every sync pod once more, at the upgrade that brings the agent that reads it. The hashes are of that too.
func TestATemplateWithoutListsIsTheOneOfTheOperatorBefore(t *testing.T) {
	full := func() *treebindv1alpha1.Treebind {
		treebind := newTreebind(testTreebindName)
		treebind.Namespace = testNamespace
		treebind.Spec.Target.MountPath = testCustomPath
		treebind.Spec.Target.SubPath = subPathNested
		treebind.Spec.Repository.URL = "ssh://git@example.com/acme/dashboards.git"
		treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
			SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(),
		}
		treebind.Spec.Sync.Interval = &metav1.Duration{Duration: 90 * time.Second}
		return treebind
	}
	for name, tt := range map[string]struct {
		treebind func() *treebindv1alpha1.Treebind
		want     string
	}{
		"a Treebind with the defaults": {
			func() *treebindv1alpha1.Treebind { return newTreebind(testTreebindName) },
			"bcffc7f3f1c679d57568056446c6b900ab5f47b388b38af38eb083cf94873de1",
		},
		"a Treebind with every other field": {full, "9beff5e483875ef5c38b2eebf43ae99e5f3ce2b432c5842299f0fe02579fbdae"},
	} {
		for _, paths := range withoutLists() {
			treebind := tt.treebind()
			treebind.Spec.Paths = paths
			statefulSet := mustDesiredStatefulSet(t, treebind, testImage)
			if got := templateHashVariable(t, statefulSet); got != tt.want {
				t.Errorf("%s and spec.paths %+v: hash %s, want %s, which the operator wrote before. If the change "+
					"of the template is meant, upgrading the operator replaces every sync pod: say so, and pin the new hash",
					name, paths, got, tt.want)
			}
			if got := statefulSet.Annotations[templateHashAnnotation]; got == tt.want {
				t.Errorf("%s and spec.paths %+v: the annotation is %s, the one that the operator wrote before, so a "+
					"StatefulSet of it is not rewritten and its sync pod never gets the hash of its template",
					name, paths, got)
			}
		}
	}
}

func TestDesiredService(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	service := desiredService(treebind)

	if service.Name != testSyncName || service.Namespace != treebind.Namespace {
		t.Errorf("name = %s/%s, want %s/%s", service.Namespace, service.Name, treebind.Namespace, testSyncName)
	}
	if service.Spec.ClusterIP != corev1.ClusterIPNone {
		t.Errorf("clusterIP = %q, want None", service.Spec.ClusterIP)
	}
	if len(service.Spec.Ports) != 0 {
		t.Errorf("ports = %v, want none", service.Spec.Ports)
	}
	if !service.Spec.PublishNotReadyAddresses {
		t.Error("publishNotReadyAddresses = false: the name of the sync pod would not resolve until it is ready, " +
			"which it is not before its first sync, so the operator could not reach the agent")
	}
	statefulSet := mustDesiredStatefulSet(t, treebind, testImage)
	if !reflect.DeepEqual(service.Spec.Selector, statefulSet.Spec.Selector.MatchLabels) {
		t.Errorf("selector = %v, want the StatefulSet selector %v",
			service.Spec.Selector, statefulSet.Spec.Selector.MatchLabels)
	}
	if !reflect.DeepEqual(service.Labels, statefulSet.Labels) {
		t.Errorf("labels = %v, want %v", service.Labels, statefulSet.Labels)
	}
}

// agentContainer returns the agent container of a desired StatefulSet.
func agentContainer(t *testing.T, treebind *treebindv1alpha1.Treebind) (corev1.Container, corev1.PodSpec) {
	t.Helper()
	pod := mustDesiredStatefulSet(t, treebind, testImage).Spec.Template.Spec
	if len(pod.Containers) != 1 || pod.Containers[0].Name != agentContainerName {
		t.Fatalf("containers = %+v, want one called %s", pod.Containers, agentContainerName)
	}
	return pod.Containers[0], pod
}

func TestAgentGetsNoKubernetesCredential(t *testing.T) {
	_, pod := agentContainer(t, newTreebind(testTreebindName))

	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Errorf("automountServiceAccountToken = %v, want false: the agent holds no credential (ADR 0011)",
			pod.AutomountServiceAccountToken)
	}
}

func TestAgentEnvironment(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	treebind.Namespace = testNamespace
	treebind.Spec.Target.MountPath = testCustomPath

	container, _ := agentContainer(t, treebind)

	want := []corev1.EnvVar{
		{Name: "TREEBIND_NAME", Value: testTreebindName},
		{Name: "TREEBIND_NAMESPACE", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
		}},
		{Name: "TREEBIND_MOUNT_PATH", Value: testCustomPath},
		{Name: "TREEBIND_REPO_URL", Value: httpsRepositoryURL},
		{Name: "TREEBIND_REPO_BRANCH", Value: branchMain},
		{Name: "TREEBIND_SYNC_DIRECTION", Value: "bidirectional"},
		{Name: "TREEBIND_POD_NAME", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: fieldPodName},
		}},
		{Name: "TREEBIND_STATUS_ADDR", Value: ":8080"},
		{Name: "TREEBIND_STATUS_ISSUER", Value: testIssuer},
		{Name: "TREEBIND_STATUS_AUDIENCE", Value: "treebind.example.org/" + testNamespace + "/" + testTreebindName},
		{Name: "TREEBIND_STATUS_SUBJECT", Value: testSubject},
		{Name: "TREEBIND_STATUS_KEYS_FILE", Value: "/etc/treebind/status/jwks.json"},
		{Name: "TREEBIND_PULL_FLOOR_FILE", Value: "/etc/treebind/status/pull-floor"},
	}
	// The hash of the rest of the template comes last. Its value is held by TestThePodTemplateHoldsTheHashOfTheRestOfIt.
	n := len(container.Env)
	if n == 0 || container.Env[n-1].Name != agentconfig.EnvTemplateHash {
		t.Fatalf("the last variable is not %s: env = %+v", agentconfig.EnvTemplateHash, container.Env)
	}
	if got := container.Env[:n-1]; !reflect.DeepEqual(got, want) {
		t.Errorf("env = %+v\nwant %+v", got, want)
	}
}

// With every setting the variables come in the order of the file, and the lists of spec.paths come
// as JSON after the name of the pod.
func TestAgentEnvironmentWithEverySetting(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Target.SubPath = subPathNested
	treebind.Spec.Repository.URL = sshRepositoryURL
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
		SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(),
	}
	treebind.Spec.Sync.Interval = &metav1.Duration{Duration: time.Minute}
	treebind.Spec.Paths = &treebindv1alpha1.PathsSpec{
		Include: []string{pathsJSON, "a<b>&c"}, Exclude: []string{pathsTmp, "$$x"},
	}

	container, _ := agentContainer(t, treebind)

	names := make([]string, 0, len(container.Env))
	for _, variable := range container.Env {
		names = append(names, variable.Name)
	}
	want := []string{
		agentconfig.EnvName, agentconfig.EnvNamespace, agentconfig.EnvMountPath, agentconfig.EnvSubPath,
		agentconfig.EnvRepoURL, agentconfig.EnvRepoBranch, agentconfig.EnvSyncInterval, agentconfig.EnvSyncDirection,
		agentconfig.EnvPodName, agentconfig.EnvPathsInclude, agentconfig.EnvPathsExclude, agentconfig.EnvSSHKeyFile,
		agentconfig.EnvKnownHostsFile, agentconfig.EnvStatusAddr, agentconfig.EnvStatusIssuer,
		agentconfig.EnvStatusAudience, agentconfig.EnvStatusSubject, agentconfig.EnvStatusKeysFile, agentconfig.EnvPullFloorFile,
		agentconfig.EnvTemplateHash,
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("variables = %v\nwant        %v", names, want)
	}
	env := agentEnvironmentOf(container)
	if got, want := env[agentconfig.EnvPathsInclude], `["*.json","a\u003cb\u003e\u0026c"]`; got != want {
		t.Errorf("%s = %s, want %s", agentconfig.EnvPathsInclude, got, want)
	}
	if got, want := env[agentconfig.EnvPathsExclude], `["*.tmp","\u0024\u0024x"]`; got != want {
		t.Errorf("%s = %s, want %s", agentconfig.EnvPathsExclude, got, want)
	}
}

// The agent exits with code 2 on a setting it does not accept, and a restart does
// not cure that, so what the operator puts in the pod has to pass the agent's own
// checks. This reads the environment the way the kubelet gives it to the agent.
func TestTheAgentAcceptsTheEnvironmentItIsGiven(t *testing.T) {
	for name, mountPath := range map[string]string{
		"the default mount path": "",
		"a custom one":           testCustomPath,
		"one that is not clean":  "/work//data/",
	} {
		t.Run(name, func(t *testing.T) {
			treebind := newTreebind(testTreebindName)
			treebind.Namespace = testNamespace
			treebind.Spec.Target.MountPath = mountPath
			container, _ := agentContainer(t, treebind)

			env := map[string]string{}
			for _, variable := range container.Env {
				if variable.ValueFrom != nil {
					env[variable.Name] = testNamespace // metadata.namespace, the only field the pod reads
					continue
				}
				env[variable.Name] = variable.Value
			}
			config, err := agentconfig.FromEnv(func(name string) string { return env[name] })

			if err != nil {
				t.Fatalf("the agent refuses the environment of its own pod: %v", err)
			}
			if config.Namespace != testNamespace || config.Name != testTreebindName ||
				config.StatusAudience != "treebind.example.org/"+testNamespace+"/"+testTreebindName {
				t.Errorf("the agent reads %+v", config)
			}
			// The mount path in the environment is where the volume is mounted.
			mounted := ""
			for _, mount := range container.VolumeMounts {
				if mount.Name == dataVolumeName {
					mounted = mount.MountPath
				}
			}
			if config.MountPath != mounted {
				t.Errorf("the agent writes to %s, the claim is mounted at %s", config.MountPath, mounted)
			}
		})
	}
}

func TestProbesAskThePortTheAgentListensOn(t *testing.T) {
	container, _ := agentContainer(t, newTreebind(testTreebindName))

	if len(container.Ports) != 1 || container.Ports[0].ContainerPort != 8080 || container.Ports[0].Name != "status" {
		t.Fatalf("ports = %+v, want 8080 called status", container.Ports)
	}
	for name, tt := range map[string]struct {
		probe *corev1.Probe
		path  string
	}{
		"readiness": {container.ReadinessProbe, "/readyz"},
		"liveness":  {container.LivenessProbe, "/healthz"},
	} {
		if tt.probe == nil || tt.probe.HTTPGet == nil {
			t.Fatalf("the %s probe is not an HTTP probe: %+v", name, tt.probe)
		}
		get := tt.probe.HTTPGet
		if get.Path != tt.path || get.Port.String() != "status" {
			t.Errorf("the %s probe asks %s on %s, want %s on status", name, get.Path, get.Port.String(), tt.path)
		}
		if tt.probe.PeriodSeconds != 10 || tt.probe.TimeoutSeconds != 2 || tt.probe.FailureThreshold != 3 {
			t.Errorf("the %s probe timing is %+v", name, tt.probe)
		}
	}
}

func TestEveryAgentIsCalledWithItsOwnAudience(t *testing.T) {
	first, second := newTreebind("first"), newTreebind("second")
	other := newTreebind("first")
	other.Namespace = "elsewhere"

	audiences := map[string]bool{statusAudience(first): true, statusAudience(second): true, statusAudience(other): true}

	if len(audiences) != 3 {
		t.Errorf("two Treebinds share an audience: %v", audiences)
	}
	if want := "treebind.example.org/" + first.Namespace + "/first"; statusAudience(first) != want {
		t.Errorf("audience = %s, want %s", statusAudience(first), want)
	}
}

func TestTheOperatorWillNotStartAgentsThatCannotCheckItsToken(t *testing.T) {
	for name, reconciler := range map[string]*TreebindReconciler{
		"no issuer":  {StatusSubject: testSubject},
		"no subject": {StatusIssuer: testIssuer},
	} {
		// The manager is nil, so an error of the controller builder would pass for
		// the refusal: the text has to be the operator's own.
		if err := reconciler.SetupWithManager(nil); err == nil || !strings.Contains(err.Error(), "issuer and the subject") {
			t.Errorf("%s: SetupWithManager returned %v, want the refusal of the operator", name, err)
		}
	}
}

func TestNoPodTemplateForAgentsThatCannotCheckTheOperatorsToken(t *testing.T) {
	for name, agent := range map[string]agentSettings{
		"no issuer":  {Image: testImage, StatusSubject: testSubject},
		"no subject": {Image: testImage, StatusIssuer: testIssuer},
	} {
		if _, err := desiredStatefulSet(newTreebind(testTreebindName), agent); err == nil {
			t.Errorf("%s: a StatefulSet was built", name)
		}
	}
}

// A pod that signs its commits has the volume of temporary files as well, and the token is still in the volume of its own.
func TestAGitHubAppAndASigningKeyHaveTheirOwnVolumes(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Repository.URL = httpsRepositoryURL
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}
	treebind.Spec.Sync.Direction = treebindv1alpha1.SyncDirectionBidirectional
	treebind.Spec.Commit = &treebindv1alpha1.CommitSpec{Signing: &treebindv1alpha1.SigningSpec{SSHKeySecretRef: *sshKeyRef()}}

	pod := mustDesiredStatefulSet(t, treebind, testImage).Spec.Template.Spec

	for _, name := range []string{tmpVolumeName, githubAppTokenVolumeName, githubAppVolumeName} {
		if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == name }) {
			t.Errorf("volumes = %+v, want %s among them", pod.Volumes, name)
		}
	}
}
