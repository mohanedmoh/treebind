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

package webhookreceiver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const (
	testNamespace = "apps"
	testName      = "grafana"
	testPath      = PathPrefix + testNamespace + "/" + testName
	testBody      = `{"ref":"refs/heads/main"}`
	testSignature = "sha256=ab"

	eventPush             = "push"
	headerGitHubEvent     = "X-Github-Event"
	headerGitHubSignature = "X-Hub-Signature-256"
	headerGitLabEvent     = "X-Gitlab-Event"
)

// aTreebind is a Treebind that takes the webhook of the provider, or none when the provider is empty.
func aTreebind(name string, provider treebindv1alpha1.WebhookProvider) *treebindv1alpha1.Treebind {
	treebind := &treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}}
	if provider != "" {
		treebind.Spec.Repository.Webhook = &treebindv1alpha1.WebhookSpec{
			Provider:  provider,
			SecretRef: treebindv1alpha1.KeySelector{Name: "webhook", Key: "secret"},
		}
	}
	return treebind
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := treebindv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// forwarding is a Forwarder that records what it was given and answers as the test says.
type forwarding struct {
	mu      sync.Mutex
	answer  Answer
	calls   []forwardedCall
	entered chan struct{}
	release chan struct{}
}

type forwardedCall struct {
	namespace, name string
	delivery        status.Delivery
}

func (f *forwarding) Forward(_ context.Context, treebind *treebindv1alpha1.Treebind, delivery status.Delivery) Answer {
	f.mu.Lock()
	f.calls = append(f.calls, forwardedCall{treebind.Namespace, treebind.Name, delivery})
	answer, entered, release := f.answer, f.entered, f.release
	f.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if release != nil {
		<-release
	}
	return answer
}

func (f *forwarding) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// theTest is a receiver with a clock that the test moves, the Treebinds that exist, a forwarder, and the results that were recorded.
type theTest struct {
	receiver *Receiver
	forward  *forwarding
	mu       sync.Mutex
	now      time.Time
	results  []string
}

func (s *theTest) clock() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func (s *theTest) advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
}

func (s *theTest) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.results...)
}

func newTest(t *testing.T, treebinds ...*treebindv1alpha1.Treebind) *theTest {
	t.Helper()
	scheme := newScheme(t)
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for _, treebind := range treebinds {
		builder = builder.WithObjects(treebind)
	}
	s := &theTest{now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), forward: &forwarding{answer: Answer{Status: http.StatusAccepted}}}
	s.receiver = &Receiver{
		Reader:    builder.Build(),
		Forwarder: s.forward,
		Now:       s.clock,
		Record: func(result string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.results = append(s.results, result)
		},
	}
	return s
}

// githubDelivery is a delivery as GitHub sends it, to the path.
func githubDelivery(path, event string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(testBody))
	r.Header.Set("X-Hub-Signature-256", testSignature)
	r.Header.Set("X-GitHub-Event", event)
	return r
}

func (s *theTest) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.receiver.ServeHTTP(w, r)
	return w
}

func TestADeliveryOfATreebindThatTakesAWebhookIsForwardedAsItCameAndTheAnswerIsGivenBack(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	r := githubDelivery(testPath, "push")
	r.Header.Set("Authorization", "Bearer whatever")
	r.Header.Set("User-Agent", "GitHub-Hookshot/1")
	r.Header.Set("X-GitHub-Delivery", "72d3162e")

	w := s.serve(r)

	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202", w.Code)
	}
	if s.forward.count() != 1 {
		t.Fatalf("%d deliveries were forwarded, want one", s.forward.count())
	}
	got := s.forward.calls[0]
	if got.namespace != testNamespace || got.name != testName || string(got.delivery.Body) != testBody {
		t.Errorf("forwarded %+v, want the delivery of %s/%s with its body as it came", got, testNamespace, testName)
	}
	// Only what the agent reads goes: the signature and the event. What else the Git host sent, and anything that a caller adds to
	// try the agent, does not.
	if len(got.delivery.Header) != 2 || got.delivery.Header.Get("X-Hub-Signature-256") != testSignature || got.delivery.Header.Get("X-GitHub-Event") != "push" {
		t.Errorf("forwarded headers %v, want the signature and the event, and nothing else", got.delivery.Header)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
	}
}

