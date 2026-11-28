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
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// The sync pod follows the application to another node (FR-26, R-4, docs/adr/0047): it is deleted, and its replacement is
// placed beside the application by its affinity. It is deleted only when that helps, and never in a loop.

const (
	otherNode   = "kind-worker3"
	thirdNode   = "kind-worker4"
	followStart = "2026-11-28T12:00:00Z"
)

func followNow(t *testing.T) time.Time {
	t.Helper()
	now, err := time.Parse(time.RFC3339, followStart)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// syncPodOn is a running sync pod on the node that was made age before now.
func syncPodOn(node string, now time.Time, age time.Duration) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: podOfSync, UID: "sync-uid", CreationTimestamp: metav1.NewTime(now.Add(-age)),
			Labels: map[string]string{managedByLabel: managedByOperator},
		},
		Spec: corev1.PodSpec{NodeName: node, Affinity: besideTheApplication()},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
				{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
			},
		},
	}
}

// appPodOn is a pod of the application that the scheduler put on the node scheduled before now, and on none for "".
func appPodOn(name, node string, phase corev1.PodPhase, now time.Time, scheduled time.Duration) corev1.Pod {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, CreationTimestamp: metav1.NewTime(now.Add(-scheduled - time.Second)),
			Labels: map[string]string{appLabelKey: appLabelValue},
		},
		Spec:   corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: phase},
	}
	if node == "" {
		pod.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
		}}
		return pod
	}
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(now.Add(-scheduled)),
	}}
	return pod
}

func terminating(pod corev1.Pod, now time.Time) corev1.Pod {
	at := metav1.NewTime(now.Add(-time.Second))
	pod.DeletionTimestamp = &at
	return pod
}

func TestTheSyncPodFollowsTheApplicationOnlyWhenThatHelps(t *testing.T) {
	now := followNow(t)
	settled := followSettle + time.Second
	old := followMinLife + time.Minute
	for name, tt := range map[string]struct {
		syncPod *corev1.Pod
		app     []corev1.Pod
		move    bool
		nodes   []string
		// after is how soon a pass should look again because the situation may be one to follow soon.
		after time.Duration
	}{
		"the application moved to another node": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{appPodOn("app-new", otherNode, corev1.PodPending, now, settled)},
			move:    true, nodes: []string{otherNode},
		},
		"the application runs on the node of the sync pod": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{appPodOn("app", nodeOfSync, corev1.PodRunning, now, settled)},
		},
		"no pod of the application at all": {
			syncPod: syncPodOn(nodeOfSync, now, old),
		},
		"a rolling update: the old pod still runs on the node of the sync pod, the new one waits on another": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app: []corev1.Pod{
				appPodOn("app-old", nodeOfSync, corev1.PodRunning, now, time.Hour),
				appPodOn("app-new", otherNode, corev1.PodPending, now, settled),
			},
		},
		"the old pod is terminating on the node of the sync pod, and still holds the volume there": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app: []corev1.Pod{
				terminating(appPodOn("app-old", nodeOfSync, corev1.PodRunning, now, time.Hour), now),
				appPodOn("app-new", otherNode, corev1.PodPending, now, settled),
			},
		},
		"a finished pod on the node of the sync pod holds nothing": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app: []corev1.Pod{
				appPodOn("app-done", nodeOfSync, corev1.PodSucceeded, now, time.Hour),
				appPodOn("app-new", otherNode, corev1.PodPending, now, settled),
			},
			move: true, nodes: []string{otherNode},
		},
		"an evicted pod on the node of the sync pod holds nothing": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app: []corev1.Pod{
				appPodOn("app-evicted", nodeOfSync, corev1.PodFailed, now, time.Hour),
				appPodOn("app-new", otherNode, corev1.PodRunning, now, settled),
			},
			move: true, nodes: []string{otherNode},
		},
		"the only pod elsewhere has finished": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{appPodOn("app-done", otherNode, corev1.PodFailed, now, settled)},
		},
		"the only pod elsewhere is terminating": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{terminating(appPodOn("app-going", otherNode, corev1.PodRunning, now, settled), now)},
		},
		"the new pod has no node yet": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{appPodOn("app-new", "", corev1.PodPending, now, settled)},
		},
		"the new pod has been on its node for less than the settle time": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{appPodOn("app-new", otherNode, corev1.PodPending, now, followSettle-10*time.Second)},
			after:   10 * time.Second,
		},
		"the sync pod is younger than its least life": {
			syncPod: syncPodOn(nodeOfSync, now, followMinLife-20*time.Second),
			app:     []corev1.Pod{appPodOn("app-new", otherNode, corev1.PodPending, now, settled)},
			after:   20 * time.Second,
		},
		"pods of the application on two other nodes": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app: []corev1.Pod{
				appPodOn("app-1", thirdNode, corev1.PodRunning, now, settled),
				appPodOn("app-2", otherNode, corev1.PodRunning, now, settled),
				appPodOn("app-3", otherNode, corev1.PodRunning, now, settled),
			},
			move: true, nodes: []string{otherNode, thirdNode},
		},
		"a sync pod among the pods is not the application": {
			syncPod: syncPodOn(nodeOfSync, now, old),
			app:     []corev1.Pod{*syncPodOn(otherNode, now, old)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := decideFollow(tt.syncPod, tt.app, now)

			if got.move != tt.move || !reflect.DeepEqual(got.nodes, tt.nodes) || got.after != tt.after {
				t.Errorf("decideFollow() = %+v, want move %v to %v, after %v", got, tt.move, tt.nodes, tt.after)
			}
		})
	}
}

