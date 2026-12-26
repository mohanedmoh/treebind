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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/status"
)

// testClaimVolume is the volume of the application's pod that holds the claim, which the sidecar mounts.
const testClaimVolume = "grafana-storage"

// testAppPod is the name of a pod of the application in the tests of the sidecar.
const testAppPod = "app-a"

// The addresses of the pods of the tests.
const (
	testPodIP       = "10.0.0.7"
	testFirstPodIP  = "10.0.0.1"
	testSecondPodIP = "10.0.0.2"
	testCommit      = "abc"
)

var testAgent = agentSettings{Image: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject}

func sidecarTreebind() *treebindv1alpha1.Treebind {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
	return treebind
}

func mustDesiredSidecar(t *testing.T, treebind *treebindv1alpha1.Treebind, agent agentSettings) sidecarParts {
	t.Helper()
	parts, err := desiredSidecar(treebind, agent, testClaimVolume)
	if err != nil {
		t.Fatalf("desiredSidecar() error = %v", err)
	}
	return parts
}

func envOf(container corev1.Container, name string) (corev1.EnvVar, bool) {
	for _, variable := range container.Env {
		if variable.Name == name {
			return variable, true
		}
	}
	return corev1.EnvVar{}, false
}

// A native sidecar starts before the application and does not hold it up, stops after it, and lets the pod of a Job
// finish. It has no probe that makes the pod unready, since a standby never passes the readiness probe of the agent
// (R-45), and keeps the liveness probe, which restarts only this container.
func TestTheSidecarIsANativeSidecarThatNeverMakesThePodUnready(t *testing.T) {
	container := mustDesiredSidecar(t, sidecarTreebind(), testAgent).Container

	if container.RestartPolicy == nil || *container.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		t.Errorf("restartPolicy = %v, want Always", container.RestartPolicy)
	}
	if container.ReadinessProbe != nil || container.StartupProbe != nil {
		t.Errorf("readiness = %+v, startup = %+v, want neither: they would make the pod of the application unready",
			container.ReadinessProbe, container.StartupProbe)
	}
	live := container.LivenessProbe
	if live == nil || live.HTTPGet == nil || live.HTTPGet.Path != status.HealthPath ||
		live.HTTPGet.Port != intstr.FromInt32(sidecarStatusPort) {
		t.Errorf("liveness = %+v, want the health path on port %d", live, sidecarStatusPort)
	}
}

// The application is likely to listen on 8080, and the two share the network of the pod.
func TestTheSidecarServesItsStatusOnAPortOfItsOwn(t *testing.T) {
	container := mustDesiredSidecar(t, sidecarTreebind(), testAgent).Container

	addr, found := envOf(container, agentconfig.EnvStatusAddr)
	if !found || addr.Value != ":18080" {
		t.Errorf("%s = %+v, want :18080", agentconfig.EnvStatusAddr, addr)
	}
	if sidecarStatusPort == statusPort {
		t.Errorf("the sidecar uses the port of the sync pod, %d", statusPort)
	}
	if len(container.Ports) != 1 || container.Ports[0].ContainerPort != sidecarStatusPort {
		t.Errorf("ports = %+v, want the status port", container.Ports)
	}
}

// The claim is the one of the application's pod: the sidecar mounts the volume of the pod that holds it, and makes
// no volume of the claim itself.
func TestTheSidecarMountsTheVolumeOfTheClaimThatThePodHas(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Spec.Target.MountPath = "/var/lib/grafana/"
	parts := mustDesiredSidecar(t, treebind, testAgent)

	want := corev1.VolumeMount{Name: testClaimVolume, MountPath: "/var/lib/grafana"}
	if !hasMount(parts.Container, want) {
		t.Errorf("mounts = %+v, want %+v", parts.Container.VolumeMounts, want)
	}
	for _, volume := range parts.Volumes {
		if volume.PersistentVolumeClaim != nil || volume.Name == testClaimVolume {
			t.Errorf("volume %+v: the pod has the volume of the claim already", volume)
		}
	}
}

