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
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
)

// existingSubPath is the target.subPath the immutability tests create with and
// then try to change.
const existingSubPath = "grafana"

// sshRepositoryURL is a repository URL that needs auth: the schema requires a
// key and known hosts for every ssh:// repository.
const sshRepositoryURL = "ssh://git@github.com/example/dashboards.git"

// Addresses and branches that more than one test uses.
const (
	httpsRepositoryURL    = "https://github.com/example/dashboards.git"
	testCAName            = "git-ca"
	httpRepositoryURL     = "http://git.internal/example/dashboards.git"
	upperSSHRepositoryURL = "SSH://git@github.com/example/dashboards.git"
	upperHTTPSAddress     = "HTTPS://github.com/example/dashboards.git"
	branchMain            = "main"
	branchRelease         = "release-1.2"
	branchReleaseSlash    = "release/1.2"
)

// repositoryURLForm is what the API server says of an address that is not ssh:// or https:// in lower case with a host
// (docs/adr/0067), and plainHTTPRefused what it says of an http:// address (docs/adr/0069).
const (
	repositoryURLForm = "url must start with ssh:// or https:// in lower case and name a host"
	plainHTTPRefused  = "url must not use http://"
)

// newSSHAuth returns the auth block an ssh:// repository needs.
func newSSHAuth() *treebindv1alpha1.AuthSpec {
	return &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef()}
}

// newTreebind returns the smallest Treebind the CRD schema accepts, so that a
// test which cares about one field starts from a valid object. It uses an
// https URL, which needs no auth.
func newTreebind(name string) *treebindv1alpha1.Treebind {
	return &treebindv1alpha1.Treebind{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: treebindv1alpha1.TreebindSpec{
			Repository: treebindv1alpha1.RepositorySpec{
				URL:    httpsRepositoryURL,
				Branch: branchMain,
			},
			Target: treebindv1alpha1.TargetSpec{ClaimName: "grafana-data"},
			Sync:   treebindv1alpha1.SyncSpec{Direction: treebindv1alpha1.SyncDirectionBidirectional},
		},
	}
}

// newAgentSpec returns an agent block with every field set. Tests that need one
// field take it from here, so each value is spelled once and a shared slice or
// map is never mutated by two tests.
func newAgentSpec() *treebindv1alpha1.AgentSpec {
	runAsUser, runAsGroup, fsGroup := int64(1000), int64(1000), int64(2000)
	return &treebindv1alpha1.AgentSpec{
		Resources: &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
		},
		NodeSelector: map[string]string{"disktype": "ssd"},
		Tolerations: []corev1.Toleration{{
			Key:      "dedicated",
			Operator: corev1.TolerationOpEqual,
			Value:    testLabelValue,
			Effect:   corev1.TaintEffectNoSchedule,
		}},
		PriorityClassName: "background",
		ImagePullSecrets:  []corev1.LocalObjectReference{{Name: "registry-credentials"}},
		Labels:            map[string]string{testLabelKey: testLabelValue},
		Annotations:       map[string]string{testAnnotationKey: testAnnotationValue},
		RunAsUser:         &runAsUser,
		RunAsGroup:        &runAsGroup,
		FSGroup:           &fsGroup,
		SELinuxOptions:    &corev1.SELinuxOptions{Level: testSELinuxLevel},
		// Not the default of Kubernetes, so that the template changes with it.
		SELinuxChangePolicy: new(corev1.SELinuxChangePolicyRecursive),
		Network:             networkOfTheTests(),
	}
}