// The pod is deleted only when that changes where it runs: not while it is not on a node, ends, or is on a node that is
// not ready, where a delete cannot end it and only a person, or #121, may force one.
func TestOnlyARunningSyncPodOnAReadyNodeFollows(t *testing.T) {
	now := followNow(t)
	app := []corev1.Pod{appPodOn("app-new", otherNode, corev1.PodPending, now, followSettle+time.Second)}
	old := followMinLife + time.Minute
	for name, change := range map[string]func(*corev1.Pod){
		"not on a node": func(pod *corev1.Pod) {
			pod.Spec.NodeName = ""
			pod.Status.Phase = corev1.PodPending
		},
		"terminating": func(pod *corev1.Pod) {
			at := metav1.NewTime(now)
			pod.DeletionTimestamp = &at
		},
		"ended":     func(pod *corev1.Pod) { pod.Status.Phase = corev1.PodFailed },
		"succeeded": func(pod *corev1.Pod) { pod.Status.Phase = corev1.PodSucceeded },
		"on a node that is not ready": func(pod *corev1.Pod) {
			pod.Status.Conditions[0].Status = corev1.ConditionFalse
		},
		"without the affinity to the application": func(pod *corev1.Pod) { pod.Spec.Affinity = nil },
	} {
		t.Run(name, func(t *testing.T) {
			pod := syncPodOn(nodeOfSync, now, old)
			change(pod)

			if got := decideFollow(pod, app, now); got.move || got.after != 0 {
				t.Errorf("decideFollow() = %+v, want neither a move nor a look again", got)
			}
		})
	}
}

// A pod without a PodScheduled condition, as one that a person gave a nodeName, counts from its creation.
func TestAPodWithoutAScheduledConditionCountsFromItsCreation(t *testing.T) {
	now := followNow(t)
	pod := appPodOn("app-new", otherNode, corev1.PodPending, now, followSettle+time.Second)
	pod.Status.Conditions = nil

	if got := decideFollow(syncPodOn(nodeOfSync, now, followMinLife+time.Minute), []corev1.Pod{pod}, now); !got.move {
		t.Errorf("decideFollow() = %+v, want a move", got)
	}
	pod.CreationTimestamp = metav1.NewTime(now.Add(-time.Second))
	if got := decideFollow(syncPodOn(nodeOfSync, now, followMinLife+time.Minute), []corev1.Pod{pod}, now); got.move {
		t.Errorf("decideFollow() = %+v, want none for a pod made a second ago", got)
	}
}

