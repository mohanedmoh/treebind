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
	"fmt"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	jsonpatch "gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// SidecarInjector is the mutating webhook that adds the agent to the pods of an application.
type SidecarInjector struct {
	// Reader reads the Treebind that a pod names.
	Reader client.Reader
	// Reconciler gives the settings that the agents are made with, and the check of what the operator refuses.
	Reconciler *TreebindReconciler
	// Decoder reads the pod from the request.
	Decoder admission.Decoder
	// PathKey, when set, is the key that the webhook's path has to hold: the webhook is then registered at
	// SidecarWebhookPath+"/{key}" and answers only the request whose key segment matches it. Nil keeps the earlier behaviour
	// (registered at SidecarWebhookPath, answering every caller), which the tests that do not set it still exercise.
	PathKey func() string
}

// sidecarDeclinedAnnotation is the annotation that says on a pod why it has no sidecar.
var sidecarDeclinedAnnotation = treebindv1alpha1.GroupVersion.Group + "/sidecar-declined"

// SidecarWebhookPath is where the webhook server serves the webhook, which the configuration of the webhook names.
const SidecarWebhookPath = "/mutate-pods"

// SetupWithManager registers the webhook with the webhook server of the manager. Every replica of the operator serves it, and
// not only the leader: a pod is made whichever replica holds the lease. With PathKey set, it is registered at a path that holds
// a key instead of the bare SidecarWebhookPath, so that a caller has to know the key to reach it.
func (i *SidecarInjector) SetupWithManager(mgr ctrl.Manager) {
	i.Decoder = admission.NewDecoder(mgr.GetScheme())
	var handler http.Handler = &admission.Webhook{Handler: i}
	pattern := SidecarWebhookPath
	if i.PathKey != nil {
		handler = &keyedHandler{key: i.PathKey, inner: handler}
		pattern = SidecarWebhookPath + "/{key}"
	}
	mgr.GetWebhookServer().Register(pattern, handler)
}

// Handle answers an admission request for a pod. It never denies one: the application must start whatever is wrong with its
// sidecar (R-45). A pod that carries the label and gets none is allowed with a warning, which whoever made it sees, and with the
// reason in an annotation of the pod, which whoever looks at it later sees. Not even a bug of the operator denies a pod, which
// controller-runtime would do with a panic, and which the API server would not forgive with a failure policy that ignores.
func (i *SidecarInjector) Handle(ctx context.Context, request admission.Request) (response admission.Response) {
	defer func() {
		if recovered := recover(); recovered != nil {
			ctrl.LoggerFrom(ctx).Error(fmt.Errorf("%v", recovered), "The webhook of the sidecar panicked", "stack", string(debug.Stack()))
			response = admission.Allowed("the webhook failed").WithWarnings(warning("the sidecar could not be added: the operator failed"))
		}
	}()
	if request.Operation != admissionv1.Create {
		return admission.Allowed("only the creation of a pod gets a sidecar")
	}
	pod := &corev1.Pod{}
	if err := i.Decoder.Decode(request, pod); err != nil {
		return admission.Allowed("not a pod").WithWarnings(warning("the object could not be read as a pod: " + err.Error()))
	}
	name := pod.Labels[sidecarLabel()]
	if name == "" {
		return admission.Allowed("the pod does not ask for a sidecar")
	}

	change, declined, err := i.plan(ctx, pod, request.Namespace, name)
	if err != nil {
		declined = "the sidecar could not be made: " + err.Error()
	}
	if declined != "" {
		change = podChange{Annotations: map[string]string{sidecarDeclinedAnnotation: declined}}
	}
	if change.isEmpty() {
		return admission.Allowed("the pod has its sidecar")
	}
	patches, err := change.patches(request.Object.Raw)
	if err != nil {
		return admission.Allowed("the pod could not be patched").WithWarnings(warning("the sidecar could not be added: " + err.Error()))
	}
	response = admission.Patched("", patches...)
	if declined != "" {
		response = response.WithWarnings(warning(declined))
	}
	return response
}

