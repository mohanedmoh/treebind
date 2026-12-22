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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// testScheme knows the pods and the Treebinds.
var testScheme = func() *runtime.Scheme {
	built := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(built))
	utilruntime.Must(treebindv1alpha1.AddToScheme(built))
	return built
}()

// failingReader answers every read with an error, as an API server that is down does.
type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("the API server is down")
}

// unservedNamespaceReader answers every read the way a multi-namespace cache answers one for a namespace it was not told to
// watch, which names neither a Treebind nor a reason a caller should be told.
type unservedNamespaceReader struct{ client.Reader }

func (unservedNamespaceReader) Get(_ context.Context, key client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	return fmt.Errorf("unable to get: %v because of unknown namespace for the cache", key)
}

func TestANamespaceTheCacheDoesNotServeIsAnsweredLikeNoSuchTreebind(t *testing.T) {
	injector := &SidecarInjector{
		Reader: unservedNamespaceReader{}, Reconciler: testInjector(t).Reconciler, Decoder: admission.NewDecoder(testScheme),
	}
	request := podRequest(t, appPod())

	response := injector.Handle(t.Context(), request)

	if !response.Allowed {
		t.Fatalf("the pod was denied: %+v", response.Result)
	}
	want := fmt.Sprintf("there is no Treebind named %q in the namespace %q", testTreebindName, appNamespace)
	if len(response.Warnings) != 1 || !strings.Contains(response.Warnings[0], want) {
		t.Errorf("warnings = %q, want one that says %q, not the cache's own wording", response.Warnings, want)
	}
}

func testInjector(t *testing.T, objects ...client.Object) *SidecarInjector {
	t.Helper()
	reader := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objects...).Build()
	return &SidecarInjector{
		Reader: reader,
		Reconciler: &TreebindReconciler{
			AgentImage: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject,
		},
		Decoder: admission.NewDecoder(testScheme),
	}
}

func podRequest(t *testing.T, pod *corev1.Pod) admission.Request {
	t.Helper()
	raw, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create,
		Namespace: appNamespace,
		Object:    runtime.RawExtension{Raw: raw},
	}}
}

