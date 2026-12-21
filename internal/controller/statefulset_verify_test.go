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
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

const (
	// testSignersConfigMap and testSignersKey are the ConfigMap of the allowed signers that the tests name.
	testSignersConfigMap = "allowed-signers"
	testSignersKey       = "allowed_signers"
	fieldName            = "name"
	fieldKey             = "key"
	fieldSigners         = "allowedSignersConfigMapRef"
	fieldPGPKeys         = "openPGPKeysConfigMapRef"
)

func verifyingTreebind(direction treebindv1alpha1.SyncDirection) *treebindv1alpha1.Treebind {
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Sync.Direction = direction
	treebind.Spec.Repository.Verification = &treebindv1alpha1.VerificationSpec{
		AllowedSignersConfigMapRef: &treebindv1alpha1.KeySelector{Name: testSignersConfigMap, Key: testSignersKey},
	}
	return treebind
}

// podOf returns the volumes, by name, and the mounts of the agent container, by path, and fails when a name or a path comes twice:
// the API server refuses a pod that has one.
func podOf(t *testing.T, treebind *treebindv1alpha1.Treebind) (container corev1.Container, volumes map[string]corev1.Volume, mounts map[string]corev1.VolumeMount) {
	t.Helper()
	container, pod := agentContainer(t, treebind)
	volumes, mounts = map[string]corev1.Volume{}, map[string]corev1.VolumeMount{}
	for _, volume := range pod.Volumes {
		if _, twice := volumes[volume.Name]; twice {
			t.Errorf("the pod has the volume %q twice", volume.Name)
		}
		volumes[volume.Name] = volume
	}
	for _, mount := range container.VolumeMounts {
		if _, twice := mounts[mount.MountPath]; twice {
			t.Errorf("the agent has two mounts at %s", mount.MountPath)
		}
		mounts[mount.MountPath] = mount
	}
	return container, volumes, mounts
}

func TestThePodOfATreebindThatVerifiesHasTheFileOfTheSignersAndRoomForTheCheck(t *testing.T) {
	for name, direction := range map[string]treebindv1alpha1.SyncDirection{"pull only": pullOnly, "both directions": bidirectional} {
		t.Run(name, func(t *testing.T) {
			treebind := verifyingTreebind(direction)
			config, _, err := agentConfigOf(t, treebind)
			if err != nil {
				t.Fatalf("the agent refuses the environment of its own pod: %v", err)
			}
			if config.VerifyAllowedSignersFile != "/etc/treebind/verify/"+testSignersKey {
				t.Errorf("the agent reads the signers from %q", config.VerifyAllowedSignersFile)
			}

			_, volumes, mounts := podOf(t, treebind)

			file := volumes["verify-signers"].ConfigMap
			if file == nil || file.Name != testSignersConfigMap || len(file.Items) != 1 || file.Items[0].Key != testSignersKey ||
				file.Items[0].Path != testSignersKey {
				t.Errorf("the volume of the signers is %+v", volumes["verify-signers"])
			}
			if mount := mounts["/etc/treebind/verify"]; mount.Name != "verify-signers" || !mount.ReadOnly || mount.SubPath != "" {
				t.Errorf("the signers are mounted as %+v", mount)
			}
			// Git writes the file of the signature that it checks here: a volume of the pod alone, which the application cannot reach.
			room := volumes[tmpVolumeName].EmptyDir
			if room == nil || room.SizeLimit == nil || room.SizeLimit.String() != "16Mi" {
				t.Errorf("the volume for the temporary files is %+v", volumes[tmpVolumeName])
			}
			if mount := mounts[agentconfig.SigningTempDir]; mount.Name != tmpVolumeName || mount.ReadOnly {
				t.Errorf("the temporary files are mounted as %+v", mount)
			}
		})
	}
}

