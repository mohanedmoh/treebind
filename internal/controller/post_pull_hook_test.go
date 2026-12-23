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
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/notify"
)

const (
	testHookService    = "node-red"
	testHookSecretName = "node-red-api"
	testHookSecretKey  = "admin-token"
)

// postPull is a hook with nothing but what the CRD requires.
func postPull() *treebindv1alpha1.PostPullHookSpec {
	return &treebindv1alpha1.PostPullHookSpec{
		Service: treebindv1alpha1.HookServiceSpec{Name: testHookService, Port: 1880}, Path: "/flows",
	}
}

func treebindWithHook(hook *treebindv1alpha1.PostPullHookSpec) *treebindv1alpha1.Treebind {
	treebind := newTreebind(testTreebindName)
	treebind.Namespace = testNamespace
	treebind.Spec.Hooks = &treebindv1alpha1.HooksSpec{PostPull: hook}
	return treebind
}

// hookOfTheAgent is the call that the agent of the pod of the Treebind makes, read from the environment that the kubelet gives it.
func hookOfTheAgent(treebind *treebindv1alpha1.Treebind) (*notify.Options, error) {
	statefulSet, err := desiredStatefulSet(treebind, testAgent)
	if err != nil {
		return nil, err
	}
	env := environmentAfterTheKubelet(statefulSet.Spec.Template.Spec.Containers[0])
	config, err := agentconfig.FromEnv(func(name string) string { return env[name] })
	return config.PostPull, err
}

// The agent calls what the Treebind says, with the '$' that the kubelet would expand left as they are.
func TestTheAgentIsToldWhatToCallAfterAPull(t *testing.T) {
	hook := postPull()
	hook.Path, hook.Method, hook.Payload = "/api/$(TREEBIND_NAME)/$$?a=%24", treebindv1alpha1.HookMethodPut, treebindv1alpha1.HookPayloadChangedPaths
	hook.Headers = []treebindv1alpha1.HookHeader{
		{Name: "Node-RED-Deployment-Type", Value: "reload"}, {Name: "X-$$", Value: ` "$(TREEBIND_NAME)" <$$> `}, {Name: "X-Empty"},
	}
	hook.Paths = []string{"flows.json", "a$(TREEBIND_NAME)/**"}
	hook.Timeout = &metav1.Duration{Duration: 1500 * time.Millisecond}

	got, err := hookOfTheAgent(treebindWithHook(hook))

	if err != nil {
		t.Fatalf("the agent refuses the environment of its own pod: %v", err)
	}
	want := &notify.Options{
		Namespace: testNamespace, Name: testTreebindName, Service: testHookService, Port: 1880, Path: hook.Path, Method: string(treebindv1alpha1.HookMethodPut),
		Headers: []notify.Header{
			{Name: "Node-RED-Deployment-Type", Value: "reload"}, {Name: "X-$$", Value: ` "$(TREEBIND_NAME)" <$$> `}, {Name: "X-Empty"},
		},
		Paths: hook.Paths, ChangedPaths: true, Timeout: 1500 * time.Millisecond,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the agent calls %+v, want %+v", got, want)
	}
}

// A Treebind made before the CRD had a default, or by a client that leaves it out, has the same call as the default gives.
func TestTheAgentCallsWithTheDefaultsOfTheCRD(t *testing.T) {
	got, err := hookOfTheAgent(treebindWithHook(postPull()))

	want := &notify.Options{Namespace: testNamespace, Name: testTreebindName, Service: testHookService, Port: 1880, Path: "/flows", Method: "POST",
		Timeout: 10 * time.Second}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the agent calls %+v (%v), want %+v", got, err, want)
	}
}