// countingReader reads from the API server and counts the pods it is asked to get and to list.
type countingReader struct {
	client.Reader
	podGets, podLists int
	// staleSyncPod, when it is set, is what a get of the sync pod returns, as a read that the pod has since outrun.
	staleSyncPod *corev1.Pod
}

func (r *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if pod, ok := obj.(*corev1.Pod); ok {
		r.podGets++
		if r.staleSyncPod != nil {
			r.staleSyncPod.DeepCopyInto(pod)
			return nil
		}
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r *countingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*corev1.PodList); ok {
		r.podLists++
	}
	return r.Reader.List(ctx, list, opts...)
}

var _ = Describe("The sync pod following the application", func() {
	const name, namespace = "follower", "default"

	var (
		reader     *countingReader
		recorder   *events.FakeRecorder
		reconciler *TreebindReconciler
		claimName  string
		claimCount int
	)
	ctx := context.Background()
	key := types.NamespacedName{Name: name, Namespace: namespace}
	syncKey := types.NamespacedName{Name: name + "-sync", Namespace: namespace}
	podKey := types.NamespacedName{Name: name + "-sync-0", Namespace: namespace}
	// later is when the passes run: after the least life of a sync pod and the settle time of a pod of the application
	// that were made just before.
	later := func() time.Time { return time.Now().Add(followMinLife + time.Minute) }

	createClaim := func(accessMode corev1.PersistentVolumeAccessMode) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{accessMode},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		})).To(Succeed())
	}
	createTreebind := func(selector *metav1.LabelSelector) {
		GinkgoHelper()
		treebind := newTreebind(name)
		treebind.Spec.Target.ClaimName = claimName
		treebind.Spec.Placement.AppSelector = selector
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
	}
	reconcileOnce := func() reconcile.Result {
		GinkgoHelper()
		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	// setStatus gives a pod the phase, and a PodScheduled condition when it has a node, as the scheduler and the kubelet
	// would. envtest has neither.
	setStatus := func(pod *corev1.Pod, phase corev1.PodPhase, ready bool) {
		GinkgoHelper()
		pod.Status.Phase = phase
		if pod.Spec.NodeName != "" {
			pod.Status.Conditions = []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now(),
			}}
			if ready {
				pod.Status.Conditions = append(pod.Status.Conditions,
					corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue},
					corev1.PodCondition{Type: corev1.ContainersReady, Status: corev1.ConditionTrue})
			}
		}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
	}
	// runSyncPod makes the pod that the StatefulSet controller would make, on the node, running and ready, and the
	// StatefulSet report it ready. controlled gives it the StatefulSet as its controller, as that controller does.
	runSyncPod := func(node string, controlled bool) *corev1.Pod {
		GinkgoHelper()
		statefulSet := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, syncKey, statefulSet)).To(Succeed())
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: podKey.Name, Namespace: namespace, Labels: statefulSet.Spec.Template.Labels,
			},
			Spec: *statefulSet.Spec.Template.Spec.DeepCopy(),
		}
		pod.Spec.NodeName = node
		if controlled {
			Expect(controllerutil.SetControllerReference(statefulSet, pod, k8sClient.Scheme())).To(Succeed())
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		setStatus(pod, corev1.PodRunning, true)
		statefulSet.Status.Replicas, statefulSet.Status.ReadyReplicas = 1, 1
		statefulSet.Status.ObservedGeneration = statefulSet.Generation
		Expect(k8sClient.Status().Update(ctx, statefulSet)).To(Succeed())
		return pod
	}
	runAppPod := func(podName, node string, phase corev1.PodPhase) *corev1.Pod {
		GinkgoHelper()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: podName, Namespace: namespace, Labels: map[string]string{appLabelKey: appLabelValue},
			},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: appLabelKey, Image: appLabelValue}}},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		setStatus(pod, phase, phase == corev1.PodRunning)
		return pod
	}
	syncPod := func() *corev1.Pod {
		GinkgoHelper()
		pod := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, podKey, pod)).To(Succeed())
		return pod
	}
	recorded := func() []string {
		var got []string
		for {
			select {
			case event := <-recorder.Events:
				got = append(got, event)
			default:
				return got
			}
		}
	}

	BeforeEach(func() {
		claimCount++
		claimName = fmt.Sprintf("follow-data-%d", claimCount)
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		reader = &countingReader{Reader: k8sClient}
		recorder = events.NewFakeRecorder(10)
		reconciler = &TreebindReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: reader, AgentImage: testImage,
			StatusIssuer: testIssuer, StatusSubject: testSubject, StatusKeys: newTestPublisher(), Metrics: metrics,
			Recorder: recorder, now: later,
		}
	})

	AfterEach(func() {
		pods := &corev1.PodList{}
		Expect(k8sClient.List(ctx, pods, client.InNamespace(namespace))).To(Succeed())
		for i := range pods.Items {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &pods.Items[i], client.GracePeriodSeconds(0)))).To(Succeed())
		}
		sync := metav1.ObjectMeta{Name: syncKey.Name, Namespace: syncKey.Namespace}
		for _, object := range []client.Object{
			&treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}},
			&appsv1.StatefulSet{ObjectMeta: sync},
			&corev1.Service{ObjectMeta: sync},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name + "-sync-keys", Namespace: namespace}},
			&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claimName, Namespace: namespace}},
		} {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
		}
		Eventually(func() int {
			Expect(k8sClient.List(ctx, pods, client.InNamespace(namespace))).To(Succeed())
			return len(pods.Items)
		}).Should(BeZero())
	})

	It("deletes the sync pod, gently and by its UID, when the application moved to another node, and says so", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		running := runSyncPod(nodeOfSync, true)
		runAppPod("grafana-new", otherNode, corev1.PodPending)

		result := reconcileOnce()

		deleted := syncPod()
		Expect(deleted.UID).To(Equal(running.UID))
		Expect(deleted.DeletionTimestamp).NotTo(BeNil(), "the sync pod was not deleted")
		Expect(deleted.DeletionGracePeriodSeconds).To(HaveValue(BeNumerically(">", 0)), "a delete is never forced")
		Expect(recorded()).To(ConsistOf(And(
			HavePrefix("Normal "+ReasonSyncPodFollowsApplication+" "),
			ContainSubstring(podKey.Name), ContainSubstring(nodeOfSync), ContainSubstring(otherNode))))
		Expect(result.RequeueAfter).To(BeNumerically("<=", followRecheck*6/5))

		By("a pass while the pod ends deletes nothing more")
		reconcileOnce()
		Expect(recorded()).To(BeEmpty())
	})

	It("leaves a pod of the name of the sync pod that the StatefulSet does not control", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		runSyncPod(nodeOfSync, false)
		runAppPod("grafana-new", otherNode, corev1.PodPending)

		reconcileOnce()

		Expect(syncPod().DeletionTimestamp).To(BeNil(), "a pod that is not the StatefulSet's was deleted")
		Expect(recorded()).To(BeEmpty())
	})

	It("leaves the sync pod while a pod of the application still runs on its node, as in a rolling update", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		runSyncPod(nodeOfSync, true)
		runAppPod("grafana-old", nodeOfSync, corev1.PodRunning)
		runAppPod("grafana-new", otherNode, corev1.PodPending)

		result := reconcileOnce()

		Expect(syncPod().DeletionTimestamp).To(BeNil())
		Expect(recorded()).To(BeEmpty())
		Expect(result.RequeueAfter).To(BeNumerically("<=", followRecheck*6/5),
			"nothing watches the pods, so the pass has to be asked for again soon")
	})

	It("leaves the sync pod when no pod of the application has a node, or only a finished one", func() {
		createClaim(corev1.ReadWriteOncePod)
		createTreebind(appSelector())
		reconcileOnce()
		runSyncPod(nodeOfSync, true)
		runAppPod("grafana-waiting", "", corev1.PodPending)
		runAppPod("grafana-done", otherNode, corev1.PodSucceeded)

		reconcileOnce()

		Expect(syncPod().DeletionTimestamp).To(BeNil())
		Expect(recorded()).To(BeEmpty())
	})

	It("leaves a sync pod that is younger than its least life", func() {
		reconciler.now = time.Now
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		runSyncPod(nodeOfSync, true)
		runAppPod("grafana-new", otherNode, corev1.PodPending)

		result := reconcileOnce()

		Expect(syncPod().DeletionTimestamp).To(BeNil())
		Expect(reader.podLists).To(BeZero(), "the pods of the application are not listed before it is time")
		Expect(result.RequeueAfter).To(BeNumerically("<=", followMinLife))
	})

	It("never deletes a newer sync pod than the one it read", func() {
		createClaim(corev1.ReadWriteOnce)
		createTreebind(appSelector())
		reconcileOnce()
		stale := runSyncPod(nodeOfSync, true)
		Expect(k8sClient.Delete(ctx, stale, client.GracePeriodSeconds(0))).To(Succeed())
		Eventually(func() bool { return apierrors.IsNotFound(k8sClient.Get(ctx, podKey, &corev1.Pod{})) }).Should(BeTrue())
		newer := runSyncPod(otherNode, true)
		runAppPod("grafana-new", thirdNode, corev1.PodPending)
		reader.staleSyncPod = stale

		reconcileOnce()

		Expect(syncPod().UID).To(Equal(newer.UID))
		Expect(syncPod().DeletionTimestamp).To(BeNil(), "the newer pod was deleted by the read of the one before")
		Expect(recorded()).To(BeEmpty())
	})

	DescribeTable("reads no pod more than before for a Treebind that the affinity does not apply to",
		func(selector *metav1.LabelSelector, accessMode corev1.PersistentVolumeAccessMode) {
			createClaim(accessMode)
			createTreebind(selector)
			reconcileOnce()
			runSyncPod(nodeOfSync, true)
			runAppPod("grafana-new", otherNode, corev1.PodRunning)
			reader.podGets, reader.podLists = 0, 0

			result := reconcileOnce()

			Expect(reader.podGets).To(BeZero())
			Expect(reader.podLists).To(BeZero())
			Expect(syncPod().DeletionTimestamp).To(BeNil())
			Expect(result.RequeueAfter).To(BeNumerically(">", followRecheck*6/5))
		},
		Entry("without appSelector", nil, corev1.ReadWriteOnce),
		Entry("with appSelector on a claim that many nodes mount", appSelector(), corev1.ReadWriteMany),
	)
})