// What the agents answered is what the Git host is told, and the result is counted by it.
func TestTheAnswerOfTheAgentIsGivenBackAndCounted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		answer     Answer
		wantResult string
	}{
		{"a push", Answer{Status: http.StatusAccepted}, ResultAccepted},
		{"a ping", Answer{Status: http.StatusOK}, ResultAccepted},
		{"an event that starts nothing", Answer{Status: http.StatusNoContent}, ResultIgnored},
		{"a signature that is not right", Answer{Status: http.StatusUnauthorized}, ResultRefused},
		{"a body that is too large", Answer{Status: http.StatusRequestEntityTooLarge}, ResultRefused},
		{"an agent that does not sync", Answer{Status: http.StatusServiceUnavailable, RetryAfter: "30"}, ResultFailed},
		{"an agent that could not be called", Answer{Status: http.StatusBadGateway}, ResultFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
			s.forward.answer = tc.answer

			w := s.serve(githubDelivery(testPath, "push"))

			if w.Code != tc.answer.Status || w.Header().Get("Retry-After") != tc.answer.RetryAfter {
				t.Errorf("status %d with Retry-After %q, want %d with %q", w.Code, w.Header().Get("Retry-After"), tc.answer.Status, tc.answer.RetryAfter)
			}
			if got := s.recorded(); len(got) != 1 || got[0] != tc.wantResult {
				t.Errorf("results = %v, want [%s]", got, tc.wantResult)
			}
		})
	}
}

// A Treebind that does not exist and one that takes no webhook are answered alike, so that the receiver does not tell a caller which
// Treebinds there are.
func TestATreebindThatDoesNotExistAndOneThatTakesNoWebhookAreAnsweredAlike(t *testing.T) {
	s := newTest(t, aTreebind("plain", ""), aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))

	missing := s.serve(githubDelivery(PathPrefix+testNamespace+"/missing", "push"))
	plain := s.serve(githubDelivery(PathPrefix+testNamespace+"/plain", "push"))
	elsewhere := s.serve(githubDelivery(PathPrefix+"other/"+testName, "push"))

	for name, w := range map[string]*httptest.ResponseRecorder{"missing": missing, "plain": plain, "elsewhere": elsewhere} {
		if w.Code != http.StatusNotFound || w.Body.String() != missing.Body.String() || w.Header().Get("Retry-After") != "" {
			t.Errorf("%s: %d %q, want the same 404 as for a Treebind that does not exist", name, w.Code, w.Body.String())
		}
	}
	if s.forward.count() != 0 {
		t.Errorf("%d deliveries were forwarded, want none", s.forward.count())
	}
	if got := s.recorded(); len(got) != 3 || got[0] != ResultUnknown || got[1] != ResultUnknown || got[2] != ResultUnknown {
		t.Errorf("results = %v, want three of %s", got, ResultUnknown)
	}
}

func TestAPathThatIsNotOfATreebindIsNotFound(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	for _, path := range []string{
		"/", "/v1/webhooks", "/v1/webhooks/", "/v1/webhooks/apps", "/v1/webhooks/apps/", "/v1/webhooks/apps/grafana/", "/v1/webhooks/apps/grafana/x",
		"/v1/webhooks//grafana", "/v1/webhooks/Apps/grafana", "/v1/webhooks/apps/Grafana", "/v1/webhooks/apps/gra%2Ffana", "/v1/webhooks/apps/..",
		"/v1/webhook/apps/grafana", "/v2/webhooks/apps/grafana", "/metrics", "/v1/webhooks/" + strings.Repeat("a", 64) + "/grafana",
		"/v1/webhooks/apps/" + strings.Repeat("a", 254),
	} {
		w := s.serve(githubDelivery(path, "push"))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}
	if s.forward.count() != 0 || len(s.receiver.buckets) != 0 {
		t.Errorf("%d deliveries were forwarded and %d buckets made, want none: a path that names no Treebind costs nothing", s.forward.count(), len(s.receiver.buckets))
	}
}

func TestOnlyAPostIsADelivery(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		r := githubDelivery(testPath, "push")
		r.Method = method

		w := s.serve(r)

		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
			t.Errorf("%s: status %d with Allow %q, want 405 and POST", method, w.Code, w.Header().Get("Allow"))
		}
	}
	if s.forward.count() != 0 {
		t.Errorf("%d deliveries were forwarded, want none", s.forward.count())
	}
}