// Every volume that the sidecar adds is one that the application's author did not name, so that it cannot be a volume of
// the same name that the pod has already: data, tmp and token are names that other pods use.
func TestTheVolumesOfTheSidecarCannotMeetTheOnesThePodHas(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
		SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(), TokenSecretRef: tokenRef(),
	}
	treebind.Spec.Sync.Direction = treebindv1alpha1.SyncDirectionBidirectional
	treebind.Spec.Commit = &treebindv1alpha1.CommitSpec{Signing: &treebindv1alpha1.SigningSpec{SSHKeySecretRef: *sshKeyRef()}}
	agent := testAgent
	agent.ArbitraryUserID = true
	parts := mustDesiredSidecar(t, treebind, agent)

	have := map[string]bool{}
	for _, volume := range parts.Volumes {
		have[volume.Name] = true
		if !strings.HasPrefix(volume.Name, "treebind-") {
			t.Errorf("volume %q does not start with treebind-", volume.Name)
		}
	}
	for _, container := range append([]corev1.Container{parts.Container}, parts.InitContainers...) {
		for _, mount := range container.VolumeMounts {
			if mount.Name != testClaimVolume && !have[mount.Name] {
				t.Errorf("%s mounts %q, which is neither the volume of the claim nor one of the sidecar's", container.Name, mount.Name)
			}
		}
	}
	for _, name := range []string{"treebind-ssh-key", "treebind-token", "treebind-known-hosts", "treebind-tmp", "treebind-passwd"} {
		if !have[name] {
			t.Errorf("volumes = %v, want %s", have, name)
		}
	}
	if parts.Annotations[safeToEvictLocalVolumes] == "" {
		t.Fatalf("annotations = %v, want the volumes that are not worth keeping a node for", parts.Annotations)
	}
	for name := range strings.SplitSeq(parts.Annotations[safeToEvictLocalVolumes], ",") {
		if !have[name] {
			t.Errorf("the annotation names %q, which is no volume of the sidecar", name)
		}
	}
}

// The agent holds no Kubernetes credential (NFR-16): whatever the pod mounts of its service account, an empty directory is
// in the place of it for this container and for the init container before it.
func TestTheSidecarHasNoKubernetesCredential(t *testing.T) {
	agent := testAgent
	agent.ArbitraryUserID = true
	parts := mustDesiredSidecar(t, sidecarTreebind(), agent)

	if len(parts.InitContainers) == 0 {
		t.Fatalf("no init container: the passwd file was asked for")
	}
	var shadow *corev1.Volume
	for i := range parts.Volumes {
		if parts.Volumes[i].Name == "treebind-no-token" {
			shadow = &parts.Volumes[i]
		}
	}
	if shadow == nil || shadow.EmptyDir == nil {
		t.Fatalf("volumes = %+v, want an empty directory named treebind-no-token", parts.Volumes)
	}
	for _, container := range append([]corev1.Container{parts.Container}, parts.InitContainers...) {
		want := corev1.VolumeMount{Name: "treebind-no-token", MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true}
		if !hasMount(container, want) {
			t.Errorf("%s mounts = %+v, want %+v", container.Name, container.VolumeMounts, want)
		}
	}
}

// The pod passes the restricted profile of Pod Security whatever the application's pod says, since the container says it
// itself.
func TestTheSidecarKeepsTheSecurityOfTheSyncPod(t *testing.T) {
	security := mustDesiredSidecar(t, sidecarTreebind(), testAgent).Container.SecurityContext

	if security == nil || security.RunAsNonRoot == nil || !*security.RunAsNonRoot ||
		security.ReadOnlyRootFilesystem == nil || !*security.ReadOnlyRootFilesystem ||
		security.AllowPrivilegeEscalation == nil || *security.AllowPrivilegeEscalation ||
		security.Capabilities == nil || !slices.Equal(security.Capabilities.Drop, []corev1.Capability{"ALL"}) ||
		security.SeccompProfile == nil || security.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("securityContext = %+v, want non-root, read-only root, no escalation, all capabilities dropped, RuntimeDefault", security)
	}
}

// spec.agent says which user the agent runs as, and a user that is set alone gets the group of the image, as in the sync pod.
func TestTheSidecarRunsAsTheUserThatSpecAgentSays(t *testing.T) {
	treebind := sidecarTreebind()
	user := int64(2000)
	treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{RunAsUser: &user}
	security := mustDesiredSidecar(t, treebind, testAgent).Container.SecurityContext

	if security.RunAsUser == nil || *security.RunAsUser != user || security.RunAsGroup == nil || *security.RunAsGroup != imageGroupID {
		t.Errorf("user = %v, group = %v, want %d and %d", security.RunAsUser, security.RunAsGroup, user, imageGroupID)
	}
}