// plan decides what the sidecar of the Treebind that the pod names adds to it, and says in words why it adds nothing when it
// does not. The Treebind is the one of the namespace that the request names, which the API server sets, and not the one that
// the metadata of the pod says.
func (i *SidecarInjector) plan(ctx context.Context, pod *corev1.Pod, namespace, name string) (podChange, string, error) {
	treebind := &treebindv1alpha1.Treebind{}
	switch err := i.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, treebind); {
	// A namespace the operator was not told to watch reads the same as a Treebind that is not there: a caller is told neither
	// which namespaces the operator watches nor the cache's own wording for the difference.
	case apierrors.IsNotFound(err), err != nil && strings.Contains(err.Error(), "unknown namespace for the cache"):
		return podChange{}, fmt.Sprintf("there is no Treebind named %q in the namespace %q", name, namespace), nil
	case err != nil:
		return podChange{}, "", fmt.Errorf("the Treebind %q could not be read: %w", name, err)
	}
	if !sidecarMode(treebind) {
		return podChange{}, fmt.Sprintf("the Treebind %q is not in the mode sidecar (spec.placement.mode)", name), nil
	}
	if refused := i.Reconciler.refusal(treebind); refused != nil {
		return podChange{}, fmt.Sprintf("the operator refuses the Treebind %q: %s", name, refused.Message), nil
	}
	return planSidecar(pod, treebind, i.Reconciler.agentSettings())
}

// maxWarning is the longest warning that the webhook gives. The API server cuts a longer one, and the reason is whole in the
// annotation of the pod.
const maxWarning = 250

// warning is a warning of the webhook, as kubectl shows it.
func warning(text string) string {
	text = "treebind: " + text
	if len(text) <= maxWarning {
		return text
	}
	cut := maxWarning - len("...")
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

// patches says the change as a JSON patch for the object as the API server sent it. It only adds, and removes the annotations
// that the change takes off, so everything else in the pod stays as it was, including what this operator has no field for.
func (c podChange) patches(raw []byte) ([]jsonpatch.JsonPatchOperation, error) {
	var shape struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			InitContainers []json.RawMessage `json:"initContainers"`
			Volumes        []json.RawMessage `json:"volumes"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return nil, fmt.Errorf("the pod could not be read: %w", err)
	}

	var patches []jsonpatch.JsonPatchOperation
	if len(c.InitContainers) > 0 {
		if shape.Spec.InitContainers == nil {
			patches = append(patches, jsonpatch.NewOperation("add", "/spec/initContainers", c.InitContainers))
		} else {
			for index, container := range c.InitContainers {
				patches = append(patches, jsonpatch.NewOperation("add", "/spec/initContainers/"+strconv.Itoa(index), container))
			}
		}
	}
	if len(c.Volumes) > 0 {
		if shape.Spec.Volumes == nil {
			patches = append(patches, jsonpatch.NewOperation("add", "/spec/volumes", c.Volumes))
		} else {
			for _, volume := range c.Volumes {
				patches = append(patches, jsonpatch.NewOperation("add", "/spec/volumes/-", volume))
			}
		}
	}
	for _, key := range c.RemovedAnnotations {
		if _, found := shape.Metadata.Annotations[key]; found {
			patches = append(patches, jsonpatch.NewOperation("remove", "/metadata/annotations/"+pointerEscaper.Replace(key), nil))
		}
	}
	switch {
	case len(c.Annotations) == 0:
	case shape.Metadata.Annotations == nil:
		patches = append(patches, jsonpatch.NewOperation("add", "/metadata/annotations", c.Annotations))
	default:
		for _, key := range slices.Sorted(maps.Keys(c.Annotations)) {
			patches = append(patches, jsonpatch.NewOperation("add", "/metadata/annotations/"+pointerEscaper.Replace(key), c.Annotations[key]))
		}
	}
	return patches, nil
}

// pointerEscaper escapes a key for a JSON pointer, in which a slash and a tilde have a meaning (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")