func TestThePodOfATreebindThatVerifiesWithOpenPGPKeysHasTheirFile(t *testing.T) {
	keys := &treebindv1alpha1.KeySelector{Name: "openpgp-keys", Key: "keys.asc"}
	for name, both := range map[string]bool{"keys alone": false, "keys and signers": true} {
		t.Run(name, func(t *testing.T) {
			treebind := verifyingTreebind(pullOnly)
			if !both {
				treebind.Spec.Repository.Verification.AllowedSignersConfigMapRef = nil
			}
			treebind.Spec.Repository.Verification.OpenPGPKeysConfigMapRef = keys
			config, _, err := agentConfigOf(t, treebind)
			if err != nil {
				t.Fatalf("the agent refuses the environment of its own pod: %v", err)
			}
			wantSigners := ""
			if both {
				wantSigners = "/etc/treebind/verify/" + testSignersKey
			}
			if config.VerifyOpenPGPKeysFile != "/etc/treebind/verify-keys/keys.asc" || config.VerifyAllowedSignersFile != wantSigners {
				t.Errorf("the agent reads %q and %q", config.VerifyOpenPGPKeysFile, config.VerifyAllowedSignersFile)
			}

			_, volumes, mounts := podOf(t, treebind)

			file := volumes["verify-keys"].ConfigMap
			if file == nil || file.Name != keys.Name || len(file.Items) != 1 || file.Items[0].Key != keys.Key || file.Items[0].Path != keys.Key {
				t.Errorf("the volume of the keys is %+v", volumes["verify-keys"])
			}
			if mount := mounts["/etc/treebind/verify-keys"]; mount.Name != "verify-keys" || !mount.ReadOnly || mount.SubPath != "" {
				t.Errorf("the keys are mounted as %+v", mount)
			}
			if _, signers := volumes["verify-signers"]; signers != both {
				t.Errorf("the volume of the signers is there: %v, want %v", signers, both)
			}
			if volumes[tmpVolumeName].EmptyDir == nil || mounts[agentconfig.SigningTempDir].Name != tmpVolumeName {
				t.Error("there is no room for the home of gpg")
			}
		})
	}
}

func TestTheTemporaryDirectoryIsMadeOnceWhetherTheTreebindSignsOrVerifiesOrBoth(t *testing.T) {
	signing := &treebindv1alpha1.CommitSpec{Signing: &treebindv1alpha1.SigningSpec{
		SSHKeySecretRef: treebindv1alpha1.KeySelector{Name: testSigningSecret, Key: testSSHKeyKey},
	}}
	signs := verifyingTreebind(bidirectional)
	signs.Spec.Repository.Verification, signs.Spec.Commit = nil, signing
	both := verifyingTreebind(bidirectional)
	both.Spec.Commit = signing

	for name, c := range map[string]struct {
		treebind      *treebindv1alpha1.Treebind
		signs, checks bool
	}{
		"verification alone": {verifyingTreebind(pullOnly), false, true},
		"signing alone":      {signs, true, false},
		"both":               {both, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, volumes, mounts := podOf(t, c.treebind)

			if volumes[tmpVolumeName].EmptyDir == nil || mounts[agentconfig.SigningTempDir].Name != tmpVolumeName {
				t.Errorf("the pod has no temporary directory: %+v, %+v", volumes[tmpVolumeName], mounts[agentconfig.SigningTempDir])
			}
			if _, has := volumes["signing-key"]; has != c.signs {
				t.Errorf("signing-key is there = %v, want %v", has, c.signs)
			}
			if _, has := volumes["verify-signers"]; has != c.checks {
				t.Errorf("verify-signers is there = %v, want %v", has, c.checks)
			}
		})
	}
}

// The cluster autoscaler does not take down a node that has a pod with an emptyDir, unless the pod lists every one of them as one
// that it may lose. What Git writes for a check is made again at every pull, so the pod says so.
func TestThePodThatVerifiesMayLoseItsTemporaryDirectoryWhenANodeIsTakenDown(t *testing.T) {
	const annotation = "cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes"
	for name, c := range map[string]struct {
		anyUserID bool
		want      string
	}{
		"the user of the image": {false, tmpVolumeName},
		"any user ID":           {true, "passwd,tmp"},
	} {
		t.Run(name, func(t *testing.T) {
			settings := agentSettings{Image: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject, ArbitraryUserID: c.anyUserID}

			set, err := desiredStatefulSet(verifyingTreebind(pullOnly), settings)

			if err != nil {
				t.Fatal(err)
			}
			if got := set.Spec.Template.Annotations[annotation]; got != c.want {
				t.Errorf("the annotation is %q, want %q: a node with this pod could not be taken down", got, c.want)
			}
		})
	}
}