// events.k8s.io refuses a note of more than 1024 bytes, and the event would be lost: the nodes that the note names are
// cut short, with how many more there are.
func TestTheNoteOfTheEventFitsWhateverTheNodes(t *testing.T) {
	long := func(i int) string { return fmt.Sprintf("%03d-%s", i, strings.Repeat("n", 249)) }
	more := regexp.MustCompile(`and (\d+) more`)
	for name, nodes := range map[string][]string{
		"one node":           {otherNode},
		"a few short nodes":  {otherNode, thirdNode},
		"many long nodes":    {long(1), long(2), long(3), long(4), long(5)},
		"one very long node": {long(1)},
	} {
		t.Run(name, func(t *testing.T) {
			note := followNote(strings.Repeat("p", 63), strings.Repeat("s", 253), nodes)

			if len(note) > maxEventNote {
				t.Errorf("the note has %d bytes, more than %d", len(note), maxEventNote)
			}
			shown := 0
			for _, node := range nodes {
				if strings.Contains(note, node) {
					shown++
				}
			}
			if shown == 0 {
				t.Errorf("the note %q names none of the nodes", note)
			}
			rest := 0
			if match := more.FindStringSubmatch(note); match != nil {
				rest, _ = strconv.Atoi(match[1])
			}
			if shown+rest != len(nodes) {
				t.Errorf("the note names %d nodes and %d more, of %d: %q", shown, rest, len(nodes), note)
			}
		})
	}
}