// The event is the one that the provider of the Treebind names, in the header that it names it in.
func TestOnlyThePushAndThePingOfTheProviderAreForwarded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider treebindv1alpha1.WebhookProvider
		header   http.Header
		want     int
	}{
		{"GitHub push", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}, headerGitHubEvent: {eventPush}}, http.StatusAccepted},
		{"GitHub ping", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}, headerGitHubEvent: {"ping"}}, http.StatusAccepted},
		{"GitHub issues", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}, headerGitHubEvent: {"issues"}}, http.StatusNoContent},
		{"GitHub no event", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}}, http.StatusNoContent},
		{"GitHub two events", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}, headerGitHubEvent: {eventPush, eventPush}}, http.StatusNoContent},
		{"GitHub with the event of GitLab", treebindv1alpha1.WebhookProviderGitHub, http.Header{headerGitHubSignature: {"x"}, headerGitLabEvent: {"Push Hook"}}, http.StatusNoContent},
		{"Gitea push", treebindv1alpha1.WebhookProviderGitea, http.Header{"X-Gitea-Signature": {"x"}, "X-Gitea-Event": {eventPush}}, http.StatusAccepted},
		{"Gitea ping", treebindv1alpha1.WebhookProviderGitea, http.Header{"X-Gitea-Signature": {"x"}, "X-Gitea-Event": {"ping"}}, http.StatusNoContent},
		{"GitLab push", treebindv1alpha1.WebhookProviderGitLab, http.Header{"X-Gitlab-Token": {"x"}, headerGitLabEvent: {"Push Hook"}}, http.StatusAccepted},
		{"GitLab tag push", treebindv1alpha1.WebhookProviderGitLab, http.Header{"X-Gitlab-Token": {"x"}, headerGitLabEvent: {"Tag Push Hook"}}, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTest(t, aTreebind(testName, tc.provider))
			r := httptest.NewRequest(http.MethodPost, testPath, strings.NewReader(testBody))
			r.Header = tc.header

			w := s.serve(r)

			if w.Code != tc.want {
				t.Errorf("status %d, want %d", w.Code, tc.want)
			}
			if forwarded := s.forward.count(); (tc.want == http.StatusAccepted) != (forwarded == 1) {
				t.Errorf("%d deliveries were forwarded for the answer %d", forwarded, tc.want)
			}
			if tc.want == http.StatusNoContent && len(s.receiver.buckets) != 0 {
				t.Error("an event that starts nothing spent a bucket")
			}
		})
	}
}

// A delivery with no signature is refused here, with what the agent would have said, and does not cost it a call.
func TestADeliveryWithNoSignatureIsRefusedAndNotForwarded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header http.Header
	}{
		{"none", http.Header{headerGitHubEvent: {eventPush}}},
		{"empty", http.Header{headerGitHubSignature: {""}, headerGitHubEvent: {eventPush}}},
		{"two", http.Header{headerGitHubSignature: {"a", "b"}, headerGitHubEvent: {eventPush}}},
		{"none, and an event that starts nothing", http.Header{headerGitHubEvent: {"issues"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
			r := httptest.NewRequest(http.MethodPost, testPath, strings.NewReader(testBody))
			r.Header = tc.header

			w := s.serve(r)

			if w.Code != http.StatusUnauthorized || s.forward.count() != 0 || len(s.receiver.buckets) != 0 {
				t.Errorf("status %d, %d forwarded, %d buckets, want 401 and nothing spent", w.Code, s.forward.count(), len(s.receiver.buckets))
			}
			if got := s.recorded(); len(got) != 1 || got[0] != ResultRefused {
				t.Errorf("results = %v, want [%s]", got, ResultRefused)
			}
		})
	}
}