// These tests run against the CRD in config/crd/bases, which envtest installs,
// so they check the generated schema and not only the Go types.
var _ = Describe("Treebind schema", func() {
	ctx := context.Background()

	It("accepts every field of the sample manifest and returns it unchanged", func() {
		tb := newTreebind("schema-valid")
		tb.Spec.Repository.Path = "dashboards"
		tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
			SSHKeySecretRef:        &treebindv1alpha1.KeySelector{Name: "dashboards-deploy-key", Key: "id_ed25519"},
			KnownHostsConfigMapRef: &treebindv1alpha1.KeySelector{Name: "git-known-hosts", Key: "known_hosts"},
		}
		tb.Spec.Target.SubPath = "dashboards"
		tb.Spec.Target.MountPath = "/work"
		tb.Spec.Sync.Interval = &metav1.Duration{Duration: 30 * time.Second}
		tb.Spec.Sync.SettleTime = &metav1.Duration{Duration: 5 * time.Second}
		tb.Spec.Sync.ConflictPolicy = treebindv1alpha1.ConflictPolicyFollowRemote
		tb.Spec.Commit = &treebindv1alpha1.CommitSpec{
			AuthorName:      "treebind",
			AuthorEmail:     "treebind@example.org",
			MessageTemplate: "treebind: sync {{ .Count }} file(s)",
			// The API server fills in the default when it is left out, so the object comes back as it was written only with it.
			MaxPerHour: new(int32(agentconfig.DefaultCommitMaxPerHour)),
		}
		tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Exclude: []string{"*.tmp", "*.swp"}}
		tb.Spec.Placement.Mode = treebindv1alpha1.PlacementModeStandalone

		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Spec).To(Equal(tb.Spec))
	})

	It("accepts the reserved placement and agent fields and returns them unchanged", func() {
		tb := newTreebind("schema-reserved")
		tb.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		tb.Spec.Agent = newAgentSpec()

		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Spec).To(Equal(tb.Spec))
	})

	It("accepts the sample manifest", func() {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "samples", "treebind_v1alpha1_treebind.yaml"))
		Expect(err).NotTo(HaveOccurred())

		tb := &treebindv1alpha1.Treebind{}
		Expect(yaml.UnmarshalStrict(data, tb)).To(Succeed())
		tb.Namespace = "default"

		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })
	})

	It("defaults the sync interval, settle time and conflict policy", func() {
		tb := newTreebind("schema-defaults")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Spec.Sync.Interval).To(HaveValue(Equal(metav1.Duration{Duration: 30 * time.Second})))
		Expect(got.Spec.Sync.SettleTime).To(HaveValue(Equal(metav1.Duration{Duration: 5 * time.Second})))
		Expect(got.Spec.Sync.ConflictPolicy).To(Equal(treebindv1alpha1.ConflictPolicyFollowRemote))
		Expect(string(got.Spec.Sync.ConflictPolicy)).To(Equal(agentconfig.DefaultConflictPolicy))
	})

	It("defaults the placement to standalone and leaves the agent unset", func() {
		tb := newTreebind("schema-placement-default")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Spec.Placement.Mode).To(Equal(treebindv1alpha1.PlacementModeStandalone))
		Expect(got.Spec.Agent).To(BeNil())
	})

	It("defaults the placement mode when the placement is an empty object", func() {
		tb := newTreebind("schema-placement-empty")
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(tb)
		Expect(err).NotTo(HaveOccurred())
		u := &unstructured.Unstructured{Object: raw}
		u.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
		Expect(unstructured.SetNestedMap(u.Object, map[string]any{}, "spec", "placement")).To(Succeed())

		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Spec.Placement.Mode).To(Equal(treebindv1alpha1.PlacementModeStandalone))
	})

	It("rejects updates to the immutable target fields", func() {
		tb := newTreebind("schema-immutable")
		tb.Spec.Target.SubPath = existingSubPath
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		byClaim := tb.DeepCopy()
		byClaim.Spec.Target.ClaimName = "other-data"
		err := k8sClient.Update(ctx, byClaim)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("claimName is immutable")))

		bySubPath := tb.DeepCopy()
		bySubPath.Spec.Target.SubPath = "elsewhere"
		err = k8sClient.Update(ctx, bySubPath)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("subPath is immutable")))

		mutable := tb.DeepCopy()
		mutable.Spec.Repository.Branch = "develop"
		Expect(k8sClient.Update(ctx, mutable)).To(Succeed())
	})

	It("rejects setting or clearing the optional subPath after creation", func() {
		withoutSubPath := newTreebind("schema-subpath-unset")
		Expect(k8sClient.Create(ctx, withoutSubPath)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, withoutSubPath)).To(Succeed()) })

		added := withoutSubPath.DeepCopy()
		added.Spec.Target.SubPath = existingSubPath
		err := k8sClient.Update(ctx, added)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("subPath is immutable")))

		withSubPath := newTreebind("schema-subpath-set")
		withSubPath.Spec.Target.SubPath = existingSubPath
		Expect(k8sClient.Create(ctx, withSubPath)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, withSubPath)).To(Succeed()) })

		cleared := withSubPath.DeepCopy()
		cleared.Spec.Target.SubPath = ""
		err = k8sClient.Update(ctx, cleared)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("subPath is immutable")))
	})

	It("caps metadata.name so the sync pod name fits in a DNS label", func() {
		tooLong := newTreebind(strings.Repeat("a", 57))
		err := k8sClient.Create(ctx, tooLong)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring("56 characters")))

		longest := newTreebind(strings.Repeat("a", 56))
		Expect(k8sClient.Create(ctx, longest)).To(Succeed())
		Expect(k8sClient.Delete(ctx, longest)).To(Succeed())
	})

	DescribeTable("refuses a metadata.name that the headless Service of the sync cannot be named after",
		func(name string) {
			err := k8sClient.Create(ctx, newTreebind(name))
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring("must be a DNS label")))
		},
		Entry("with a dot", "a.b"),
		Entry("with a dot after a dash", "dashboards-.prod"),
		Entry("with upper-case letters", "Dashboards"),
		Entry("with an underscore", "dash_boards"),
		Entry("with a leading '-'", "-dashboards"),
		Entry("with a trailing '-'", "dashboards-"),
		// A Service name must start with a letter on Kubernetes 1.35, which the chart
		// supports; the relaxed check that allows a digit is on from 1.36.
		Entry("that starts with a digit", "9dashboards"),
	)

	DescribeTable("accepts a metadata.name that the headless Service of the sync can be named after",
		func(name string) {
			tb := newTreebind(name)
			Expect(k8sClient.Create(ctx, tb)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
		},
		Entry("of one letter", "a"),
		Entry("with dashes and digits", "dash-boards-2"),
	)

	It("stores the status fields through the status subresource", func() {
		tb := newTreebind("schema-status")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		syncTime := metav1.NewTime(time.Now().Truncate(time.Second))
		capacity := resource.MustParse("10Gi")
		tb.Status = treebindv1alpha1.TreebindStatus{
			ObservedGeneration: tb.Generation,
			LastSyncedCommit:   "9f2c1ab0d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9",
			LastSyncTime:       &syncTime,
			Volume: &treebindv1alpha1.VolumeStatus{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany},
				StorageClassName: new(storageClass),
				Capacity:         &capacity,
				Driver:           csiDriver,
				FSType:           "ext4",
			},
		}
		Expect(k8sClient.Status().Update(ctx, tb)).To(Succeed())

		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
		Expect(got.Status.ObservedGeneration).To(Equal(tb.Generation))
		Expect(got.Status.LastSyncedCommit).To(Equal("9f2c1ab0d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9"))
		Expect(got.Status.LastSyncTime).NotTo(BeNil())
		Expect(got.Status.LastSyncTime.Time).To(BeTemporally("==", syncTime.Time))
		Expect(got.Status.Volume).NotTo(BeNil(), "the CRD dropped status.volume")
		Expect(got.Status.Volume.AccessModes).To(Equal(
			[]corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany}))
		Expect(got.Status.Volume.StorageClassName).To(HaveValue(Equal(storageClass)))
		Expect(got.Status.Volume.Capacity).NotTo(BeNil())
		Expect(got.Status.Volume.Capacity.String()).To(Equal("10Gi"))
		Expect(got.Status.Volume.Driver).To(Equal(csiDriver))
		Expect(got.Status.Volume.FSType).To(Equal("ext4"))
	})

	It("takes in status.volume as many access modes as Kubernetes has", func() {
		tb := newTreebind("schema-volume-modes")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		tb.Status.Volume = &treebindv1alpha1.VolumeStatus{AccessModes: []corev1.PersistentVolumeAccessMode{
			corev1.ReadWriteOnce, corev1.ReadOnlyMany, corev1.ReadWriteMany, corev1.ReadWriteOncePod,
		}}
		Expect(k8sClient.Status().Update(ctx, tb)).To(Succeed())
	})

	// The longest provisioner of a StorageClass that Kubernetes takes is a qualified name: a prefix of 253 characters, a
	// slash and a name of 63.
	It("takes in status.volume the longest driver that Kubernetes takes, and no longer one", func() {
		tb := newTreebind("schema-volume-driver")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })
		prefix := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 61)
		longest := prefix + "/" + strings.Repeat("b", 63)
		Expect(longest).To(HaveLen(317))

		tb.Status.Volume = &treebindv1alpha1.VolumeStatus{Driver: longest + "b"}
		Expect(k8sClient.Status().Update(ctx, tb)).To(MatchError(ContainSubstring("status.volume.driver")))

		tb.Status.Volume.Driver = longest
		Expect(k8sClient.Status().Update(ctx, tb)).To(Succeed())
	})

	// The longest type of a FUSE file system that fsconfig(2) makes is fuseblk, a dot and a subtype of 255 bytes.
	It("takes in status.volume a type of a file system of at most 263 printable characters with no space", func() {
		tb := newTreebind("schema-volume-fstype")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })
		longest := "fuseblk." + strings.Repeat("a", 255)
		Expect(longest).To(HaveLen(263))

		for _, refused := range []string{longest + "a", "fuse.my fs", "ext4\n", "fuse.\x01", "fuse.caf\u00e9"} {
			tb.Status.Volume = &treebindv1alpha1.VolumeStatus{FSType: refused}
			Expect(k8sClient.Status().Update(ctx, tb)).To(MatchError(ContainSubstring("status.volume.fsType")),
				"the CRD took %q", refused)
		}

		for _, taken := range []string{longest, `fuse.my\040fs`, "fuse.!~"} {
			tb.Status.Volume = &treebindv1alpha1.VolumeStatus{FSType: taken}
			Expect(k8sClient.Status().Update(ctx, tb)).To(Succeed(), "the CRD refused %q", taken)
		}
	})

	DescribeTable("accepts an object that satisfies the schema",
		func(mutate func(*treebindv1alpha1.Treebind)) {
			tb := newTreebind("schema-ok")
			mutate(tb)

			Expect(k8sClient.Create(ctx, tb)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
		},
		Entry("with an ssh URL, a key and known hosts", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.URL = sshRepositoryURL
			tb.Spec.Repository.Auth = newSSHAuth()
		}),
		Entry("with an https URL and an unused key and known hosts", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Auth = newSSHAuth()
		}),
		Entry("with an https URL", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.URL = httpsRepositoryURL
		}),
		Entry("with a nested repository path", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Path = "grafana/dashboards"
		}),
		Entry("with a slash in the branch name", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = "feature/retry-sync"
		}),
		Entry("with a nested subPath", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Target.SubPath = subPathNested
		}),
		Entry("with a subPath that only looks like the agent's state directory", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Target.SubPath = subPathLookalike
		}),
		Entry("with a dot-prefixed directory that is not .git in the repository path", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Path = ".github/dashboards"
		}),
		Entry("with dots inside a release branch name", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = branchRelease
		}),
		Entry("with an absolute mountPath", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Target.MountPath = "/work"
		}),
		Entry("with the 1s minimum interval and settle time", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.Interval = &metav1.Duration{Duration: time.Second}
			tb.Spec.Sync.SettleTime = &metav1.Duration{Duration: time.Second}
		}),
		Entry("with relative glob patterns", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Paths = &treebindv1alpha1.PathsSpec{
				Include: []string{"dashboards/**/*.json"},
				Exclude: []string{"*.tmp", ".git/**"},
			}
		}),
		// The SELinux options that Pod Security baseline allows: a level, and one of four types (docs/adr/0063).
		Entry("with an SELinux level only", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{Level: testSELinuxLevel}}
		}),
		Entry("with empty SELinux options", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{}}
		}),
		Entry("with the SELinux type container_t", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{Type: "container_t"}}
		}),
		Entry("with the SELinux type container_init_t and a level", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{
				Type: "container_init_t", Level: testSELinuxLevel,
			}}
		}),
		Entry("with the SELinux type container_kvm_t", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{Type: "container_kvm_t"}}
		}),
		Entry("with the SELinux type container_engine_t", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{Type: "container_engine_t"}}
		}),
		Entry("with the SELinux change policy MountOption", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxChangePolicy: new(corev1.SELinuxChangePolicyMountOption)}
		}),
		Entry("with the SELinux change policy Recursive", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxChangePolicy: new(corev1.SELinuxChangePolicyRecursive)}
		}),
	)

	DescribeTable("rejects an object that breaks the schema",
		func(mutate func(*treebindv1alpha1.Treebind), field string) {
			tb := newTreebind("schema-invalid")
			mutate(tb)

			err := k8sClient.Create(ctx, tb)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(field)))
		},
		Entry("without a repository URL",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.URL = "" },
			"spec.repository.url"),
		Entry("without a claim name",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.ClaimName = "" },
			"spec.target.claimName"),
		Entry("with a direction that is neither pull nor bidirectional",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Sync.Direction = "sideways" },
			"spec.sync.direction"),
		Entry("with an unknown conflict policy",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Sync.ConflictPolicy = "merge" },
			"spec.sync.conflictPolicy"),
		Entry("with a key reference that names no key",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
					SSHKeySecretRef: &treebindv1alpha1.KeySelector{Name: "dashboards-deploy-key"},
				}
			},
			"spec.repository.auth.sshKeySecretRef.key"),
		Entry("with a repository URL that has no scheme",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.URL = "github.com/example/dashboards.git" },
			"spec.repository.url"),
		Entry("with an scp-style repository URL",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.URL = "git@github.com:example/dashboards.git" },
			"spec.repository.url"),
		Entry("with a git protocol repository URL",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "git://github.com/example/dashboards.git"
			},
			"spec.repository.url"),
		Entry("with a file repository URL",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.URL = "file:///srv/git/dashboards.git" },
			"spec.repository.url"),
		Entry("with whitespace in the repository URL",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "https://github.com/example/dash boards.git"
			},
			"spec.repository.url"),
		Entry("with a password in the repository URL",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "https://user:secret@github.com/example/dashboards.git"
			},
			"spec.repository.url"),
		Entry("with an absolute repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "/dashboards" },
			"spec.repository.path"),
		Entry("with a parent segment in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "dashboards/../secrets" },
			"spec.repository.path"),
		Entry("with an empty segment in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "dashboards//grafana" },
			"spec.repository.path"),
		Entry("with a dot as the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "." },
			"spec.repository.path"),
		Entry("with a backslash in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = `dashboards\grafana` },
			"spec.repository.path"),
		Entry("with a parent segment in the subPath",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.SubPath = "../other" },
			"spec.target.subPath"),
		Entry("with a relative mountPath",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.MountPath = "work" },
			"spec.target.mountPath"),
		Entry("with a parent segment in the mountPath",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.MountPath = "/work/../etc" },
			"spec.target.mountPath"),
		Entry("with a double dot in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "release..main" },
			"spec.repository.branch"),
		Entry("with a reflog expression in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "main@{1}" },
			"spec.repository.branch"),
		Entry("with a leading dash in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "-main" },
			"spec.repository.branch"),
		Entry("with a leading slash in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "/main" },
			"spec.repository.branch"),
		Entry("with a .lock suffix in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "main.lock" },
			"spec.repository.branch"),
		Entry("with a trailing slash in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "main/" },
			"spec.repository.branch"),
		Entry("with an interval under a second",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Sync.Interval = &metav1.Duration{Duration: 500 * time.Millisecond}
			},
			"spec.sync.interval"),
		Entry("with a zero settle time",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Sync.SettleTime = &metav1.Duration{} },
			"spec.sync.settleTime"),
		Entry("with an absolute include pattern",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Include: []string{"/etc/**"}}
			},
			"spec.paths.include[0]"),
		Entry("with a parent segment in an exclude pattern",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Exclude: []string{"foo/../bar"}}
			},
			"spec.paths.exclude[0]"),
		Entry("with an empty include pattern",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Paths = &treebindv1alpha1.PathsSpec{Include: []string{""}}
			},
			"spec.paths.include[0]"),
		Entry("with a token as the only userinfo of an https URL",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "https://ghp_example@github.com/example/dashboards.git"
			},
			"spec.repository.url"),
		Entry("with a control character in the repository URL",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = "https://github.com/example/dash\x00boards.git"
			},
			"spec.repository.url"),
		Entry("with whitespace in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "main foo" },
			"spec.repository.branch"),
		Entry("with a colon in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "origin:main" },
			"spec.repository.branch"),
		Entry("with a component starting with a dot in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "feature/.hidden" },
			"spec.repository.branch"),
		Entry("with an empty component in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "feature//sync" },
			"spec.repository.branch"),
		Entry("with a trailing dot in the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "release." },
			"spec.repository.branch"),
		Entry("with a lone @ as the branch",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Branch = "@" },
			"spec.repository.branch"),
		Entry("with a .git segment in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = ".git/hooks" },
			"spec.repository.path"),
		Entry("with a dot segment in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "dashboards/./grafana" },
			"spec.repository.path"),
		Entry("with a trailing slash in the repository path",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.Path = "dashboards/" },
			"spec.repository.path"),
		Entry("with a .git segment in the subPath",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.SubPath = "grafana/.git" },
			"spec.target.subPath"),
		Entry("with the agent's state directory as the subPath",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.SubPath = subPathState },
			"spec.target.subPath"),
		Entry("with a subPath inside the agent's state directory",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Target.SubPath = subPathStateGit },
			"spec.target.subPath"),
		Entry("with a placement mode that is neither standalone nor sidecar",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Placement.Mode = "sideCar" },
			"spec.placement.mode"),
		Entry("with a negative runAsUser",
			func(tb *treebindv1alpha1.Treebind) {
				runAsUser := int64(-1)
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{RunAsUser: &runAsUser}
			},
			"spec.agent.runAsUser"),
		Entry("with more than 32 tolerations",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{
					Tolerations: make([]corev1.Toleration, 33),
				}
			},
			"spec.agent.tolerations"),
		Entry("with an imagePullSecrets entry that has no name",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{
					ImagePullSecrets: []corev1.LocalObjectReference{{}},
				}
			},
			"spec.agent.imagePullSecrets[0]"),
		Entry("with more than 32 labels",
			func(tb *treebindv1alpha1.Treebind) {
				labels := make(map[string]string, 33)
				for i := range 33 {
					labels[fmt.Sprintf("label-%d", i)] = "value"
				}
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{Labels: labels}
			},
			"spec.agent.labels"),
		// spec.agent cannot give the sync pod an SELinux context that Pod Security baseline refuses (docs/adr/0063).
		Entry("with an SELinux type that Pod Security baseline does not allow",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{Type: "spc_t"}}
			},
			"spec.agent.seLinuxOptions"),
		Entry("with an SELinux user",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{
					User: "system_u", Level: testSELinuxLevel,
				}}
			},
			"spec.agent.seLinuxOptions"),
		Entry("with an SELinux role",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxOptions: &corev1.SELinuxOptions{
					Role: "system_r", Level: testSELinuxLevel,
				}}
			},
			"spec.agent.seLinuxOptions"),
		Entry("with an SELinux change policy that Kubernetes does not know",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxChangePolicy: new(corev1.PodSELinuxChangePolicy("Always"))}
			},
			"spec.agent.seLinuxChangePolicy"),
		Entry("with an empty SELinux change policy",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Agent = &treebindv1alpha1.AgentSpec{SELinuxChangePolicy: new(corev1.PodSELinuxChangePolicy(""))}
			},
			"spec.agent.seLinuxChangePolicy"),
		Entry("with an ssh URL and no auth",
			func(tb *treebindv1alpha1.Treebind) { tb.Spec.Repository.URL = sshRepositoryURL },
			"spec.repository"),
		Entry("with an ssh URL and only the key",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = sshRepositoryURL
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef()}
			},
			"spec.repository"),
		Entry("with an ssh URL and only the known hosts",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = sshRepositoryURL
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{KnownHostsConfigMapRef: knownHostsRef()}
			},
			"spec.repository"),
		Entry("with an ssh URL and an empty auth block",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = sshRepositoryURL
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{}
			},
			"spec.repository"),
		// The rule of the credentials reads the scheme in any case, which still counts for a Treebind that was stored with
		// such an address and has its auth taken away.
		Entry("with an upper-case ssh scheme and no auth",
			func(tb *treebindv1alpha1.Treebind) {
				tb.Spec.Repository.URL = upperSSHRepositoryURL
			},
			"an ssh:// repository needs auth.sshKeySecretRef"),
	)

	DescribeTable("accepts a repository address that has its scheme in lower case and a host",
		func(address string) {
			tb := newTreebind("schema-address-ok")
			tb.Spec.Repository.URL = address
			tb.Spec.Repository.Auth = newSSHAuth()

			Expect(k8sClient.Create(ctx, tb)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
		},
		Entry("ssh with a user", "ssh://git@git.example.com/acme/dashboards.git"),
		Entry("ssh without a user", "ssh://git.example.com/acme/dashboards.git"),
		Entry("ssh with a port", "ssh://git@git.example.com:2222/acme/dashboards.git"),
		Entry("ssh with an IPv6 host", "ssh://git@[2001:db8::1]/dashboards.git"),
		Entry("ssh with an IPv6 host and a port", "ssh://git@[2001:db8::1]:2222/dashboards.git"),
		Entry("https with a port and a path", "https://git.example.com:8443/acme/dashboards.git"),
		Entry("https with an IPv6 host and a port", "https://[2001:db8::1]:8443/dashboards.git"),
	)

	DescribeTable("refuses an http:// address, which sends the files and any credential in the clear",
		func(address string) {
			tb := newTreebind("schema-address-http")
			tb.Spec.Repository.URL = address

			err := k8sClient.Create(ctx, tb)

			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(plainHTTPRefused)))
		},
		Entry("http", httpRepositoryURL),
		Entry("http with a port", "http://git.internal:8080/dashboards.git"),
		Entry("http in capitals", "HTTP://git.internal/x.git"),
		Entry("http with a user", "http://user@git.internal/x.git"),
	)

	DescribeTable("refuses a repository address without a scheme in lower case, // and a host",
		func(address string) {
			tb := newTreebind("schema-address-form")
			tb.Spec.Repository.URL = address
			// The credentials of an ssh address, so that its form is what is refused.
			tb.Spec.Repository.Auth = newSSHAuth()

			err := k8sClient.Create(ctx, tb)

			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(repositoryURLForm)))
		},
		Entry("ssh with one slash", "ssh:/h/x.git"),
		Entry("ssh without a host", "ssh:///x.git"),
		Entry("ssh with a user and no host", "ssh://git@/x.git"),
		Entry("ssh with a port and no host", "ssh://git@:22/x.git"),
		Entry("nothing but a scheme", "ssh:"),
		Entry("https with a port and no host", "https://:443/x.git"),
		Entry("https with three slashes", "https:///git.example.com/x.git"),
		Entry("SSH in capitals", upperSSHRepositoryURL),
		Entry("HTTPS in capitals", "HTTPS://git.example.com/x.git"),
		Entry("Https with one capital", "Https://git.example.com/x.git"),
		Entry("HTTP in capitals", "HTTP://git.internal/x.git"),
		Entry("a token under a scheme in capitals", "HTTPS://sometoken@git.example.com/repo.git"),
		Entry("a token under a scheme with one slash", "https:/sometoken@git.example.com/repo.git"),
	)

	DescribeTable("accepts an appSelector that selects by a label or by an expression",
		func(name string, selector *metav1.LabelSelector) {
			tb := newTreebind(name)
			tb.Spec.Placement.AppSelector = selector

			Expect(k8sClient.Create(ctx, tb)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

			got := &treebindv1alpha1.Treebind{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tb), got)).To(Succeed())
			Expect(got.Spec.Placement.AppSelector).To(Equal(selector))
			Expect(got.Spec.Placement.Mode).To(Equal(treebindv1alpha1.PlacementModeStandalone))
		},
		Entry("by a label", "schema-selector-label",
			&metav1.LabelSelector{MatchLabels: map[string]string{"app": "grafana"}}),
		Entry("by an expression", "schema-selector-expression",
			&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "app", Operator: metav1.LabelSelectorOpExists},
			}}),
	)

	// An empty selector selects every pod of the namespace. It is sent as unstructured, because the Go types leave an
	// empty map and an empty list out.
	DescribeTable("refuses an appSelector that selects every pod",
		func(name string, selector map[string]any) {
			fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newTreebind(name))
			Expect(err).NotTo(HaveOccurred())
			tb := &unstructured.Unstructured{Object: fields}
			tb.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
			Expect(unstructured.SetNestedMap(tb.Object, selector, "spec", "placement", "appSelector")).To(Succeed())

			err = k8sClient.Create(ctx, tb)

			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(And(ContainSubstring("spec.placement.appSelector"),
				ContainSubstring("an empty selector would match every pod"))))
		},
		Entry("with nothing in it", "schema-selector-empty", map[string]any{}),
		Entry("with an empty matchLabels", "schema-selector-no-labels", map[string]any{"matchLabels": map[string]any{}}),
		Entry("with an empty matchExpressions", "schema-selector-no-expressions",
			map[string]any{"matchExpressions": []any{}}),
		Entry("with both empty", "schema-selector-both-empty",
			map[string]any{"matchLabels": map[string]any{}, "matchExpressions": []any{}}),
	)

	DescribeTable("takes a token only alone and only for an https repository",
		func(name, url string, auth *treebindv1alpha1.AuthSpec, refusal string) {
			tb := newTreebind(name)
			tb.Spec.Repository.URL = url
			tb.Spec.Repository.Auth = auth

			err := k8sClient.Create(ctx, tb)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(refusal)))
		},
		Entry("a token for an https repository", "schema-token-https", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()}, ""),
		Entry("a token beside known hosts", "schema-token-hosts", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), KnownHostsConfigMapRef: knownHostsRef()}, ""),
		Entry("a token and an ssh key", "schema-token-ssh-key", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), SSHKeySecretRef: sshKeyRef()},
			"auth.tokenSecretRef and auth.sshKeySecretRef must not both be set"),
		Entry("a token for an ssh repository", "schema-token-ssh-url", sshRepositoryURL,
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), KnownHostsConfigMapRef: knownHostsRef()},
			"auth.tokenSecretRef needs an https:// url"),
		Entry("a token for an http repository", "schema-token-http", "http://git.example.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()}, "auth.tokenSecretRef needs an https:// url"),
		Entry("a token with a user name of its own", "schema-token-user", "https://gitlab.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), Username: "x-token-auth"}, ""),
		Entry("a user name with a colon", "schema-token-user-colon", "https://gitlab.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), Username: "user:token"}, "username must not have a colon"),
		Entry("a user name with a line break", "schema-token-user-line", "https://gitlab.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef(), Username: "user\npassword=x"}, "username must not have a colon"),
		Entry("a user name without a token", "schema-user-alone", "https://gitlab.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{Username: "someone"}, "auth.username needs auth.tokenSecretRef"),
		Entry("a user name for an ssh repository", "schema-user-ssh", sshRepositoryURL,
			&treebindv1alpha1.AuthSpec{Username: "git", SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef()},
			"auth.username needs auth.tokenSecretRef"),
	)

	DescribeTable("takes a GitHub App only alone and only for an https repository of owner and name",
		func(name, url string, auth *treebindv1alpha1.AuthSpec, refusal string) {
			tb := newTreebind(name)
			tb.Spec.Repository.URL = url
			tb.Spec.Repository.Auth = auth

			err := k8sClient.Create(ctx, tb)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(refusal)))
		},
		Entry("an App for a repository of GitHub", "schema-app-https", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, ""),
		Entry("an App for an address with no .git", "schema-app-no-git", "https://github.com/example/dashboards",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, ""),
		Entry("an App for a server of GitHub Enterprise, with a port", "schema-app-ghes", "https://ghe.example.org:8443/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, ""),
		Entry("an App beside known hosts, which https ignores", "schema-app-hosts", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp(), KnownHostsConfigMapRef: knownHostsRef()}, ""),
		Entry("an App and a token", "schema-app-token", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp(), TokenSecretRef: tokenRef()},
			"auth.githubApp and auth.tokenSecretRef must not both be set"),
		Entry("an App and an ssh key", "schema-app-ssh-key", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp(), SSHKeySecretRef: sshKeyRef()},
			"auth.githubApp and auth.sshKeySecretRef must not both be set"),
		Entry("an App for an ssh repository", "schema-app-ssh-url", sshRepositoryURL,
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp(), KnownHostsConfigMapRef: knownHostsRef()},
			"auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App for an address with no repository", "schema-app-owner-only", "https://github.com/example",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, "auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App for an address with a path of more than owner and name", "schema-app-deep", "https://github.com/example/a/b.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, "auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App for an address with a query", "schema-app-query", "https://github.com/example/a.git?x=1",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, "auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App for a repository whose name is only .git", "schema-app-dot-git", "https://github.com/example/.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, "auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App for an owner that is ..", "schema-app-dot-dot", "https://github.com/../dashboards",
			&treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}, "auth.githubApp needs an address of the form https://host/owner/name"),
		Entry("an App with no number", "schema-app-zero", "https://github.com/example/dashboards.git",
			&treebindv1alpha1.AuthSpec{GitHubApp: &treebindv1alpha1.GitHubAppSpec{InstallationID: 7, PrivateKeySecretRef: *appKeyRef()}},
			"should be greater than or equal to 1"),
	)

	// A pull request is of the commits that the agent makes, with the token of a GitHub App, for a repository of the whole
	// branch, and from a branch of the agent's own that is not the one that it follows (docs/adr/0082).
	DescribeTable("takes pull requests only for a bidirectional Treebind that is a GitHub App, of the whole repository, on a branch of its own",
		func(name string, change func(tb *treebindv1alpha1.Treebind), refusal string) {
			tb := newTreebind(name)
			tb.Spec.Repository.URL = "https://github.com/example/dashboards.git"
			tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: gitHubApp()}
			tb.Spec.Sync.PullRequest = &treebindv1alpha1.PullRequestSpec{}
			change(tb)

			err := k8sClient.Create(ctx, tb)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(refusal)))
		},
		Entry("an empty setting", "schema-pr-empty", func(*treebindv1alpha1.Treebind) {}, ""),
		Entry("a branch of its own", "schema-pr-branch", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "sync/dashboards"
		}, ""),
		Entry("a branch that only starts like the followed one", "schema-pr-prefix", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "ma"
		}, ""),
		// A followed branch that is not named is the repository's default, which the API server cannot know, so a branch of the agent's
		// own needs the followed one to be named, to tell them apart.
		Entry("a branch when the followed one is not named", "schema-pr-no-followed", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = ""
			tb.Spec.Sync.PullRequest.Branch = branchMain
		}, "sync.pullRequest.branch needs repository.branch"),
		Entry("no branch of its own and no followed branch", "schema-pr-nothing-named", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = ""
		}, ""),
		Entry("the default branch of its own beside a followed branch that is its directory", "schema-pr-default-dir", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = dirTreebind
		}, "repository.branch must not be treebind or in it"),
		Entry("the default branch of its own beside a followed branch in its directory, in another case", "schema-pr-default-in", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = "Treebind/default"
		}, "repository.branch must not be treebind or in it"),
		Entry("a followed branch that only starts like the directory of the default one", "schema-pr-default-like", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = "treebind-docs"
		}, ""),
		Entry("a branch of its own beside a followed branch in the directory of the default one", "schema-pr-own-named", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = "treebind/docs"
			tb.Spec.Sync.PullRequest.Branch = "sync/dashboards"
		}, ""),
		Entry("a Treebind that only pulls", "schema-pr-pull", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.Direction = treebindv1alpha1.SyncDirectionPull
		}, "sync.pullRequest needs sync.direction bidirectional"),
		Entry("no way to authenticate", "schema-pr-no-auth", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Auth = nil
		}, "sync.pullRequest needs repository.auth.githubApp"),
		Entry("a token in place of the App", "schema-pr-token", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()}
		}, "sync.pullRequest needs repository.auth.githubApp"),
		Entry("an ssh key in place of the App", "schema-pr-ssh", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.URL = sshRepositoryURL
			tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef()}
		}, "sync.pullRequest needs repository.auth.githubApp"),
		Entry("a directory of the repository", "schema-pr-path", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Path = "docs"
		}, "sync.pullRequest does not go with repository.path"),
		Entry("a branch that is the followed one", "schema-pr-same", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = branchMain
		}, "sync.pullRequest.branch must not be the branch that the checkout follows"),
		Entry("a branch that is the followed one in another case", "schema-pr-case", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "MAIN"
		}, "sync.pullRequest.branch must not be the branch that the checkout follows"),
		Entry("a branch in the directory of the followed one", "schema-pr-below", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "main/pr"
		}, "sync.pullRequest.branch must not be the branch that the checkout follows"),
		Entry("a branch that the followed one is in the directory of", "schema-pr-above", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Repository.Branch = "feature/x"
			tb.Spec.Sync.PullRequest.Branch = "feature"
		}, "sync.pullRequest.branch must not be the branch that the checkout follows"),
		Entry("a branch with two dots", "schema-pr-dots", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "x..y"
		}, "branch must not contain '..'"),
		Entry("a branch that starts with a dash", "schema-pr-dash", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "-x"
		}, "branch must not contain '..' or '@{', start with '-'"),
		Entry("a branch that ends with .lock", "schema-pr-lock", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "x.lock"
		}, "branch must not contain '..' or '@{', start with '-'"),
		Entry("a branch with a space", "schema-pr-space", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "has space"
		}, "branch must not contain whitespace"),
		Entry("a branch that is a component that starts with a dot", "schema-pr-hidden", func(tb *treebindv1alpha1.Treebind) {
			tb.Spec.Sync.PullRequest.Branch = "a/.b"
		}, "branch must not contain whitespace"),
	)

	DescribeTable("takes a CA bundle only for an https repository",
		func(name, url string, network *treebindv1alpha1.NetworkSpec, refusal string) {
			tb := newTreebind(name)
			tb.Spec.Repository.URL = url
			if url == sshRepositoryURL {
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
					SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(),
				}
			}
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: network}

			err := k8sClient.Create(ctx, tb)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(refusal)))
		},
		Entry("a CA bundle for https", "schema-ca-https", "https://git.example.com/example/dashboards.git",
			caBundleNetwork(), ""),
		Entry("a CA bundle for ssh", "schema-ca-ssh", sshRepositoryURL, caBundleNetwork(),
			"agent.network.caBundleConfigMapRef needs an https:// url"),
		Entry("a CA bundle for an ssh repository without auth", "schema-ca-ssh-bare", "ssh://git@git.example.com/a.git",
			caBundleNetwork(), "agent.network.caBundleConfigMapRef needs an https:// url"),
		Entry("an empty network for ssh", "schema-network-empty", sshRepositoryURL, &treebindv1alpha1.NetworkSpec{}, ""),
	)

	DescribeTable("takes an HTTPS proxy only for an https repository",
		func(name, url string, network *treebindv1alpha1.NetworkSpec, refusal string) {
			tb := newTreebind(name)
			tb.Spec.Repository.URL = url
			if url == sshRepositoryURL {
				tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{
					SSHKeySecretRef: sshKeyRef(), KnownHostsConfigMapRef: knownHostsRef(),
				}
			}
			tb.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: network}

			err := k8sClient.Create(ctx, tb)
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring(refusal)))
		},
		Entry("a proxy for https", "schema-proxy-https", httpsRepositoryURL, proxyNetwork(testProxyAddress), ""),
		Entry("a proxy and a CA bundle for https", "schema-proxy-ca-https", httpsRepositoryURL, networkOfTheTests(), ""),
		Entry("a proxy for ssh", "schema-proxy-ssh", sshRepositoryURL, proxyNetwork(testProxyAddress),
			"agent.network.httpsProxy needs an https:// url"),
		Entry("a proxy for an ssh repository without auth", "schema-proxy-ssh-bare", "ssh://git@git.example.com/a.git",
			proxyNetwork(testProxyAddress), "agent.network.httpsProxy needs an https:// url"),
		Entry("an IPv4 proxy at port 1", "schema-proxy-v4", httpsRepositoryURL, proxyNetwork("http://10.0.0.1:1"), ""),
		Entry("an IPv6 proxy at the last port", "schema-proxy-v6", httpsRepositoryURL, proxyNetwork("http://[::1]:65535"), ""),
		Entry("a proxy with no port", "schema-proxy-noport", httpsRepositoryURL, proxyNetwork("http://proxy.corp.example"),
			proxyRefusal),
		Entry("a proxy with a path", "schema-proxy-path", httpsRepositoryURL, proxyNetwork("http://proxy.corp.example:3128/x"),
			proxyRefusal),
		Entry("a proxy with a trailing slash", "schema-proxy-slash", httpsRepositoryURL,
			proxyNetwork("http://proxy.corp.example:3128/"), proxyRefusal),
		Entry("a proxy with a login", "schema-proxy-login", httpsRepositoryURL,
			proxyNetwork("http://user:secret@proxy.corp.example:3128"), proxyRefusal),
		Entry("a proxy with a query", "schema-proxy-query", httpsRepositoryURL,
			proxyNetwork("http://proxy.corp.example:3128?x=1"), proxyRefusal),
		Entry("a proxy that is spoken to over TLS", "schema-proxy-tls", httpsRepositoryURL,
			proxyNetwork("https://proxy.corp.example:3128"), proxyRefusal),
		Entry("a proxy with no scheme", "schema-proxy-scheme", httpsRepositoryURL, proxyNetwork("proxy.corp.example:3128"),
			proxyRefusal),
		Entry("a proxy at port 0", "schema-proxy-zero", httpsRepositoryURL, proxyNetwork("http://proxy.corp.example:0"),
			proxyRefusal),
		Entry("a proxy beyond the last port", "schema-proxy-high", httpsRepositoryURL,
			proxyNetwork("http://proxy.corp.example:65536"), proxyRefusal),
		Entry("a proxy by a dotted quad with a leading zero", "schema-proxy-octal", httpsRepositoryURL,
			proxyNetwork("http://010.0.0.1:3128"), proxyRefusal),
		Entry("a proxy by a single number", "schema-proxy-number", httpsRepositoryURL,
			proxyNetwork("http://2130706433:3128"), proxyRefusal),
		Entry("a proxy by a short dotted number", "schema-proxy-short", httpsRepositoryURL,
			proxyNetwork("http://127.1:3128"), proxyRefusal),
		Entry("a proxy by a hexadecimal number", "schema-proxy-hex", httpsRepositoryURL,
			proxyNetwork("http://0x7f000001:3128"), proxyRefusal),
		Entry("a proxy by an address beyond 255", "schema-proxy-256", httpsRepositoryURL,
			proxyNetwork("http://256.1.1.1:3128"), proxyRefusal),
		Entry("a proxy name with an empty part", "schema-proxy-empty-part", httpsRepositoryURL,
			proxyNetwork("http://a..b:3128"), proxyRefusal),
		Entry("a proxy in brackets that is no IPv6 address", "schema-proxy-brackets", httpsRepositoryURL,
			proxyNetwork("http://[:]:3128"), proxyRefusal),
		Entry("a proxy by the name of a service", "schema-proxy-service", httpsRepositoryURL,
			proxyNetwork("http://squid-1.proxy.svc.cluster.local:3128"), ""),
		Entry("a proxy by the last IPv4 address", "schema-proxy-last-v4", httpsRepositoryURL,
			proxyNetwork("http://255.255.255.255:80"), ""),
		Entry("a proxy with no host", "schema-proxy-nohost", httpsRepositoryURL, proxyNetwork("http://:3128"), proxyRefusal),
		Entry("a proxy with a space in its name", "schema-proxy-space", httpsRepositoryURL,
			proxyNetwork("http://proxy corp:3128"), proxyRefusal),
		Entry("a proxy address that is too long", "schema-proxy-long", httpsRepositoryURL,
			proxyNetwork("http://"+strings.Repeat("a", 300)+":3128"), "Too long"),
	)

	It("tells the user what an ssh repository is missing", func() {
		tb := newTreebind("schema-ssh-message")
		tb.Spec.Repository.URL = sshRepositoryURL
		tb.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{SSHKeySecretRef: sshKeyRef()}

		err := k8sClient.Create(ctx, tb)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err).To(MatchError(ContainSubstring(
			"an ssh:// repository needs auth.sshKeySecretRef and auth.knownHostsConfigMapRef")))
	})

	It("applies the same rule when an existing object is edited into an ssh repository", func() {
		tb := newTreebind("schema-ssh-edit")
		Expect(k8sClient.Create(ctx, tb)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tb)).To(Succeed()) })

		bare := tb.DeepCopy()
		bare.Spec.Repository.URL = sshRepositoryURL
		err := k8sClient.Update(ctx, bare)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)

		complete := tb.DeepCopy()
		complete.Spec.Repository.URL = sshRepositoryURL
		complete.Spec.Repository.Auth = newSSHAuth()
		Expect(k8sClient.Update(ctx, complete)).To(Succeed())
	})
})

func caBundleNetwork() *treebindv1alpha1.NetworkSpec {
	return &treebindv1alpha1.NetworkSpec{CABundleConfigMapRef: &treebindv1alpha1.KeySelector{Name: testCAName, Key: "ca.crt"}}
}

// testProxyAddress is a proxy that the tests name.
const testProxyAddress = "http://proxy.corp.example:3128"

// proxyRefusal is what the API server says of an address that is not http://host:port.
const proxyRefusal = "httpsProxy has to be http://host:port, with a port and with no user, password or path"

func proxyNetwork(address string) *treebindv1alpha1.NetworkSpec {
	return &treebindv1alpha1.NetworkSpec{HTTPSProxy: address}
}

// networkOfTheTests sets every field of the network block.
func networkOfTheTests() *treebindv1alpha1.NetworkSpec {
	network := caBundleNetwork()
	network.HTTPSProxy = testProxyAddress
	return network
}
