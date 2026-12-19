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
	"errors"
	"slices"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/statusclient"
)

// podAgents plays the sidecars of some pods: it answers a poll of an address with what a test says of it, and keeps the
// targets in the order it was asked.
type podAgents struct {
	reports map[string]*status.Report
	errs    map[string]error
	asked   []statusclient.Target
}

func (a *podAgents) Fetch(ctx context.Context, target statusclient.Target) (*status.Report, error) {
	a.asked = append(a.asked, target)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.errs[target.PodIP]; err != nil {
		return nil, err
	}
	return a.reports[target.PodIP], nil
}

func (a *podAgents) askedIPs() []string {
	ips := make([]string, 0, len(a.asked))
	for _, target := range a.asked {
		ips = append(ips, target.PodIP)
	}
	return ips
}

func runningPod(name, ip string) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.PodStatus{PodIP: ip}}
}

// reportOf is the report of a sidecar that holds the writer lock, or waits for it.
func reportOf(holds bool, message string) *status.Report {
	lock := status.Check{Name: checkLock, Outcome: string(preflight.Skipped), Message: "waiting: another agent holds the lock"}
	if holds {
		lock.Outcome = string(preflight.Passed)
		lock.Message = "this agent holds the writer lock"
	}
	return &status.Report{
		Version: status.Version, Treebind: status.Treebind{Namespace: testNamespace, Name: testTreebindName},
		Checks: []status.Check{lock, {Name: checkPull, Outcome: string(preflight.Passed), Message: message}},
	}
}

// nothingAnswered is the message of a poll that got no answer.
const nothingAnswered = "nothing answered"

var sidecarTarget = statusclient.Target{Namespace: testNamespace, Name: testTreebindName, Audience: "treebind.example.org/apps/grafana"}

func TestThePollTakesTheReportOfTheSidecarThatHoldsTheLock(t *testing.T) {
	agents := &podAgents{reports: map[string]*status.Report{
		testFirstPodIP: reportOf(false, "waits"), testSecondPodIP: reportOf(true, "holds"), "10.0.0.3": reportOf(false, "waits too"),
	}}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP), runningPod("app-c", "10.0.0.3")}

	report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if err != nil || report == nil || report.Checks[1].Message != "holds" || pod != "app-b" {
		t.Fatalf("fetchSidecars = %+v from %q, %v, want the report of app-b that holds the lock", report, pod, err)
	}
	if got := agents.askedIPs(); !slices.Equal(got, []string{testFirstPodIP, testSecondPodIP}) {
		t.Errorf("asked %v, want the pods in the order of their names, and no more once the holder had answered", got)
	}
}

func TestEachSidecarIsCalledAtItsPodOnThePortOfTheSidecarWithTheTokenOfTheTreebind(t *testing.T) {
	agents := &podAgents{reports: map[string]*status.Report{testFirstPodIP: reportOf(true, "")}}

	if _, _, err := fetchSidecars(t.Context(), agents, sidecarTarget, []corev1.Pod{runningPod(testAppPod, testFirstPodIP)}); err != nil {
		t.Fatal(err)
	}

	want := sidecarTarget
	want.PodIP, want.Port = testFirstPodIP, sidecarStatusPort
	if len(agents.asked) != 1 || agents.asked[0] != want {
		t.Errorf("asked %+v, want %+v", agents.asked, want)
	}
}

func TestWhenNoSidecarHoldsTheLockAndAllAnswerTheFirstReportByNameIsTheTreebinds(t *testing.T) {
	agents := &podAgents{reports: map[string]*status.Report{testFirstPodIP: reportOf(false, "first"), testSecondPodIP: reportOf(false, "second")}}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP)}

	report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if err != nil || report.Checks[1].Message != "first" || pod != testAppPod {
		t.Errorf("fetchSidecars = %+v from %q, %v, want the report of app-a", report, pod, err)
	}
	if len(agents.asked) != 2 {
		t.Errorf("asked %d pods, want both: one of them may hold the lock", len(agents.asked))
	}
}

// The pod that does not answer may be the one that holds the lock, and the ones that wait say nothing of its sync: their report
// would be taken for the Treebind's and hide the failure. The poll fails, and AgentUnreachable counts it.
func TestAWaitingSidecarsReportIsNotTakenWhenAnotherDoesNotAnswer(t *testing.T) {
	failure := &statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: nothingAnswered}
	agents := &podAgents{
		reports: map[string]*status.Report{testSecondPodIP: reportOf(false, "waits")},
		errs:    map[string]error{testFirstPodIP: failure},
	}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP)}

	report, _, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if report != nil || !errors.Is(err, failure) {
		t.Errorf("fetchSidecars = %+v, %v, want the failure of the pod that did not answer", report, err)
	}
}

func TestASidecarThatDoesNotAnswerDoesNotHideTheOneThatHoldsTheLock(t *testing.T) {
	agents := &podAgents{
		reports: map[string]*status.Report{testSecondPodIP: reportOf(true, "holds")},
		errs:    map[string]error{testFirstPodIP: &statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: nothingAnswered}},
	}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP)}

	report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if err != nil || report == nil || pod != "app-b" {
		t.Errorf("fetchSidecars = %+v from %q, %v, want the report of app-b", report, pod, err)
	}
}