func TestABodyBeyondTheLimitIsRefusedAndNotForwarded(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))

	t.Run("by its length", func(t *testing.T) {
		r := githubDelivery(testPath, "push")
		r.Body = io.NopCloser(bytes.NewReader(make([]byte, MaxBodyBytes+1)))
		r.ContentLength = MaxBodyBytes + 1

		if w := s.serve(r); w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status %d, want 413", w.Code)
		}
	})
	t.Run("by what it holds, with no length said", func(t *testing.T) {
		r := githubDelivery(testPath, "push")
		r.Body = io.NopCloser(bytes.NewReader(make([]byte, MaxBodyBytes+1)))
		r.ContentLength = -1

		if w := s.serve(r); w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("status %d, want 413", w.Code)
		}
	})
	if s.forward.count() != 0 {
		t.Errorf("%d deliveries were forwarded, want none", s.forward.count())
	}

	t.Run("a body of the limit is taken", func(t *testing.T) {
		r := githubDelivery(testPath, "push")
		r.Body = io.NopCloser(bytes.NewReader(make([]byte, MaxBodyBytes)))
		r.ContentLength = MaxBodyBytes

		if w := s.serve(r); w.Code != http.StatusAccepted || len(s.forward.calls[0].delivery.Body) != MaxBodyBytes {
			t.Errorf("status %d, want 202 with the whole body", w.Code)
		}
	})
}

// A Treebind is given a delivery in 10 seconds, with a burst of three, and the Git host is told when to come back. The others are not
// held by it.
func TestATreebindIsGivenThreeDeliveriesAndThenOneInTenSeconds(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub), aTreebind("other", treebindv1alpha1.WebhookProviderGitHub))

	for i := range 3 {
		if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusAccepted {
			t.Fatalf("delivery %d: status %d, want 202", i+1, w.Code)
		}
	}
	w := s.serve(githubDelivery(testPath, "push"))

	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "10" {
		t.Errorf("the fourth: status %d with Retry-After %q, want 429 and 10", w.Code, w.Header().Get("Retry-After"))
	}
	if s.forward.count() != 3 {
		t.Errorf("%d deliveries were forwarded, want three", s.forward.count())
	}
	if w := s.serve(githubDelivery(PathPrefix+testNamespace+"/other", "push")); w.Code != http.StatusAccepted {
		t.Errorf("another Treebind: status %d, want 202: it has a bucket of its own", w.Code)
	}

	s.advance(4 * time.Second)
	if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "6" {
		t.Errorf("after 4 s: status %d with Retry-After %q, want 429 and 6", w.Code, w.Header().Get("Retry-After"))
	}
	s.advance(6 * time.Second)
	if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusAccepted {
		t.Errorf("after 10 s: status %d, want 202", w.Code)
	}
	if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusTooManyRequests {
		t.Errorf("straight after: status %d, want 429: one delivery was given, not three", w.Code)
	}
	s.advance(time.Hour)
	for i := range 3 {
		if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusAccepted {
			t.Errorf("after an hour, delivery %d: status %d, want 202: the burst is three and no more", i+1, w.Code)
		}
	}
	if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusTooManyRequests {
		t.Errorf("a fourth after an hour: status %d, want 429: the bucket holds three", w.Code)
	}
}

func TestADeliveryThatIsLimitedIsCountedAsLimited(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	for range 4 {
		s.serve(githubDelivery(testPath, "push"))
	}

	got := s.recorded()

	if len(got) != 4 || got[3] != ResultLimited {
		t.Errorf("results = %v, want three accepted and then %s", got, ResultLimited)
	}
}

// The whole receiver forwards at most so many deliveries, whatever Treebinds they are for.
func TestTheReceiverForwardsOnlySoManyDeliveriesInAllAndThenOneInAWhile(t *testing.T) {
	s := newTest(t)
	s.receiver.GlobalBurst, s.receiver.GlobalEvery = 5, time.Second
	builder := fake.NewClientBuilder().WithScheme(newScheme(t))
	for i := range 10 {
		builder = builder.WithObjects(aTreebind(fmt.Sprintf("app-%d", i), treebindv1alpha1.WebhookProviderGitHub))
	}
	s.receiver.Reader = builder.Build()

	var accepted, limited int
	for i := range 10 {
		switch w := s.serve(githubDelivery(fmt.Sprintf("%s%s/app-%d", PathPrefix, testNamespace, i), "push")); w.Code {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
			limited++
			if w.Header().Get("Retry-After") != "1" {
				t.Errorf("Retry-After = %q, want 1", w.Header().Get("Retry-After"))
			}
		}
	}

	if accepted != 5 || limited != 5 {
		t.Errorf("%d were accepted and %d limited, want 5 and 5", accepted, limited)
	}
	s.advance(time.Second)
	if w := s.serve(githubDelivery(PathPrefix+testNamespace+"/app-0", "push")); w.Code != http.StatusAccepted {
		t.Errorf("after a second: status %d, want 202", w.Code)
	}
}

