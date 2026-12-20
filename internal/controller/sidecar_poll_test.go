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
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

	mu    sync.Mutex
	asked []statusclient.Target
}

func (a *podAgents) Fetch(ctx context.Context, target statusclient.Target) (*status.Report, error) {
	a.mu.Lock()
	a.asked = append(a.asked, target)
	a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.errs[target.PodIP]; err != nil {
		return nil, err
	}
	return a.reports[target.PodIP], nil
}

// targets are the targets that were asked so far.
func (a *podAgents) targets() []statusclient.Target {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked)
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
}

func TestEachSidecarIsCalledAtItsPodOnThePortOfTheSidecarWithTheTokenOfTheTreebind(t *testing.T) {
	agents := &podAgents{reports: map[string]*status.Report{testFirstPodIP: reportOf(true, "")}}

	if _, _, err := fetchSidecars(t.Context(), agents, sidecarTarget, []corev1.Pod{runningPod(testAppPod, testFirstPodIP)}); err != nil {
		t.Fatal(err)
	}

	want := sidecarTarget
	want.PodIP, want.Port = testFirstPodIP, sidecarStatusPort
	if asked := agents.targets(); len(asked) != 1 || asked[0] != want {
		t.Errorf("asked %+v, want %+v", asked, want)
	}
}

func TestWhenNoSidecarHoldsTheLockAndAllAnswerTheFirstReportByNameIsTheTreebinds(t *testing.T) {
	agents := &podAgents{reports: map[string]*status.Report{testFirstPodIP: reportOf(false, "first"), testSecondPodIP: reportOf(false, "second")}}
	pods := []corev1.Pod{runningPod(testAppPod, testFirstPodIP), runningPod("app-b", testSecondPodIP)}

	report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

	if err != nil || report.Checks[1].Message != "first" || pod != testAppPod {
		t.Errorf("fetchSidecars = %+v from %q, %v, want the report of app-a", report, pod, err)
	}
	if asked := agents.targets(); len(asked) != 2 {
		t.Errorf("asked %d pods, want both: one of them may hold the lock", len(asked))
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

// timedAgents plays the sidecars of many pods, each answering as the test says: at once, never, or after a time. It counts the calls
// and the most that were running at the same time.
type timedAgents struct {
	answer func(ctx context.Context, ip string) (*status.Report, error)

	mu                       sync.Mutex
	asked, running, mostRuns int
}

func (a *timedAgents) Fetch(ctx context.Context, target statusclient.Target) (*status.Report, error) {
	a.mu.Lock()
	a.asked++
	a.running++
	a.mostRuns = max(a.mostRuns, a.running)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.running--
		a.mu.Unlock()
	}()
	return a.answer(ctx, target.PodIP)
}

// counts says how many calls were made and the most that ran at once, as far as the calls that are still running have got.
func (a *timedAgents) counts() (asked, mostRuns int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked, a.mostRuns
}

// manyPods are n pods whose names sort in the order that they are made in, and whose addresses differ.
func manyPods(n int) []corev1.Pod {
	pods := make([]corev1.Pod, n)
	for i := range pods {
		pods[i] = runningPod(fmt.Sprintf("app-%03d", i), fmt.Sprintf("10.1.%d.%d", i/250, i%250+1))
	}
	return pods
}

func podIP(pods []corev1.Pod, i int) string { return pods[i].Status.PodIP }

// never is a pod that does not answer: the call ends when whoever made it gives up.
func never(ctx context.Context) (*status.Report, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A pod that has the label and a container named as the sidecar never answers. Whatever their number, the poll of the Treebind is
// over within its budget, and says that pods did not answer, which AgentUnreachable counts, and not that the poll was cancelled.
func TestPodsThatNeverAnswerKeepThePollNoLongerThanItsBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents := &timedAgents{answer: func(ctx context.Context, _ string) (*status.Report, error) { return never(ctx) }}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()

		start := time.Now()
		report, _, err := fetchSidecars(ctx, agents, sidecarTarget, manyPods(200))
		elapsed := time.Since(start)

		var failure *statusclient.Error
		if report != nil || !errors.As(err, &failure) || failure.Kind != statusclient.KindConnectionFailed {
			t.Errorf("fetchSidecars = %+v, %v, want a failure of the kind %s", report, err, statusclient.KindConnectionFailed)
		}
		if elapsed > sidecarPollBudget {
			t.Errorf("the poll took %v, want no more than %v", elapsed, sidecarPollBudget)
		}
		if asked, _ := agents.counts(); asked > sidecarPollWindow {
			t.Errorf("%d pods were asked while none answered, want no more than the window of %d", asked, sidecarPollWindow)
		}
	})
}