// With no report to read, the poll fails as the poll of a sync pod does, with the first failure, so that the condition
// says what went wrong with one pod and not that nothing did.
func TestWhenNoSidecarAnswersThePollFailsWithTheFirstFailure(t *testing.T) {
	first := &statusclient.Error{Kind: statusclient.KindTokenRefused, Message: "refused"}
	agents := &podAgents{errs: map[string]error{
		testFirstPodIP: first, testSecondPodIP: &statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: nothingAnswered},
	}}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP)}

	report, _, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if report != nil || !errors.Is(err, first) {
		t.Errorf("fetchSidecars = %+v, %v, want the first failure", report, err)
	}
}

func TestWithNoSidecarRunningThePollSaysThatNoPodRunsIt(t *testing.T) {
	_, _, err := fetchSidecars(t.Context(), &podAgents{}, sidecarTarget, nil)

	var failure *statusclient.Error
	if !errors.As(err, &failure) || failure.Kind != statusclient.KindNotRunning {
		t.Errorf("error = %v, want a failure of the kind %s, which AgentUnreachable does not count", err, statusclient.KindNotRunning)
	}
}

func TestAPollThatIsCancelledSaysSo(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	agents := &podAgents{reports: map[string]*status.Report{testFirstPodIP: reportOf(true, "")}}

	_, _, err := fetchSidecars(ctx, agents, sidecarTarget, []corev1.Pod{runningPod(testAppPod, testFirstPodIP)})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation, which says nothing of the agent", err)
	}
}

var _ = Describe("The status poller of a Treebind that runs its agent in the pods of the application", func() {
	const (
		name      = "poll-sidecar"
		namespace = "default"
	)
	ctx := context.Background()
	key := types.NamespacedName{Name: name, Namespace: namespace}
	var poller *StatusPollerReconciler
	var agents *podAgents

	BeforeEach(func() {
		agents = &podAgents{reports: map[string]*status.Report{testPodIP: reportOf(true, "holds")}}
		agents.reports[testPodIP].Treebind = status.Treebind{Namespace: namespace, Name: name}
		metrics, err := NewMetrics(prometheus.NewRegistry())
		Expect(err).NotTo(HaveOccurred())
		poller = &StatusPollerReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, Agents: agents, StatusKeys: newTestPublisher(),
			now: time.Now, AgentImage: testImage, StatusIssuer: testIssuer, StatusSubject: testSubject,
			Recorder: &capturedEvents{}, Metrics: metrics,
		}
		treebind := newTreebind(name)
		treebind.Spec.Placement.Mode = treebindv1alpha1.PlacementModeSidecar
		Expect(k8sClient.Create(ctx, treebind)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, treebind)).To(Succeed())
		treebind.Status.ObservedGeneration = treebind.Generation
		Expect(k8sClient.Status().Update(ctx, treebind)).To(Succeed())
	})

	AfterEach(func() {
		pods := &corev1.PodList{}
		Expect(k8sClient.List(ctx, pods, client.InNamespace(namespace))).To(Succeed())
		for i := range pods.Items {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &pods.Items[i], client.GracePeriodSeconds(0)))).To(Succeed())
		}
		for _, object := range []client.Object{
			&treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name + "-sync-keys", Namespace: namespace}},
		} {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, object))).To(Succeed())
		}
	})

	poll := func() {
		GinkgoHelper()
		_, err := poller.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}
	unreachable := func() *metav1.Condition {
		GinkgoHelper()
		got := &treebindv1alpha1.Treebind{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		return meta.FindStatusCondition(got.Status.Conditions, treebindv1alpha1.ConditionAgentUnreachable)
	}

	It("says that the pod does not run yet while no pod has the label, and polls nothing", func() {
		poll()

		Expect(agents.asked).To(BeEmpty())
		Expect(unreachable().Status).To(Equal(metav1.ConditionUnknown))
		Expect(unreachable().Reason).To(Equal(treebindv1alpha1.ReasonAgentNotRunning))
		Expect(unreachable().Message).To(ContainSubstring("sync container"))
	})

	It("reads the report of the sidecar of a pod that has the label, at the address of the pod", func() {
		always := corev1.ContainerRestartPolicyAlways
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: testAppPod, Namespace: namespace, Labels: map[string]string{sidecarLabel(): name}},
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{{Name: sidecarContainerName, Image: testImage, RestartPolicy: &always}},
				Containers:     []corev1.Container{{Name: "workload", Image: "example.com/workload:v1"}},
			},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		pod.Status.Phase, pod.Status.PodIP = corev1.PodRunning, testPodIP
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: sidecarContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}
		Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
		poll()

		Expect(agents.asked).To(HaveLen(1))
		Expect(agents.asked[0].PodIP).To(Equal(testPodIP))
		Expect(agents.asked[0].Port).To(Equal(sidecarStatusPort))
		Expect(unreachable().Status).To(Equal(metav1.ConditionFalse))
	})
})