// patched applies the patch of the response to the pod that the request holds.
func patched(t *testing.T, request admission.Request, response admission.Response) *corev1.Pod {
	t.Helper()
	raw, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	patch, err := jsonpatch.DecodePatch(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := patch.Apply(request.Object.Raw)
	if err != nil {
		t.Fatalf("the patch does not apply: %v", err)
	}
	pod := &corev1.Pod{}
	if err := json.Unmarshal(out, pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

func TestTheWebhookAddsTheSidecarToALabelledPod(t *testing.T) {
	injector := testInjector(t, sidecarTreebind())
	request := podRequest(t, appPod())

	response := injector.Handle(t.Context(), request)

	if !response.Allowed || len(response.Warnings) != 0 {
		t.Fatalf("response = allowed %v, warnings %v, want allowed with none", response.Allowed, response.Warnings)
	}
	want := appPod()
	if declined, err := injectSidecar(want, sidecarTreebind(), testAgent); declined != "" || err != nil {
		t.Fatalf("injectSidecar() = %q, %v", declined, err)
	}
	if got := patched(t, request, response); !equality.Semantic.DeepEqual(got.Spec, want.Spec) ||
		!equality.Semantic.DeepEqual(got.Annotations, want.Annotations) {
		t.Errorf("the patched pod is\n%+v\nwant\n%+v", got, want)
	}
}

func TestTheWebhookLeavesAPodWithoutTheLabelAlone(t *testing.T) {
	pod := appPod()
	delete(pod.Labels, sidecarLabel())

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), podRequest(t, pod))

	if !response.Allowed || len(response.Patches) != 0 || len(response.Warnings) != 0 {
		t.Errorf("response = %+v, want allowed, no patch and no warning", response)
	}
}

func TestTheWebhookLeavesAnythingButACreateAlone(t *testing.T) {
	request := podRequest(t, appPod())
	request.Operation = admissionv1.Update

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	if !response.Allowed || len(response.Patches) != 0 {
		t.Errorf("response = %+v, want allowed and no patch", response)
	}
}

// The webhook never denies a pod, whatever is wrong (R-45). It says why in a warning, and on the pod, where whoever looks at it
// finds the reason, since the warning goes to the person who made the Deployment and not to the controller that made the pod.
func TestTheWebhookNeverDeniesAndSaysWhyThereIsNoSidecar(t *testing.T) {
	standalone := sidecarTreebind()
	standalone.Spec.Placement.Mode = treebindv1alpha1.PlacementModeStandalone
	refused := sidecarTreebind()
	refused.Spec.Agent = newAgentSpec()
	root := int64(0)
	refused.Spec.Agent.RunAsUser = &root

	noClaim := appPod()
	noClaim.Spec.Volumes = nil

	for _, tc := range []struct {
		name     string
		injector *SidecarInjector
		pod      *corev1.Pod
		warns    string
	}{
		{"there is no Treebind of that name", testInjector(t), appPod(), testTreebindName},
		{"the Treebind is not in sidecar mode", testInjector(t, standalone), appPod(), "sidecar"},
		{"the operator refuses the Treebind", testInjector(t, refused), appPod(), "root"},
		{"the pod has no volume of the claim", testInjector(t, sidecarTreebind()), noClaim, testClaimName},
		{"the Treebind cannot be read", &SidecarInjector{
			Reader: failingReader{}, Reconciler: testInjector(t).Reconciler, Decoder: admission.NewDecoder(testScheme),
		}, appPod(), "API server"},
		{"the operator has no issuer to make agents with", &SidecarInjector{
			Reader: testInjector(t, sidecarTreebind()).Reader, Reconciler: &TreebindReconciler{AgentImage: testImage},
			Decoder: admission.NewDecoder(testScheme),
		}, appPod(), "issuer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := podRequest(t, tc.pod)

			response := tc.injector.Handle(t.Context(), request)

			if !response.Allowed {
				t.Fatalf("the pod was denied: %+v", response.Result)
			}
			if len(response.Warnings) != 1 || !strings.Contains(response.Warnings[0], tc.warns) {
				t.Errorf("warnings = %q, want one that says %q", response.Warnings, tc.warns)
			}
			got := patched(t, request, response)
			if reason := got.Annotations[sidecarDeclinedAnnotation]; !strings.Contains(reason, tc.warns) {
				t.Errorf("the pod's annotation is %q, want it to say %q", reason, tc.warns)
			}
			delete(got.Annotations, sidecarDeclinedAnnotation)
			if !equality.Semantic.DeepEqual(got.Annotations, tc.pod.Annotations) {
				t.Errorf("the annotations of the pod are %v, want %v and the reason", got.Annotations, tc.pod.Annotations)
			}
			if !equality.Semantic.DeepEqual(got.Spec, tc.pod.Spec) {
				t.Errorf("the spec of the pod changed although there is no sidecar")
			}
		})
	}
}

func TestTheWebhookAllowsAnObjectThatIsNotAPod(t *testing.T) {
	request := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create, Namespace: appNamespace, Object: runtime.RawExtension{Raw: []byte(`{"spec":`)},
	}}

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	if !response.Allowed || len(response.Patches) != 0 {
		t.Errorf("response = %+v, want allowed and no patch", response)
	}
	if len(response.Warnings) != 1 {
		t.Errorf("warnings = %q, want one", response.Warnings)
	}
}

// rawPod is a pod as the API server hands it to a webhook: with its kind, a null creation time, a quantity in the form it was
// written in, and fields that a newer Kubernetes than this operator was built with has added and this operator does not know.
const rawPod = `{
  "apiVersion": "v1", "kind": "Pod",
  "metadata": {"generateName": "grafana-", "namespace": "default", "creationTimestamp": null,
    "labels": {"treebind.example.org/treebind": "grafana"}, "annotations": {"team": "dashboards"}},
  "spec": {
    "futurePodField": {"kept": true},
    "initContainers": [{"name": "migrate", "image": "grafana:1", "futureContainerField": 7,
      "resources": {"limits": {"cpu": "0.5"}}}],
    "containers": [{"name": "grafana", "image": "grafana:1", "volumeMounts": [{"name": "grafana-storage", "mountPath": "/data"}]}],
    "volumes": [{"name": "grafana-storage", "persistentVolumeClaim": {"claimName": "grafana-data"}}]
  }
}`