// A pod that does not answer does not hold up the one that holds the lock, wherever in the order of the names it is.
func TestTheHolderIsFoundAtOnceAmongPodsThatDoNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(30)
		silent := map[string]bool{podIP(pods, 0): true, podIP(pods, 1): true, podIP(pods, 2): true}
		agents := &timedAgents{answer: func(ctx context.Context, ip string) (*status.Report, error) {
			if silent[ip] {
				return never(ctx)
			}
			return reportOf(ip == podIP(pods, 20), "answer"), nil
		}}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()

		start := time.Now()
		report, pod, err := fetchSidecars(ctx, agents, sidecarTarget, pods)

		if err != nil || report == nil || pod != pods[20].Name {
			t.Fatalf("fetchSidecars = %+v from %q, %v, want the report of %s", report, pod, err, pods[20].Name)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Errorf("the poll took %v, want no wait for the pods that do not answer once the holder has", elapsed)
		}
	})
}

// A pod beyond the window is asked as soon as a call ends, so that pods that do not answer cost the holder one round of Timeout and
// not their number of them.
func TestAHolderBeyondTheWindowIsAskedWhenTheCallsThatFilledItEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(sidecarPollWindow + 4)
		holder := len(pods) - 1
		agents := &timedAgents{answer: func(ctx context.Context, ip string) (*status.Report, error) {
			if ip == podIP(pods, holder) {
				return reportOf(true, "holds"), nil
			}
			select {
			case <-time.After(statusclient.Timeout):
				return nil, &statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: nothingAnswered}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}

		start := time.Now()
		report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

		if err != nil || report == nil || pod != pods[holder].Name {
			t.Fatalf("fetchSidecars = %+v from %q, %v, want the report of %s", report, pod, err, pods[holder].Name)
		}
		if elapsed := time.Since(start); elapsed != statusclient.Timeout {
			t.Errorf("the poll took %v, want one call that does not answer: %v", elapsed, statusclient.Timeout)
		}
	})
}

// Many pods that answer are all read, and the holder is found wherever it is: an application with many replicas is no reason
// for a poll that misses it.
func TestAHolderAmongManyPodsThatAnswerIsFoundWhereverItIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(300)
		agents := &timedAgents{answer: func(ctx context.Context, ip string) (*status.Report, error) {
			select {
			case <-time.After(10 * time.Millisecond):
				return reportOf(ip == podIP(pods, 270), "answer"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}

		report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

		if err != nil || report == nil || pod != pods[270].Name {
			t.Errorf("fetchSidecars = %+v from %q, %v, want the report of %s", report, pod, err, pods[270].Name)
		}
		if _, mostRuns := agents.counts(); mostRuns > sidecarPollWindow || mostRuns < 2 {
			t.Errorf("%d calls ran at the same time, want more than one and no more than the window of %d", mostRuns, sidecarPollWindow)
		}
	})
}

// With no holder, the report is the first by name and the failure the first by name, as when the pods were asked one by one, and
// what comes first in the order of the names is not what answers first.
func TestWithNoHolderTheReportAndTheFailureAreTheFirstByNameNotTheFirstToAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(4)
		slow := &statusclient.Error{Kind: statusclient.KindTokenRefused, Message: "refused"}
		agents := &timedAgents{answer: func(ctx context.Context, ip string) (*status.Report, error) {
			switch ip {
			case podIP(pods, 0):
				time.Sleep(3 * time.Second)
				return nil, slow
			case podIP(pods, 1):
				return nil, &statusclient.Error{Kind: statusclient.KindConnectionFailed, Message: nothingAnswered}
			}
			return reportOf(false, "waits"), nil
		}}

		_, _, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

		if !errors.Is(err, slow) {
			t.Errorf("error = %v, want the failure of the first pod by name, which answered last", err)
		}
	})
}