// What costs nothing is not counted against anyone: a caller that sends what the receiver refuses cannot use up the deliveries of a Treebind.
func TestWhatIsRefusedBeforeItIsForwardedDoesNotSpendTheDeliveriesOfATreebind(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	for range 100 {
		s.serve(githubDelivery(testPath, "issues"))
		s.serve(githubDelivery(PathPrefix+testNamespace+"/missing", "push"))
		r := githubDelivery(testPath, "push")
		r.Header.Del("X-Hub-Signature-256")
		s.serve(r)
		r = githubDelivery(testPath, "push")
		r.Method = http.MethodGet
		s.serve(r)
		r = githubDelivery(testPath, "push")
		r.ContentLength = MaxBodyBytes + 1
		s.serve(r)
	}

	for i := range 3 {
		if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusAccepted {
			t.Errorf("delivery %d: status %d, want 202", i+1, w.Code)
		}
	}
}

// The buckets are for the Treebinds that exist, and a bucket that is full again is the same as none, so that the memory of the
// receiver does not grow with what the Treebinds are or were.
func TestABucketThatIsFullAgainIsForgotten(t *testing.T) {
	builder := fake.NewClientBuilder().WithScheme(newScheme(t))
	for i := range 40 {
		builder = builder.WithObjects(aTreebind(fmt.Sprintf("app-%d", i), treebindv1alpha1.WebhookProviderGitHub))
	}
	s := newTest(t)
	s.receiver.Reader = builder.Build()
	s.receiver.GlobalBurst, s.receiver.GlobalEvery = 1000, time.Millisecond
	for i := range 40 {
		s.serve(githubDelivery(fmt.Sprintf("%s%s/app-%d", PathPrefix, testNamespace, i), "push"))
	}
	if len(s.receiver.buckets) != 40 {
		t.Fatalf("%d buckets, want 40", len(s.receiver.buckets))
	}

	s.advance(time.Hour)
	s.serve(githubDelivery(PathPrefix+testNamespace+"/app-1", "push"))

	if n := len(s.receiver.buckets); n > 1 {
		t.Errorf("%d buckets after an hour, want the one of the Treebind that was just given a delivery, at most", n)
	}
}

// Deliveries that are being read or forwarded are limited in number, so that the memory of a body each is.
func TestOnlySoManyDeliveriesAreBeingForwardedAtOnce(t *testing.T) {
	builder := fake.NewClientBuilder().WithScheme(newScheme(t))
	for i := range 4 {
		builder = builder.WithObjects(aTreebind(fmt.Sprintf("app-%d", i), treebindv1alpha1.WebhookProviderGitHub))
	}
	s := newTest(t)
	s.receiver.Reader = builder.Build()
	s.receiver.MaxInFlight = 2
	s.forward.entered, s.forward.release = make(chan struct{}, 4), make(chan struct{})

	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for i := range 2 {
		wg.Go(func() {
			codes <- s.serve(githubDelivery(fmt.Sprintf("%s%s/app-%d", PathPrefix, testNamespace, i), "push")).Code
		})
	}
	<-s.forward.entered
	<-s.forward.entered

	w := s.serve(githubDelivery(PathPrefix+testNamespace+"/app-2", "push"))

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Errorf("a third at once: status %d with Retry-After %q, want 503 and 1", w.Code, w.Header().Get("Retry-After"))
	}
	close(s.forward.release)
	wg.Wait()
	if w := s.serve(githubDelivery(PathPrefix+testNamespace+"/app-3", "push")); w.Code != http.StatusAccepted {
		t.Errorf("after they ended: status %d, want 202", w.Code)
	}
	if got := s.recorded(); !slices.Contains(got, ResultLimited) {
		t.Errorf("results = %v, want the one that was turned away counted as %s", got, ResultLimited)
	}
}

func TestAReceiverWithNoRecorderOrClockStillWorks(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	s.receiver.Now, s.receiver.Record = nil, nil

	if w := s.serve(githubDelivery(testPath, "push")); w.Code != http.StatusAccepted {
		t.Errorf("status %d, want 202", w.Code)
	}
}