func TestATreebindWithNoHookHasNothingOfOneInItsPod(t *testing.T) {
	plain := newTreebind(testTreebindName)
	plain.Namespace = testNamespace
	want, err := desiredStatefulSet(plain, testAgent)
	if err != nil {
		t.Fatal(err)
	}

	got, err := desiredStatefulSet(treebindWithHook(nil), testAgent)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got.Spec.Template, want.Spec.Template) {
		t.Error("the pod of a Treebind with spec.hooks and no hook in it is not the pod of one without")
	}
	for name := range agentEnvironmentOf(want.Spec.Template.Spec.Containers[0]) {
		if strings.HasPrefix(name, "TREEBIND_HOOK_") {
			t.Errorf("the pod of a Treebind with no hook has %s", name)
		}
	}
}

// The Secret is mounted as a directory that the kubelet updates, and is optional: one that is missing or mistyped fails the call and
// not the sync. The operator never reads it (docs/adr/0094).
func TestTheSecretOfTheHookIsMountedForTheAgentOnly(t *testing.T) {
	for name, test := range map[string]struct {
		auth   treebindv1alpha1.HookAuthSpec
		secret string
		items  []corev1.KeyToPath
		files  [3]string
	}{
		"a token": {
			treebindv1alpha1.HookAuthSpec{BearerTokenSecretRef: &treebindv1alpha1.KeySelector{Name: testHookSecretName, Key: testHookSecretKey}},
			testHookSecretName, []corev1.KeyToPath{{Key: testHookSecretKey, Path: testHookSecretKey}},
			[3]string{"/etc/treebind/hook/" + testHookSecretKey, "", ""},
		},
		"a user": {
			treebindv1alpha1.HookAuthSpec{BasicSecretRef: &treebindv1alpha1.HookSecretRef{Name: "grafana-admin"}},
			"grafana-admin", []corev1.KeyToPath{{Key: "username", Path: "username"}, {Key: "password", Path: "password"}},
			[3]string{"", "/etc/treebind/hook/username", "/etc/treebind/hook/password"},
		},
	} {
		hook := postPull()
		hook.Auth = &test.auth
		treebind := treebindWithHook(hook)

		call, err := hookOfTheAgent(treebind)

		if err != nil {
			t.Fatalf("%s: the agent refuses the environment of its own pod: %v", name, err)
		}
		if got := [3]string{call.TokenFile, call.UsernameFile, call.PasswordFile}; got != test.files {
			t.Errorf("%s: the agent reads %q, want %q", name, got, test.files)
		}
		mode, optional := sshKeyFileMode, true
		volume := corev1.Volume{Name: "hook-credentials", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: test.secret, Items: test.items, DefaultMode: &mode, Optional: &optional,
		}}}
		mount := corev1.VolumeMount{Name: "hook-credentials", MountPath: "/etc/treebind/hook", ReadOnly: true}
		isMount := func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, mount) }
		container, pod := agentContainer(t, treebind)
		if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return reflect.DeepEqual(v, volume) }) {
			t.Errorf("%s: volumes = %+v, want %+v among them", name, pod.Volumes, volume)
		}
		if !slices.ContainsFunc(container.VolumeMounts, isMount) {
			t.Errorf("%s: mounts = %+v, want %+v among them", name, container.VolumeMounts, mount)
		}

		// The container that writes the passwd entry is of the same image, and has no business with the credential.
		beside, err := desiredStatefulSet(treebind, arbitraryUserIDSettings())
		if err != nil {
			t.Fatal(err)
		}
		others := beside.Spec.Template.Spec.InitContainers
		if len(others) != 1 {
			t.Fatalf("%s: init containers = %+v, want the passwd one", name, others)
		}
		if slices.ContainsFunc(others[0].VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == volume.Name }) {
			t.Errorf("%s: the container %s mounts the Secret of the call: %+v", name, others[0].Name, others[0].VolumeMounts)
		}

		treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		sidecar := mustDesiredSidecar(t, treebind, testAgent)
		mount.Name = sidecarVolumePrefix + mount.Name
		if !slices.ContainsFunc(sidecar.Container.VolumeMounts, isMount) {
			t.Errorf("%s: the sidecar has the mounts %+v, want %+v among them", name, sidecar.Container.VolumeMounts, mount)
		}
		if env := agentEnvironmentOf(sidecar.Container); env[agentconfig.EnvHookService] != testHookService {
			t.Errorf("%s: the sidecar calls the Service %q, want %q", name, env[agentconfig.EnvHookService], testHookService)
		}
	}
}