func rawRequest(raw string) admission.Request {
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create, Namespace: appNamespace, Object: runtime.RawExtension{Raw: []byte(raw)},
	}}
}

// applied returns the object that the patch of the response makes of the raw object of the request, as plain JSON.
func applied(t *testing.T, request admission.Request, response admission.Response) map[string]any {
	t.Helper()
	raw, err := json.Marshal(response.Patches)
	if err != nil {
		t.Fatal(err)
	}
	patch, err := jsonpatch.DecodePatch(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := patch.Apply(request.Object.Raw)
	if err != nil {
		t.Fatalf("the patch does not apply: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(out, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

// The pod that the operator decodes has only the fields it was built with, so a patch made by comparing it with what the API
// server sent would remove the fields of a newer Kubernetes from every pod that asks for a sidecar. The patch adds and
// removes nothing but what the sidecar is.
func TestThePatchOnlyAddsAndLeavesWhatTheOperatorDoesNotKnow(t *testing.T) {
	request := rawRequest(rawPod)

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	if !response.Allowed || len(response.Patches) == 0 {
		t.Fatalf("response = %+v, want a patch", response)
	}
	for _, operation := range response.Patches {
		if operation.Operation != "add" {
			t.Errorf("the patch has %s %s, want only additions", operation.Operation, operation.Path)
		}
	}
	got := applied(t, request, response)
	spec := got["spec"].(map[string]any)
	if spec["futurePodField"] == nil {
		t.Errorf("the field of a newer Kubernetes was lost from the spec: %v", spec)
	}
	inits := spec["initContainers"].([]any)
	last := inits[len(inits)-1].(map[string]any)
	if last["name"] != appInitContainerName || last["futureContainerField"] == nil {
		t.Errorf("the application's init container is %v, want it last and whole", last)
	}
	if _, found := got["metadata"].(map[string]any)["creationTimestamp"]; !found {
		t.Errorf("the creation time of the pod was dropped from its metadata")
	}
	if names := initNames(inits); len(names) < 3 || names[len(names)-1] != appInitContainerName {
		t.Errorf("the init containers are %v, want the sidecar before migrate", names)
	}
}

func initNames(inits []any) []string {
	names := make([]string, 0, len(inits))
	for _, init := range inits {
		names = append(names, init.(map[string]any)["name"].(string))
	}
	return names
}

// A pod without init containers or annotations has no list or map to add to, so the patch makes them.
func TestThePatchMakesTheListsAndTheMapsThatAPodLacks(t *testing.T) {
	var pod corev1.Pod
	if err := json.Unmarshal([]byte(rawPod), &pod); err != nil {
		t.Fatal(err)
	}
	pod.Spec.InitContainers = nil
	pod.Annotations = nil
	request := podRequest(t, &pod)

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	got := applied(t, request, response)
	inits := got["spec"].(map[string]any)["initContainers"].([]any)
	if names := initNames(inits); len(names) != 2 || names[1] != sidecarContainerName {
		t.Errorf("the init containers are %v, want the passwd container and the sidecar", names)
	}
	annotations, _ := got["metadata"].(map[string]any)["annotations"].(map[string]any)
	if annotations[safeToEvictLocalVolumes] == nil {
		t.Errorf("the annotations are %v, want %s", annotations, safeToEvictLocalVolumes)
	}
}

// Two annotations of the pod are in a patch by their keys, which hold slashes that a JSON pointer escapes.
func TestThePatchAddsAnAnnotationWhoseNameHoldsASlashToAMapThatHasOthers(t *testing.T) {
	var pod corev1.Pod
	if err := json.Unmarshal([]byte(rawPod), &pod); err != nil {
		t.Fatal(err)
	}
	pod.Annotations[safeToEvictLocalVolumes] = appScratchVolume
	request := podRequest(t, &pod)

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	annotations := applied(t, request, response)["metadata"].(map[string]any)["annotations"].(map[string]any)
	if got, _ := annotations[safeToEvictLocalVolumes].(string); !strings.HasPrefix(got, appScratchVolume+",") {
		t.Errorf("%s = %q, want the pod's own volume and the sidecar's", safeToEvictLocalVolumes, got)
	}
	if annotations["team"] != appTeam {
		t.Errorf("the annotations are %v, want the pod's own kept", annotations)
	}
}

// A pod that comes back with its sidecar, through reinvocation, kubectl debug or a manifest that is applied again, gets no
// patch and no warning.
func TestAPodThatHasTheSidecarComesBackUntouched(t *testing.T) {
	injector := testInjector(t, sidecarTreebind())
	first := rawRequest(rawPod)
	again := rawRequest(string(mustJSON(t, applied(t, first, injector.Handle(t.Context(), first)))))

	response := injector.Handle(t.Context(), again)

	if !response.Allowed || len(response.Patches) != 0 || len(response.Warnings) != 0 {
		t.Errorf("response = %+v, want allowed, no patch and no warning", response)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A reason that a pod carries from a time it was declined, or one that its author wrote, does not stay on a pod that now has
// a sidecar.
func TestTheReasonOfAnEarlierDeclineIsRemovedFromAPodThatGetsTheSidecar(t *testing.T) {
	var pod corev1.Pod
	if err := json.Unmarshal([]byte(rawPod), &pod); err != nil {
		t.Fatal(err)
	}
	pod.Annotations[sidecarDeclinedAnnotation] = "copied from another pod"
	request := podRequest(t, &pod)

	response := testInjector(t, sidecarTreebind()).Handle(t.Context(), request)

	annotations := applied(t, request, response)["metadata"].(map[string]any)["annotations"].(map[string]any)
	if _, found := annotations[sidecarDeclinedAnnotation]; found {
		t.Errorf("the pod keeps the reason %q although it has the sidecar", annotations[sidecarDeclinedAnnotation])
	}
}

// panicReader fails as a bug of the operator would.
type panicReader struct{ client.Reader }

func (panicReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	panic("a bug")
}

// controller-runtime answers a panic of a handler with a refusal, and the API server rejects the pod on a refusal whatever the
// failure policy says. The webhook answers it with an allowance and a warning.
func TestTheWebhookAllowsThePodWhenItPanics(t *testing.T) {
	injector := &SidecarInjector{
		Reader: panicReader{}, Reconciler: testInjector(t).Reconciler, Decoder: admission.NewDecoder(testScheme),
	}

	response := injector.Handle(t.Context(), rawRequest(rawPod))

	if !response.Allowed || len(response.Patches) != 0 || len(response.Warnings) != 1 {
		t.Errorf("response = %+v, want allowed with a warning and no patch", response)
	}
}

// The Treebind is the one of the namespace that the request names, which the API server sets, and not the one that the pod's
// own metadata says: a pod can claim any namespace in its object.
func TestTheTreebindIsTheOneOfTheNamespaceOfTheRequest(t *testing.T) {
	other := sidecarTreebind()
	other.Namespace = otherNamespace
	pod := appPod()
	pod.Namespace = otherNamespace

	response := testInjector(t, other).Handle(t.Context(), podRequest(t, pod))

	if len(response.Warnings) != 1 || !strings.Contains(response.Warnings[0], "no Treebind") {
		t.Errorf("warnings = %q, want that there is no Treebind in the namespace of the request", response.Warnings)
	}
}

// A warning that is longer than the API server shows is cut, so the reason is short in it and whole in the annotation.
func TestAWarningIsShortAndTheAnnotationIsWhole(t *testing.T) {
	pod := appPod()
	pod.Spec.Volumes = nil
	treebind := sidecarTreebind()
	treebind.Spec.Target.ClaimName = strings.Repeat("c", 200)

	request := podRequest(t, pod)

	response := testInjector(t, treebind).Handle(t.Context(), request)

	if len(response.Warnings) != 1 || len(response.Warnings[0]) > 250 {
		t.Errorf("warnings = %q, want one of at most 250 characters", response.Warnings)
	}
	annotations := applied(t, request, response)["metadata"].(map[string]any)["annotations"].(map[string]any)
	if reason, _ := annotations[sidecarDeclinedAnnotation].(string); !strings.Contains(reason, treebind.Spec.Target.ClaimName) {
		t.Errorf("the annotation is %q, want the whole reason with the claim name", reason)
	}
}