// The numbers of the receiver as it is made, with none of them set: all the deliveries together are 50 and then 10 in a second, and a
// delivery that is turned away is told to come back in a second at the soonest.
func TestTheReceiverThatIsNotSetHoldsAllDeliveriesToFiftyAndThenTenInASecond(t *testing.T) {
	s := newTest(t)
	builder := fake.NewClientBuilder().WithScheme(newScheme(t))
	for i := range 60 {
		builder = builder.WithObjects(aTreebind(fmt.Sprintf("app-%d", i), treebindv1alpha1.WebhookProviderGitHub))
	}
	s.receiver.Reader = builder.Build()
	deliver := func(i int) *httptest.ResponseRecorder {
		return s.serve(githubDelivery(fmt.Sprintf("%s%s/app-%d", PathPrefix, testNamespace, i), eventPush))
	}

	for i := range 50 {
		if w := deliver(i); w.Code != http.StatusAccepted {
			t.Fatalf("delivery %d: status %d, want 202: the burst of all together is 50", i+1, w.Code)
		}
	}
	w := deliver(50)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Errorf("the 51st: status %d with Retry-After %q, want 429 and 1", w.Code, w.Header().Get("Retry-After"))
	}

	s.advance(50 * time.Millisecond)
	if w := deliver(51); w.Code != http.StatusTooManyRequests {
		t.Errorf("after 50 ms: status %d, want 429: a delivery is given for each 100 ms", w.Code)
	}
	s.advance(50 * time.Millisecond)
	if w := deliver(52); w.Code != http.StatusAccepted {
		t.Errorf("after 100 ms: status %d, want 202", w.Code)
	}
	if w := deliver(53); w.Code != http.StatusTooManyRequests {
		t.Errorf("straight after: status %d, want 429: one delivery was given", w.Code)
	}
}

// Of the deliveries that are being forwarded at once there are 32 and no more, when it is not set to another number.
func TestTheReceiverThatIsNotSetForwardsThirtyTwoDeliveriesAtOnce(t *testing.T) {
	s := newTest(t)
	builder := fake.NewClientBuilder().WithScheme(newScheme(t))
	for i := range 40 {
		builder = builder.WithObjects(aTreebind(fmt.Sprintf("app-%d", i), treebindv1alpha1.WebhookProviderGitHub))
	}
	s.receiver.Reader = builder.Build()
	s.forward.entered, s.forward.release = make(chan struct{}, 40), make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() { s.serve(githubDelivery(fmt.Sprintf("%s%s/app-%d", PathPrefix, testNamespace, i), eventPush)) })
	}
	for range 32 {
		<-s.forward.entered
	}

	w := s.serve(githubDelivery(PathPrefix+testNamespace+"/app-32", eventPush))

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Errorf("the 33rd at once: status %d with Retry-After %q, want 503 and 1", w.Code, w.Header().Get("Retry-After"))
	}
	close(s.forward.release)
	wg.Wait()
}

// The buckets of the Treebinds that have been quiet are dropped, and only those: a Treebind that was given its deliveries a moment ago
// keeps the account of them when the others are swept.
func TestTheSweepOfTheBucketsKeepsTheOnesThatAreNotFull(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub), aTreebind("other", treebindv1alpha1.WebhookProviderGitHub))
	other := PathPrefix + testNamespace + "/other"
	s.serve(githubDelivery(other, eventPush))
	s.advance(29 * time.Second)
	for range 3 {
		s.serve(githubDelivery(testPath, eventPush))
	}
	s.advance(time.Second)

	s.serve(githubDelivery(other, eventPush))
	w := s.serve(githubDelivery(testPath, eventPush))

	if w.Code != http.StatusTooManyRequests {
		t.Errorf("status %d, want 429: a second after its burst the Treebind has a tenth of a delivery, and the sweep must not give it three", w.Code)
	}
}

