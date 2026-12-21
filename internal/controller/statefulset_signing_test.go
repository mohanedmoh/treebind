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
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/app"
)

// testSigningSecret is the Secret of the signing key that the tests name.
const testSigningSecret = "commit-key"

func signedTreebind(direction treebindv1alpha1.SyncDirection) *treebindv1alpha1.Treebind {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Sync.Direction = direction
	treebind.Spec.Commit = &treebindv1alpha1.CommitSpec{Signing: &treebindv1alpha1.SigningSpec{
		SSHKeySecretRef: treebindv1alpha1.KeySelector{Name: testSigningSecret, Key: testSSHKeyKey},
	}}
	return treebind
}

func TestThePodOfATreebindThatSignsHasTheKeyAndRoomForTheSignature(t *testing.T) {
	config, _, err := agentConfigOf(t, signedTreebind(bidirectional))
	if err != nil {
		t.Fatalf("the agent refuses the environment of its own pod: %v", err)
	}
	if config.CommitSigningKeyFile != "/etc/treebind/signing/"+testSSHKeyKey {
		t.Errorf("the agent reads the key %q", config.CommitSigningKeyFile)
	}

	container, pod := agentContainer(t, signedTreebind(bidirectional))
	volumes := map[string]corev1.Volume{}
	for _, volume := range pod.Volumes {
		volumes[volume.Name] = volume
	}
	mounts := map[string]corev1.VolumeMount{}
	for _, mount := range container.VolumeMounts {
		mounts[mount.Name] = mount
	}

	key := volumes["signing-key"].Secret
	if key == nil || key.SecretName != testSigningSecret || len(key.Items) != 1 || key.Items[0].Key != testSSHKeyKey ||
		key.Items[0].Path != testSSHKeyKey || key.DefaultMode == nil || *key.DefaultMode != 0o444 {
		t.Errorf("the volume of the key is %+v", volumes["signing-key"])
	}
	if mount := mounts["signing-key"]; mount.MountPath != "/etc/treebind/signing" || !mount.ReadOnly || mount.SubPath != "" {
		t.Errorf("the key is mounted as %+v", mount)
	}
	// The file that is signed is written here: a volume of the pod alone, which the application cannot reach.
	room := volumes["tmp"].EmptyDir
	if room == nil || room.SizeLimit == nil || room.SizeLimit.String() != "16Mi" {
		t.Errorf("the volume for the temporary files is %+v", volumes["tmp"])
	}
	if mount := mounts["tmp"]; mount.MountPath != "/tmp" || mount.ReadOnly {
		t.Errorf("the temporary files are mounted as %+v", mount)
	}
}

// The cluster autoscaler does not take down a node that has a pod with an emptyDir, unless the pod lists every one of them as
// one that it may lose. The temporary files are made again at every signature, so the pod says so, with the passwd volume
// of a platform that gives it a user ID, which the operator lists the same way.
func TestThePodThatSignsMayLoseItsTemporaryDirectoryWhenANodeIsTakenDown(t *testing.T) {
	const annotation = "cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes"
	for name, c := range map[string]struct {
		anyUserID bool
		want      string
	}{
		"the user of the image": {false, "tmp"},
		"any user ID":           {true, "passwd,tmp"},
	} {
		t.Run(name, func(t *testing.T) {
			treebind := signedTreebind(bidirectional)
			settings := agentSettings{Image: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject, ArbitraryUserID: c.anyUserID}

			set, err := desiredStatefulSet(treebind, settings)

			if err != nil {
				t.Fatal(err)
			}
			if got := set.Spec.Template.Annotations[annotation]; got != c.want {
				t.Errorf("the annotation is %q, want %q: a node with this pod could not be taken down", got, c.want)
			}
		})
	}
}

func TestThePodOfATreebindThatDoesNotSignIsAsItWas(t *testing.T) {
	without := signedTreebind(bidirectional)
	without.Spec.Commit.Signing = nil
	for name, treebind := range map[string]*treebindv1alpha1.Treebind{
		"without commit settings": newTreebind(testTreebindName),
		"no signing":              without,
		// Only a Treebind that commits has anything to sign (#299).
		"pull only": signedTreebind(pullOnly),
	} {
		t.Run(name, func(t *testing.T) {
			container, pod := agentContainer(t, treebind)

			if value, set := agentEnvironmentOf(container)["TREEBIND_COMMIT_SIGNING_KEY_FILE"]; set {
				t.Errorf("TREEBIND_COMMIT_SIGNING_KEY_FILE = %q", value)
			}
			for _, volume := range pod.Volumes {
				if volume.Name == "signing-key" || volume.Name == "tmp" {
					t.Errorf("the pod has the volume %q", volume.Name)
				}
			}
			for _, mount := range container.VolumeMounts {
				if mount.MountPath == "/tmp" || mount.MountPath == "/etc/treebind/signing" {
					t.Errorf("the agent has a mount at %s", mount.MountPath)
				}
			}
		})
	}
}

func TestAKeyThatCannotBeUsedIsAReasonThatWaitsForAPersonAndSaysWhereToLook(t *testing.T) {
	const reason = treebindv1alpha1.ReasonSigningFailed
	if reason != "SigningFailed" {
		t.Errorf("the reason is %q", reason)
	}
	if WaitsForRepository(reason, bidirectional) {
		t.Error("Ready would stay True while a person has to put the key right")
	}
	for _, name := range []string{app.CheckCommit, app.CheckPull, app.CheckPush} {
		failed := failedCheck(name, reason)
		failed.Message = "the words of the agent"

		got := syncedConditionOf(syncReport(bidirectional, commitOne, failed), bidirectional, testSyncInterval, commitOne, syncGeneration)

		if got.Status != metav1.ConditionFalse || got.Reason != reason {
			t.Errorf("%s: Synced = %s %s", name, got.Status, got.Reason)
		}
		if want := "the commit cannot be signed: see spec.commit.signing, and the log of the sync pod"; !strings.Contains(got.Message, want) {
			t.Errorf("the message %q does not say %q", got.Message, want)
		}
	}
}

var _ = Describe("commit.signing", func() {
	ctx := context.Background()

	// create gives the API server a Treebind whose spec.commit.signing is what the object says, which the typed client
	// cannot: it always writes sshKeySecretRef.
	create := func(signing map[string]any) error {
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newTreebind("signing-schema"))
		Expect(err).NotTo(HaveOccurred())
		Expect(unstructured.SetNestedMap(object, signing, "spec", "commit", "signing")).To(Succeed())
		treebind := &unstructured.Unstructured{Object: object}
		treebind.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
		return k8sClient.Create(ctx, treebind, client.DryRunAll)
	}

	It("takes a key of a Secret", func() {
		Expect(create(map[string]any{"sshKeySecretRef": map[string]any{"name": testSigningSecret, "key": "id"}})).To(Succeed())
	})

	It("refuses a section that does not name the key", func() {
		err := create(map[string]any{})
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("spec.commit.signing.sshKeySecretRef")))

		err = create(map[string]any{"sshKeySecretRef": map[string]any{"name": testSigningSecret}})
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("spec.commit.signing.sshKeySecretRef.key")))
	})
})