// The name of the pod is the holder of the writer lock, and the hash of what the sidecar was made of is how the operator
// tells a report of the spec from one of the spec before.
func TestTheSidecarKnowsItsPodAndTheTemplateItWasMadeOf(t *testing.T) {
	treebind := sidecarTreebind()
	container := mustDesiredSidecar(t, treebind, testAgent).Container

	pod, found := envOf(container, agentconfig.EnvPodName)
	if !found || pod.ValueFrom == nil || pod.ValueFrom.FieldRef == nil || pod.ValueFrom.FieldRef.FieldPath != fieldPodName {
		t.Errorf("%s = %+v, want the name of the pod from the downward API", agentconfig.EnvPodName, pod)
	}
	want, err := agentTemplateHash(treebind, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := envOf(container, agentconfig.EnvTemplateHash); got.Value != want {
		t.Errorf("%s = %q, want %q: the hash that the poller expects", agentconfig.EnvTemplateHash, got.Value, want)
	}
}

// The name that the application's author gave the volume of the claim is no part of the spec, so it is none of the hash.
func TestTheHashOfTheSidecarDoesNotDependOnTheNameOfTheVolumeOfTheClaim(t *testing.T) {
	treebind := sidecarTreebind()
	first, err := desiredSidecar(treebind, testAgent, "one")
	if err != nil {
		t.Fatal(err)
	}
	second, err := desiredSidecar(treebind, testAgent, "another")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := envOf(first.Container, agentconfig.EnvTemplateHash)
	b, _ := envOf(second.Container, agentconfig.EnvTemplateHash)
	if a.Value == "" || a.Value != b.Value {
		t.Errorf("hashes = %q and %q, want the same", a.Value, b.Value)
	}
}

// Only what the spec says changes the hash, and the sidecar and the sync pod do not give the same one, so that a report of
// one is never taken for the other's.
func TestTheHashOfTheSidecarChangesWithTheSpecAndIsNotTheSyncPodsHash(t *testing.T) {
	treebind := sidecarTreebind()
	before, err := agentTemplateHash(treebind, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	treebind.Spec.Repository.URL += "x"
	after, err := agentTemplateHash(treebind, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	standalone := sidecarTreebind()
	standalone.Spec.Placement.Mode = treebindv1alpha1.PlacementModeStandalone
	syncPod, err := agentTemplateHash(standalone, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	if before == after || before == syncPod {
		t.Errorf("hashes: before = %s, after the change = %s, of the sync pod = %s, want three", before, after, syncPod)
	}
}

// The sidecar and the sync pod are made of the same function, so that a setting that the sync pod has, the sidecar has:
// nothing but the port of the status and the hash differs in the environment.
func TestTheSidecarGetsTheEnvironmentOfTheSyncPod(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Spec.Target.SubPath = "site"
	treebind.Spec.Repository.Branch = "main"
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef()}
	treebind.Spec.Sync.Direction = treebindv1alpha1.SyncDirectionBidirectional

	standalone := treebind.DeepCopy()
	standalone.Spec.Placement.Mode = treebindv1alpha1.PlacementModeStandalone
	template, err := desiredPodTemplate(standalone, testAgent, nil)
	if err != nil {
		t.Fatal(err)
	}
	syncEnv := withoutVariables(template.Spec.Containers[0].Env, agentconfig.EnvStatusAddr, agentconfig.EnvTemplateHash)
	sidecarEnv := withoutVariables(mustDesiredSidecar(t, treebind, testAgent).Container.Env, agentconfig.EnvStatusAddr, agentconfig.EnvTemplateHash)

	if len(syncEnv) < 10 {
		t.Fatalf("the sync pod has %d variables, which is too few to say anything", len(syncEnv))
	}
	if !slices.EqualFunc(syncEnv, sidecarEnv, func(a, b corev1.EnvVar) bool { return a.Name == b.Name && a.Value == b.Value }) {
		t.Errorf("environment of the sidecar = %+v, want that of the sync pod = %+v", sidecarEnv, syncEnv)
	}
}

// hasMount says whether the container has the mount, by the name, the path and whether it is read-only.
func hasMount(container corev1.Container, want corev1.VolumeMount) bool {
	return slices.ContainsFunc(container.VolumeMounts, func(have corev1.VolumeMount) bool {
		return have.Name == want.Name && have.MountPath == want.MountPath && have.ReadOnly == want.ReadOnly
	})
}

func withoutVariables(env []corev1.EnvVar, names ...string) []corev1.EnvVar {
	var kept []corev1.EnvVar
	for _, variable := range env {
		if !slices.Contains(names, variable.Name) {
			kept = append(kept, variable)
		}
	}
	return kept
}

func TestNoSidecarForAgentsThatCannotCheckTheOperatorsToken(t *testing.T) {
	if _, err := desiredSidecar(sidecarTreebind(), agentSettings{Image: testImage}, testClaimVolume); err == nil {
		t.Error("a sidecar was built for an agent without an issuer and a subject")
	}
}

func labelledPod(name string, phase corev1.PodPhase, sidecar, running bool) corev1.Pod {
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.PodStatus{Phase: phase}}
	if sidecar {
		pod.Spec.InitContainers = []corev1.Container{{Name: sidecarContainerName}}
	}
	if running {
		pod.Status.PodIP = testPodIP
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: sidecarContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}
	}
	return pod
}

// A pod that is done, as one of a Job, or that is being deleted, syncs nothing and is none of what the operator counts. A pod
// that is Pending counts: it was made and it will start.
func TestOnlyThePodsThatAreAliveAreCounted(t *testing.T) {
	deleted := labelledPod("deleted", corev1.PodRunning, true, true)
	now := metav1.Now()
	deleted.DeletionTimestamp = &now
	noAddress := labelledPod("no-address", corev1.PodPending, true, true)
	noAddress.Status.PodIP = ""
	pods := []corev1.Pod{
		labelledPod("d-pending", corev1.PodPending, true, false), labelledPod("c-done", corev1.PodSucceeded, false, false),
		labelledPod("b-failed", corev1.PodFailed, true, true), deleted, noAddress,
		labelledPod("a-running", corev1.PodRunning, true, true), labelledPod("e-plain", corev1.PodRunning, false, false),
	}

	got := classifySidecarPods(pods)

	if want := []string{"a-running", "d-pending", "no-address"}; !slices.Equal(got.with, want) {
		t.Errorf("with the sidecar = %v, want %v, in the order of the names", got.with, want)
	}
	if want := []string{"e-plain"}; !slices.Equal(got.without, want) {
		t.Errorf("without = %v, want %v", got.without, want)
	}
	if len(got.running) != 1 || got.running[0].Name != "a-running" {
		t.Errorf("running = %v, want a-running alone: a pod with no address cannot be called", got.running)
	}
}

func TestAMessageNamesTheFirstPodsAndCountsTheRest(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e"}
	if got, want := namedPods(names), "a, b, c and 2 more"; got != want {
		t.Errorf("namedPods = %q, want %q", got, want)
	}
	if got, want := namedPods(names[:3]), "a, b, c"; got != want {
		t.Errorf("namedPods = %q, want %q", got, want)
	}
}

// A pod of the application may run all its containers as a user of its own, which the image has no entry for in its passwd
// file, and ssh refuses to run for such a user: the sidecar always gets the file, whatever spec.agent and the settings say.
func TestTheSidecarAlwaysGetsThePasswdFileOfTheUserItRunsAs(t *testing.T) {
	parts := mustDesiredSidecar(t, sidecarTreebind(), testAgent)

	if len(parts.InitContainers) != 1 {
		t.Fatalf("init containers = %+v, want the one that writes the passwd file", parts.InitContainers)
	}
	if !hasMount(parts.Container, corev1.VolumeMount{Name: "treebind-passwd", MountPath: "/etc/passwd", ReadOnly: true}) {
		t.Errorf("mounts = %+v, want the passwd file at /etc/passwd", parts.Container.VolumeMounts)
	}
}

// The container names of the pod of the application are the author's. A name that the sidecar and its init container take
// and the pod has already would make the patched pod invalid, and the pod would not be made.
func TestTheContainersOfTheSidecarHaveNamesOfTheirOwn(t *testing.T) {
	parts := mustDesiredSidecar(t, sidecarTreebind(), testAgent)

	for _, container := range append([]corev1.Container{parts.Container}, parts.InitContainers...) {
		if !strings.HasPrefix(container.Name, "treebind-") {
			t.Errorf("container %q does not start with treebind-", container.Name)
		}
	}
}

// A Secret or a ConfigMap that is misnamed or deleted must not stop the pod of the application from starting (R-45): the
// kubelet holds a pod in ContainerCreating for a volume that is not optional. The agent says what it lacks.
func TestNoSourceOfTheSidecarKeepsTheApplicationFromStarting(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
		SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(), TokenSecretRef: tokenRef(), GitHubApp: gitHubApp(),
	}
	treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: networkOfTheTests()}
	treebind.Spec.Commit = &treebindv1alpha1.CommitSpec{Signing: &treebindv1alpha1.SigningSpec{SSHKeySecretRef: *sshKeyRef()}}
	parts := mustDesiredSidecar(t, treebind, testAgent)

	sources := 0
	for _, volume := range parts.Volumes {
		switch {
		case volume.Secret != nil:
			sources++
			if volume.Secret.Optional == nil || !*volume.Secret.Optional {
				t.Errorf("the Secret volume %s is not optional", volume.Name)
			}
		case volume.ConfigMap != nil:
			sources++
			if volume.ConfigMap.Optional == nil || !*volume.ConfigMap.Optional {
				t.Errorf("the ConfigMap volume %s is not optional", volume.Name)
			}
		}
	}
	if sources < 5 {
		t.Errorf("%d sources in the volumes, want the keys, the token, the App, the known hosts, the signing key and the CAs", sources)
	}
}