func TestThePodOfATreebindThatDoesNotVerifyIsAsItWas(t *testing.T) {
	container, volumes, mounts := podOf(t, newTreebind(testTreebindName))

	if value, set := agentEnvironmentOf(container)["TREEBIND_VERIFY_ALLOWED_SIGNERS_FILE"]; set {
		t.Errorf("TREEBIND_VERIFY_ALLOWED_SIGNERS_FILE = %q", value)
	}
	for _, name := range []string{"verify-signers", tmpVolumeName} {
		if _, has := volumes[name]; has {
			t.Errorf("the pod has the volume %q", name)
		}
	}
	for _, path := range []string{agentconfig.SigningTempDir, "/etc/treebind/verify"} {
		if _, has := mounts[path]; has {
			t.Errorf("the agent has a mount at %s", path)
		}
	}
}

func TestAnUpdateThatIsNotSignedIsAReasonThatWaitsForAPersonAndSaysWhereToLook(t *testing.T) {
	const reason = treebindv1alpha1.ReasonVerificationFailed
	if reason != "VerificationFailed" {
		t.Errorf("the reason is %q", reason)
	}
	for _, direction := range []treebindv1alpha1.SyncDirection{pullOnly, bidirectional} {
		if WaitsForRepository(reason, direction) {
			t.Errorf("%s: Ready would stay True while a person has to sign the commit or list the key", direction)
		}
		for _, name := range []string{app.CheckCheckout, app.CheckPull, app.CheckPush} {
			failed := failedCheck(name, reason)
			failed.Message = "the words of the agent"

			got := syncedConditionOf(syncReport(direction, commitOne, failed), direction, testSyncInterval, commitOne, syncGeneration)

			if got.Status != metav1.ConditionFalse || got.Reason != reason {
				t.Errorf("%s, %s: Synced = %s %s", direction, name, got.Status, got.Reason)
			}
			want := "an update was not applied, or a push was not made, because the commit that it is about is not signed by a key " +
				"that the Treebind lists: see spec.repository.verification, and the log of the sync pod"
			if !strings.Contains(got.Message, want) {
				t.Errorf("the message %q does not say %q", got.Message, want)
			}
		}
	}
}

var _ = Describe("repository.verification", func() {
	ctx := context.Background()

	// create gives the API server a Treebind whose spec.repository.verification is what the object says, which the typed
	// client cannot: it always writes allowedSignersConfigMapRef.
	create := func(verification map[string]any) error {
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newTreebind("verification-schema"))
		Expect(err).NotTo(HaveOccurred())
		Expect(unstructured.SetNestedMap(object, verification, "spec", "repository", "verification")).To(Succeed())
		treebind := &unstructured.Unstructured{Object: object}
		treebind.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
		return k8sClient.Create(ctx, treebind, client.DryRunAll)
	}

	It("takes a key of a ConfigMap", func() {
		Expect(create(map[string]any{fieldSigners: map[string]any{fieldName: testSignersConfigMap, fieldKey: "signers"}})).To(Succeed())
	})

	It("takes the OpenPGP keys of a ConfigMap, alone and beside the allowed signers", func() {
		keys := map[string]any{fieldName: testSignersConfigMap, fieldKey: "keys.asc"}
		Expect(create(map[string]any{fieldPGPKeys: keys})).To(Succeed())
		Expect(create(map[string]any{
			fieldPGPKeys: keys,
			fieldSigners: map[string]any{fieldName: testSignersConfigMap, fieldKey: "signers"},
		})).To(Succeed())
	})

	It("refuses a section that names no ConfigMap, or one without its key", func() {
		err := create(map[string]any{})
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring(
			"verification needs allowedSignersConfigMapRef, openPGPKeysConfigMapRef or both")))

		for _, field := range []string{fieldSigners, fieldPGPKeys} {
			err = create(map[string]any{field: map[string]any{fieldName: testSignersConfigMap}})
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring("spec.repository.verification." + field + ".key")))
		}
	})
})