// With no holder, the report is the one of the first pod by name, which is what a Treebind that is asked pod by pod says, and not the
// one that came first.
func TestWithNoHolderTheReportOfTheFirstPodByNameIsTakenAndNotTheFirstToAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(3)
		agents := &timedAgents{answer: func(_ context.Context, ip string) (*status.Report, error) {
			if ip == podIP(pods, 0) {
				time.Sleep(3 * time.Second)
				return reportOf(false, "first by name"), nil
			}
			return reportOf(false, "answered at once"), nil
		}}

		report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

		if err != nil || report == nil || pod != pods[0].Name || report.Checks[1].Message != "first by name" {
			t.Errorf("fetchSidecars = %+v from %q, %v, want the report of %s, which answered last", report, pod, err, pods[0].Name)
		}
	})
}

// A pod answers with what a person who may create pods of the namespace chooses, and what parses it may have a fault. The call runs
// in a goroutine that nothing recovers, so that a panic of it is the failure of that pod and not the end of the operator.
func TestAPodThatMakesTheCallPanicIsAFailureOfThePodAndHidesNoHolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pods := manyPods(3)
		agents := &timedAgents{answer: func(_ context.Context, ip string) (*status.Report, error) {
			if ip == podIP(pods, 0) {
				panic("a report that cannot be read")
			}
			return reportOf(ip == podIP(pods, 2), "answer"), nil
		}}

		report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)
		if err != nil || report == nil || pod != pods[2].Name {
			t.Errorf("fetchSidecars = %+v from %q, %v, want the report of %s", report, pod, err, pods[2].Name)
		}

		none := &timedAgents{answer: func(_ context.Context, ip string) (*status.Report, error) {
			if ip == podIP(pods, 0) {
				panic("a report that cannot be read")
			}
			return reportOf(false, "waits"), nil
		}}
		_, _, err = fetchSidecars(t.Context(), none, sidecarTarget, pods)
		if err == nil || !strings.Contains(err.Error(), "panicked") {
			t.Errorf("error = %v, want the failure of the pod that panicked, as it may be the holder", err)
		}
	})
}

// Calls that end at the moment that the budget does, with the answer of a holder or with the end of the poll, say what the pods said or
// that they did not answer, and never what ended the poll, which the status poller takes for no fact of the agent and writes nothing for.
func TestCallsThatEndWhenTheBudgetEndsGiveTheHolderOrAFailureOfThePods(t *testing.T) {
	for range 50 {
		synctest.Test(t, func(t *testing.T) {
			pods := manyPods(sidecarPollWindow + 2)
			agents := &timedAgents{answer: func(ctx context.Context, ip string) (*status.Report, error) {
				switch ip {
				case podIP(pods, 3):
					time.Sleep(sidecarPollBudget)
					return reportOf(true, "holds"), nil
				case podIP(pods, 4):
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return never(ctx)
			}}

			report, pod, err := fetchSidecars(t.Context(), agents, sidecarTarget, pods)

			var failure *statusclient.Error
			switch {
			case err == nil:
				if report == nil || pod != pods[3].Name {
					t.Errorf("fetchSidecars = %+v from %q, want the holder when it answers", report, pod)
				}
			case !errors.As(err, &failure) || failure.Kind != statusclient.KindConnectionFailed:
				t.Errorf("error = %v, want the holder or a failure of the kind %s", err, statusclient.KindConnectionFailed)
			}
		})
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

		Expect(agents.targets()).To(BeEmpty())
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

		Expect(agents.targets()).To(HaveLen(1))
		Expect(agents.targets()[0].PodIP).To(Equal(testPodIP))
		Expect(agents.targets()[0].Port).To(Equal(sidecarStatusPort))
		Expect(unreachable().Status).To(Equal(metav1.ConditionFalse))
	})
})