// The sync pod keeps them as they were: it is the operator's own pod, and a Secret that is not there is a pod that waits.
func TestTheSyncPodKeepsItsSourcesRequired(t *testing.T) {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef()}

	for _, volume := range mustDesiredStatefulSet(t, treebind, testImage).Spec.Template.Spec.Volumes {
		if volume.Secret != nil && volume.Secret.Optional != nil {
			t.Errorf("the Secret volume %s is optional in the sync pod", volume.Name)
		}
	}
}

func TestAMountThatIsNoVolumeOfTheSidecarIsAnErrorAndNotAPanic(t *testing.T) {
	parts := sidecarParts{Container: corev1.Container{VolumeMounts: []corev1.VolumeMount{{Name: "nowhere"}}}}

	if err := parts.rename(testClaimVolume); err == nil {
		t.Error("rename accepted a mount of a volume that the sidecar does not have")
	}
}

// A pod that shares the network of its node is called at the address of the node, where anything may listen.
func TestAPodOnTheNetworkOfItsNodeIsNotCalled(t *testing.T) {
	pod := labelledPod("host", corev1.PodRunning, true, true)
	pod.Spec.HostNetwork = true

	if got := classifySidecarPods([]corev1.Pod{pod}); len(got.running) != 0 || len(got.with) != 1 {
		t.Errorf("running = %v, with = %v, want it to have the sidecar and not to be called", got.running, got.with)
	}
}

