//go:build footprint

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

package footprint

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// treebindCounts are the numbers of Treebinds that the operator is measured with.
var treebindCounts = []int{0, 10, 100}

const (
	operatorNamespace = "treebind-system"
	operatorAccount   = "treebind-controller-manager"
	// leaseName is the LeaderElectionID of cmd/operator.
	leaseName = "c4984a8a.example.org"
	namespace = "footprint"
)

// TestOperator measures the operator with each number of Treebinds, in an API server and etcd of its own for each run (envtest):
// from its start until it has reconciled every Treebind, and a time in which nothing changes. envtest has no kubelet and no
// controllers of Kubernetes, so the StatefulSets that the operator makes never have a pod, and no sync agent answers its polls.
func TestOperator(t *testing.T) {
	// envtest logs through controller-runtime, and what it says is not part of the measurement.
	logf.SetLogger(zap.New(zap.WriteTo(io.Discard)))
	dir := t.TempDir()
	binary := build(t, dir, "./cmd/operator")
	image := baseImage(t, false)
	probes := deploymentProbes(t)
	for _, count := range treebindCounts {
		tab := newTable(fmt.Sprintf("The operator with %d Treebinds; memory limit %s", count, operatorMemory),
			wallColumn, cpuColumn, millicoresColumn, workingSetColumn, anonColumn, mainColumn, meanMainColumn)
		for range runs {
			measureOperator(t, binary, image, probes, count, tab)
		}
		tab.print(os.Stdout)
	}
}

// deploymentProbes are the probes of the operator's container in its Deployment (config/manager/manager.yaml), which the chart's
// has too.
func deploymentProbes(t *testing.T) []*corev1.Probe {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "config", "manager", "manager.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for document := range strings.SplitSeq(string(data), "\n---\n") {
		deployment := &appsv1.Deployment{}
		if err := yaml.Unmarshal([]byte(document), deployment); err != nil {
			t.Fatal(err)
		}
		httpGet := func(probe *corev1.Probe) bool { return probe != nil && probe.HTTPGet != nil }
		for _, c := range deployment.Spec.Template.Spec.Containers {
			if deployment.Kind == "Deployment" && c.Name == "manager" && httpGet(c.LivenessProbe) && httpGet(c.ReadinessProbe) {
				probes := []*corev1.Probe{c.LivenessProbe, c.ReadinessProbe}
				for _, probe := range probes {
					// The kubelet probes every 10 seconds when no period is set, and a period of 0 would call it without a pause.
					probe.PeriodSeconds = cmp.Or(probe.PeriodSeconds, 10)
				}
				return probes
			}
		}
	}
	t.Fatal("config/manager/manager.yaml has no Deployment whose container manager has two HTTP probes")
	return nil
}