// What the API server takes and the agent refuses is a sync pod that exits at every start.
var _ = Describe("spec.hooks.postPull", func() {
	// inPlace is the path of a field of the hook in a Treebind.
	inPlace := func(place string) []string { return strings.Split("spec.hooks.postPull."+place, ".") }
	encoded := func() map[string]any {
		GinkgoHelper()
		treebind := treebindWithHook(postPull())
		treebind.Namespace = metav1.NamespaceDefault
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(treebind)
		Expect(err).NotTo(HaveOccurred())
		return object
	}
	// taken says whether the API server takes a Treebind whose hook has the value at the place, and what it makes of it.
	taken := func(value any, place string) (*treebindv1alpha1.Treebind, error) {
		GinkgoHelper()
		object := encoded()
		Expect(unstructured.SetNestedField(object, value, inPlace(place)...)).To(Succeed())
		sent := &unstructured.Unstructured{Object: object}
		sent.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
		if err := k8sClient.Create(context.Background(), sent, client.DryRunAll); err != nil {
			if !apierrors.IsInvalid(err) {
				Fail(fmt.Sprintf("the API server failed to judge %q of %v: %v", value, place, err))
			}
			return nil, err
		}
		got := &treebindv1alpha1.Treebind{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(sent.Object, got)).To(Succeed())
		return got, nil
	}

	It("fills in the defaults of the agent", func() {
		treebind, err := taken("/reload", "path")
		Expect(err).NotTo(HaveOccurred())
		hook := treebind.Spec.Hooks.PostPull
		Expect(string(hook.Method)).To(Equal("POST"))
		Expect(string(hook.Payload)).To(Equal(agentconfig.HookPayloadNone))
		Expect(hook.Timeout.Duration).To(Equal(agentconfig.DefaultHookTimeout))
	})

	It("takes exactly what the agent takes", func() {
		header := func(name, value string) []any { return []any{map[string]any{fieldName: name, "value": value}} }
		key := func(name string) map[string]any { return map[string]any{fieldName: testHookSecretName, fieldKey: name} }
		label := strings.Repeat("a", 63)
		for _, test := range []struct {
			place         string
			good, refused []any
		}{
			{
				place:   "service.name",
				good:    []any{testHookService, "a", "0", "1a", label},
				refused: []any{"", "Node", "a.b", "a-", "-a", label + "a", "a_b", "a/b", "a:80", "a\n", "é", "$(TREEBIND_NAME)", "169.254.169.254"},
			},
			{place: "service.port", good: []any{int64(1), int64(65535)}, refused: []any{int64(0), int64(-1), int64(65536)}},
			{
				place: "path",
				good: []any{
					"/", "//", "//example.com/a", "/a?b=c&d=%20", "/@example.com", "/a/../b", "/$(TREEBIND_NAME)", "/$$", "/%24", `/"a"`, "/[a]", "/a|b^c`d{e}",
					"/a:b@c", `/\`, "/?", "/%C3%A9", "/" + strings.Repeat("a", 2047), "/~", "/!",
				},
				refused: []any{
					"", "a", " /a", "/a ", "/a b", "/a#b", "/é", "/a\n", "/a\tb", "http://example.com/", "/%", "/%2", "/%zz", "/a%2", "/%%20", "/%2x", "/\x7f", "?a",
				},
			},
			{place: "method", good: []any{"POST", "PUT"}, refused: []any{"GET", "post", "DELETE", "CONNECT", "POST "}},
			{
				place: "headers",
				good: []any{
					[]any{}, header("A", ""), header("X-Reload", "a b"), header("!#$%&'*+.^_`|~-", "~ !"), header("Treebin", "a"), header("Hosts", "a"),
					header("Cookie", "$(TREEBIND_NAME) $$"), header("Content-Type", `text/plain; a="b"`), header("Treebind", "a"),
				},
				refused: []any{
					header("", "a"), header("a b", "a"), header("a:", "a"), header("é", "a"), header("A", "a\r\nB: c"), header("A", "é"), header("A", "\t"),
					header("A", "\x7f"), header("Authorization", "a"), header("aUTHORIZATION", "a"), header("host", "a"), header("CONTENT-length", "1"),
					header("Transfer-Encoding", "chunked"), header("Treebind-Commit", "a"), header("treebind-", "a"), header("TREEBIND-name", "a"),
				},
			},
			{
				place: "paths",
				good:  []any{[]any{}, []any{"flows.json"}, []any{"**/*.json", `a\!b`}},
				// The rules are those of spec.paths, whose test holds each of them to the agent.
				refused: []any{[]any{""}, []any{"/a"}, []any{"../a"}, []any{"!a"}, []any{pathsEmptySegment}, []any{"[a"}, []any{"a**"}, []any{"a\x00"}},
			},
			{place: "payload", good: []any{"None", "ChangedPaths"}, refused: []any{"NONE", "changedPaths", "JSON"}},
			{
				place:   "timeout",
				good:    []any{"1s", "50s", "1000ms", "0.5m"},
				refused: []any{"0s", "999ms", "50.001s", "1m", "-1s", "1h"},
			},
			{
				// The key is the name of a file in the pod, so what is no key of a Secret is a path that the agent refuses.
				place: "auth.bearerTokenSecretRef",
				good:  []any{key("token"), key("a.b_c-D9"), key(".token"), key("-"), key(strings.Repeat("a", 253))},
				refused: []any{
					key(""), key(" "), key("\t"), key("\n"), key("\u00a0"), key("token "), key("token\n"), key("a/b"), key("/"), key("."), key(".."), key("..data"),
					key("$(TREEBIND_HOOK_PATH)"), key("$$"), key("é"), key(strings.Repeat("a", 254)),
				},
			},
		} {
			for _, value := range test.good {
				treebind, err := taken(value, test.place)
				Expect(err).NotTo(HaveOccurred(), "%v: %q", test.place, value)
				_, err = hookOfTheAgent(treebind)
				Expect(err).NotTo(HaveOccurred(), "%v: %q is taken by the API server and refused by the agent", test.place, value)
			}
			for _, value := range test.refused {
				_, err := taken(value, test.place)
				Expect(err).To(HaveOccurred(), "%v: %q", test.place, value)
			}
		}
	})

	It("takes a credential of one kind", func() {
		token, user := map[string]any{fieldName: "a", fieldKey: "b"}, map[string]any{fieldName: "a"}
		for _, good := range []map[string]any{{"bearerTokenSecretRef": token}, {"basicSecretRef": user}} {
			_, err := taken(good, "auth")
			Expect(err).NotTo(HaveOccurred(), "%v", good)
		}
		for _, refused := range []map[string]any{{}, {"bearerTokenSecretRef": token, "basicSecretRef": user}} {
			_, err := taken(refused, "auth")
			Expect(err).To(MatchError(ContainSubstring("auth needs bearerTokenSecretRef or basicSecretRef, and not both")), "%v", refused)
		}
	})

	It("needs a Service, its port and a path", func() {
		for _, missing := range []string{"service", "service.name", "service.port", "path"} {
			object := encoded()
			unstructured.RemoveNestedField(object, inPlace(missing)...)
			sent := &unstructured.Unstructured{Object: object}
			sent.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
			Expect(k8sClient.Create(context.Background(), sent, client.DryRunAll)).To(MatchError(ContainSubstring("Required value")), "%v", missing)
		}
	})
})