// Ready of a sidecar Treebind is what kubectl wait acts on, and for the sync pod it is true once the agent has synced for the
// first time. A running container says less than that.
func TestAReadySidecarHasSyncedOnce(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Generation = 3
	found := sidecarPods{with: []string{testAppPod}, running: []corev1.Pod{runningPod(testAppPod, testPodIP)}}
	synced := func(state metav1.ConditionStatus, generation int64) *metav1.Condition {
		return &metav1.Condition{Type: treebindv1alpha1.ConditionSynced, Status: state, Reason: "X", ObservedGeneration: generation}
	}

	tests := []struct {
		name       string
		synced     *metav1.Condition
		lastCommit string
		reason     string
	}{
		{"no report yet", nil, "", treebindv1alpha1.ReasonSyncPodNotReady},
		{"a report that says it waits for the first pull", synced(metav1.ConditionUnknown, 3), "", treebindv1alpha1.ReasonSyncPodNotReady},
		{"a sync of the spec before", synced(metav1.ConditionTrue, 2), "", treebindv1alpha1.ReasonSyncPodNotReady},
		{"synced", synced(metav1.ConditionTrue, 3), "", treebindv1alpha1.ReasonSyncPodReady},
		{"a commit that was synced, whatever Synced says now", synced(metav1.ConditionUnknown, 3), testCommit, treebindv1alpha1.ReasonSyncPodReady},
		{"a failure that waits for the repository, after a sync", &metav1.Condition{
			Type: treebindv1alpha1.ConditionSynced, Status: metav1.ConditionFalse, Reason: treebindv1alpha1.ReasonFetchFailed, ObservedGeneration: 3,
		}, testCommit, treebindv1alpha1.ReasonSyncPodReady},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			treebind.Status.LastSyncedCommit = tt.lastCommit

			got := sidecarReadyCondition(treebind, found, tt.synced)

			if got.Reason != tt.reason {
				t.Errorf("Ready = %s %q, want %s", got.Status, got.Reason, tt.reason)
			}
		})
	}
}