// A path that cannot name a Treebind is turned away before the Treebinds are asked.
func TestAPathThatCannotNameATreebindIsNotLookedUp(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	reader := &countingReader{Reader: s.receiver.Reader}
	s.receiver.Reader = reader

	for _, path := range []string{
		PathPrefix, PathPrefix + testNamespace, PathPrefix + testNamespace + "/", PathPrefix + "/" + testName,
		PathPrefix + "Apps/" + testName, PathPrefix + "a.b/" + testName, PathPrefix + "-a/" + testName,
		PathPrefix + testNamespace + "/Grafana", PathPrefix + testNamespace + "/" + testName + "/more", "/v1/webhook/" + testNamespace + "/" + testName,
	} {
		if w := s.serve(githubDelivery(path, eventPush)); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}

	if reader.gets != 0 {
		t.Errorf("the Treebinds were asked %d times for paths that name none, want none", reader.gets)
	}
}

// countingReader counts what is asked of the Treebinds.
type countingReader struct {
	client.Reader
	gets int
}

func (c *countingReader) Get(ctx context.Context, key client.ObjectKey, object client.Object, options ...client.GetOption) error {
	c.gets++
	return c.Reader.Get(ctx, key, object, options...)
}

// A delivery that the receiver turns away because it is full is not one that the Treebind was given: the Treebind keeps its tokens, and
// a delivery of it that is sent again soon after is not refused for what the others did.
func TestADeliveryTurnedAwayByTheLimitOfAllCostsItsTreebindNothing(t *testing.T) {
	s := newTest(t, aTreebind("busy", treebindv1alpha1.WebhookProviderGitHub), aTreebind("quiet", treebindv1alpha1.WebhookProviderGitHub))
	s.receiver.GlobalBurst, s.receiver.GlobalEvery = 1, time.Second
	busy, quiet := PathPrefix+testNamespace+"/busy", PathPrefix+testNamespace+"/quiet"
	if w := s.serve(githubDelivery(busy, eventPush)); w.Code != http.StatusAccepted {
		t.Fatalf("the first: status %d, want 202", w.Code)
	}
	if w := s.serve(githubDelivery(quiet, eventPush)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("while the receiver is full: status %d, want 429", w.Code)
	}

	for i := range 3 {
		s.advance(time.Second)
		if w := s.serve(githubDelivery(quiet, eventPush)); w.Code != http.StatusAccepted {
			t.Errorf("delivery %d of the quiet Treebind: status %d, want 202: it has its three, and the one that was turned away was not one", i+1, w.Code)
		}
	}
}

// The same when the receiver is forwarding as many deliveries as it holds at once, for the Treebind and for the receiver in all.
func TestADeliveryTurnedAwayForWantOfAPlaceCostsNothing(t *testing.T) {
	for name, test := range map[string]struct {
		globalBurst int
		afterwards  int
	}{
		"the Treebind keeps its tokens": {0, 3},
		"the receiver keeps its token":  {3, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTest(t, aTreebind("first", treebindv1alpha1.WebhookProviderGitHub), aTreebind("second", treebindv1alpha1.WebhookProviderGitHub))
			s.receiver.MaxInFlight = 1
			if test.globalBurst > 0 {
				s.receiver.GlobalBurst, s.receiver.GlobalEvery = test.globalBurst, time.Hour
			}
			s.forward.entered, s.forward.release = make(chan struct{}, 8), make(chan struct{})
			first, second := PathPrefix+testNamespace+"/first", PathPrefix+testNamespace+"/second"
			var wg sync.WaitGroup
			wg.Go(func() { s.serve(githubDelivery(first, eventPush)) })
			<-s.forward.entered

			if w := s.serve(githubDelivery(second, eventPush)); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("with no place: status %d, want 503", w.Code)
			}
			close(s.forward.release)
			wg.Wait()

			for i := range test.afterwards {
				if w := s.serve(githubDelivery(second, eventPush)); w.Code != http.StatusAccepted {
					t.Errorf("delivery %d of the second Treebind: status %d, want 202: the one that found no place was not given", i+1, w.Code)
				}
			}
		})
	}
}

// A token that is given back never takes a bucket above its burst, as one that others filled up in the meantime would.
func TestATokenGivenBackNeverGoesAboveTheBurst(t *testing.T) {
	full, part := bucket{tokens: 3}, bucket{tokens: 1.5}

	full.give(3)
	part.give(3)

	if full.tokens != 3 || part.tokens != 2.5 {
		t.Errorf("a full bucket has %v and one with 1.5 has %v, want 3 and 2.5", full.tokens, part.tokens)
	}
}