func measureOperator(t *testing.T, binary, image string, probes []*corev1.Probe, count int, tab *table) {
	ctx := context.Background()
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{filepath.Join(root, "config", "crd", "bases")}, ErrorIfCRDPathMissing: true,
	}
	config, err := env.Start()
	if err != nil {
		t.Fatalf("envtest does not start (set KUBEBUILDER_ASSETS, as make footprint does): %v", err)
	}
	defer func() { _ = env.Stop() }()
	admin, err := env.AddUser(envtest.User{Name: "footprint", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	kubeconfig, err := admin.KubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// The operator elects its leader in the namespace of its pod, which controller-runtime reads from this file.
	for name, content := range map[string]string{"kubeconfig": string(kubeconfig), "namespace": operatorNamespace} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := treebindv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	objects := make([]client.Object, 0, 3+2*count)
	objects = append(objects, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: operatorNamespace}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: operatorAccount, Namespace: operatorNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})
	for i := range count {
		objects = append(objects, claim(i), treebind(i))
	}
	for _, object := range objects {
		if err := c.Create(ctx, object); err != nil {
			t.Fatal(err)
		}
	}

	options := []string{"--entrypoint", "/manager", "-v", binary + ":/manager:ro",
		"-v", filepath.Join(dir, "kubeconfig") + ":/kubeconfig:ro",
		"-v", filepath.Join(dir, "namespace") + ":/var/run/secrets/kubernetes.io/serviceaccount/namespace:ro",
		"-e", "KUBECONFIG=/kubeconfig", "-e", "POD_NAMESPACE=" + operatorNamespace, "-e", "POD_SERVICE_ACCOUNT=" + operatorAccount,
		"-e", "AGENT_IMAGE=registry.example.org/treebind-agent:footprint"}
	uncache(t, binary)
	// The arguments of the operator's Deployment, with the probes on a free port of the loopback, and the metrics off: nothing
	// scrapes them here.
	health := "127.0.0.1:" + strconv.Itoa(freePort(t))
	operator := startContainer(t, fmt.Sprintf("treebind-footprint-operator-%d", time.Now().UnixNano()), image, operatorMemory,
		options, "--leader-elect", "--health-probe-bind-address="+health, "--metrics-bind-address=0")
	sampler := newSampler(t, operator)
	defer sampler.close()
	// The probes come as the kubelet's would, after their delay and then every period.
	probing, cancel := context.WithCancel(ctx)
	defer cancel()
	// called counts the probes that got to an end before the run did, as a short FOOTPRINT_IDLE can end it before the first.
	var called, answered atomic.Int64
	for _, probe := range probes {
		go every(probing, time.Duration(probe.InitialDelaySeconds)*time.Second, time.Duration(probe.PeriodSeconds)*time.Second,
			func() {
				code := get(probing, "http://"+health+probe.HTTPGet.Path, "")
				if probing.Err() != nil {
					return
				}
				called.Add(1)
				if code == http.StatusOK {
					answered.Add(1)
				}
			})
	}

	waitUntil(t, 5*time.Minute, "the reconcile of every Treebind", func() bool { return reconciled(ctx, t, c, count) })
	tab.add("start, until it leads and has reconciled every Treebind", sampler.end())
	sampler.begin()
	time.Sleep(idle)
	tab.add("idle", sampler.end())
	tab.add("the operator's own peak over the run (VmHWM)", usage{Main: peakRSS(operator.pid)})
	cancel()
	if n := called.Load(); n > 0 && answered.Load() == 0 {
		t.Errorf("the operator answered none of its %d probes", n)
	}
	operator.stop(t)
}

// reconciled says whether the operator holds the lease of the leader, has written the status of every Treebind and made a
// StatefulSet for each.
func reconciled(ctx context.Context, t *testing.T, c client.Client, count int) bool {
	t.Helper()
	lease := &coordinationv1.Lease{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: leaseName}, lease); err != nil ||
		lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity == "" {
		return false
	}
	treebinds, statefulSets := &treebindv1alpha1.TreebindList{}, &appsv1.StatefulSetList{}
	if err := c.List(ctx, treebinds, client.InNamespace(namespace)); err != nil {
		t.Fatal(err)
	}
	if err := c.List(ctx, statefulSets, client.InNamespace(namespace)); err != nil {
		t.Fatal(err)
	}
	for _, item := range treebinds.Items {
		if item.Status.ObservedGeneration != item.Generation {
			return false
		}
	}
	return len(statefulSets.Items) == count
}

func claim(i int) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("data-%d", i), Namespace: namespace},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		},
	}
}

// treebind is a Treebind that syncs in both directions over ssh, as the sample does, with the defaults of the CRD.
func treebind(i int) *treebindv1alpha1.Treebind {
	return &treebindv1alpha1.Treebind{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("app-%d", i), Namespace: namespace},
		Spec: treebindv1alpha1.TreebindSpec{
			Repository: treebindv1alpha1.RepositorySpec{
				URL: fmt.Sprintf("ssh://git@git.example.org/footprint/app-%d.git", i), Branch: "main",
				Auth: &treebindv1alpha1.AuthSpec{
					SSHKeySecretRef:        &treebindv1alpha1.KeySelector{Name: "deploy-key", Key: "id_ed25519"},
					KnownHostsConfigMapRef: &treebindv1alpha1.KeySelector{Name: "known-hosts", Key: "known_hosts"},
				},
			},
			Target: treebindv1alpha1.TargetSpec{ClaimName: fmt.Sprintf("data-%d", i)},
			Sync:   treebindv1alpha1.SyncSpec{Direction: treebindv1alpha1.SyncDirectionBidirectional},
		},
	}
}