// The message of Ready is what kubectl get shows, so it names the reason of Synced whatever Ready is.
func TestReadyOfASidecarNamesTheReasonOfSynced(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Generation = 3
	found := sidecarPods{with: []string{testAppPod}, running: []corev1.Pod{runningPod(testAppPod, testPodIP)}}
	for name, tt := range map[string]struct {
		reason, lastCommit, want string
	}{
		"a person has to act":                        {treebindv1alpha1.ReasonAuthenticationFailed, "", "1 of 1 pods run the sync container, but Synced is False: AuthenticationFailed"},
		"the host does not answer after a sync":      {treebindv1alpha1.ReasonFetchFailed, testCommit, "1 of 1 pods run the sync container, but Synced is False: FetchFailed"},
		"the host has not answered, and none synced": {treebindv1alpha1.ReasonFetchFailed, "", "1 of 1 pods run the sync container, but Synced is False: FetchFailed"},
	} {
		t.Run(name, func(t *testing.T) {
			treebind.Status.LastSyncedCommit = tt.lastCommit

			got := sidecarReadyCondition(treebind, found, syncedCondition(metav1.ConditionFalse, tt.reason, 3))

			if got.Message != tt.want {
				t.Errorf("message = %q, want %q", got.Message, tt.want)
			}
		})
	}
}

// A report of a failed step that waits for a person makes Ready False, as it does for the sync pod.
func TestASidecarWhoseSyncWaitsForAPersonIsNotReady(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Generation = 3
	found := sidecarPods{with: []string{testAppPod}, running: []corev1.Pod{runningPod(testAppPod, testPodIP)}}
	synced := &metav1.Condition{
		Type: treebindv1alpha1.ConditionSynced, Status: metav1.ConditionFalse, Reason: treebindv1alpha1.ReasonSyncFailed, ObservedGeneration: 3,
	}

	got := sidecarReadyCondition(treebind, found, synced)

	if got.Reason != treebindv1alpha1.ReasonNotSynced || got.Status != metav1.ConditionFalse {
		t.Errorf("Ready = %s %q, want False NotSynced", got.Status, got.Reason)
	}
}

// The claim that the operator refuses is as much a reason for Ready to be False when the pods run as when they do not.
func TestARefusedClaimMakesTheSidecarNotReadyWhateverTheContainerIsDoing(t *testing.T) {
	treebind := sidecarTreebind()
	objects := syncObjects{sidecar: &sidecarPods{with: []string{testAppPod}, running: []corev1.Pod{runningPod(testAppPod, testPodIP)}}}
	reconciler := &TreebindReconciler{}

	for _, reason := range []string{treebindv1alpha1.ReasonClaimNotFound, treebindv1alpha1.ReasonBlockVolume, treebindv1alpha1.ReasonReadOnlyClaim} {
		volume := metav1.Condition{Type: treebindv1alpha1.ConditionVolumeReady, Status: metav1.ConditionFalse, Reason: reason}
		synced := &metav1.Condition{Type: treebindv1alpha1.ConditionSynced, Status: metav1.ConditionTrue, ObservedGeneration: treebind.Generation}

		got := reconciler.readyOfSyncObjects(t.Context(), treebind, objects, synced, volume)

		if got.Reason != treebindv1alpha1.ReasonVolumeNotReady {
			t.Errorf("%s: Ready = %s %q, want False VolumeNotReady", reason, got.Status, got.Reason)
		}
	}
}
