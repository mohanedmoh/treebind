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

package webhookcert

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const testConfiguration = "treebind-webhook"

// clock is a time that a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func testConfigurationObject() *admissionregistrationv1.MutatingWebhookConfiguration {
	return &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: testConfiguration},
		Webhooks: []admissionregistrationv1.MutatingWebhook{
			{Name: "pods.treebind.example.org"},
			{Name: "more.treebind.example.org"},
		},
	}
}

func testClient(t *testing.T, funcs interceptor.Funcs, objects ...client.Object) client.Client {
	t.Helper()
	built := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(built); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(built).WithObjects(objects...).WithInterceptorFuncs(funcs).Build()
}

// testIssuer is an issuer on a clock that the test moves, which starts at testNow.
func testIssuer(cl client.Client) (*Issuer, *clock) {
	clk := &clock{now: testNow}
	return &Issuer{
		Reader: cl, Client: cl, Configuration: testConfiguration, DNSNames: testNames, Now: clk.Now,
	}, clk
}

func configurationOf(t *testing.T, cl client.Client) *admissionregistrationv1.MutatingWebhookConfiguration {
	t.Helper()
	configuration := &admissionregistrationv1.MutatingWebhookConfiguration{}
	if err := cl.Get(t.Context(), client.ObjectKey{Name: testConfiguration}, configuration); err != nil {
		t.Fatal(err)
	}
	return configuration
}

func bundleOf(t *testing.T, cl client.Client) []byte {
	t.Helper()
	return configurationOf(t, cl).Webhooks[0].ClientConfig.CABundle
}

func served(t *testing.T, issuer *Issuer) []byte {
	t.Helper()
	certificate, err := issuer.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatalf("GetCertificate() error = %v", err)
	}
	return certificate.Certificate[0]
}

func reconcile(t *testing.T, issuer *Issuer) {
	t.Helper()
	if err := issuer.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// settle makes the rounds that put an issuer in service from nothing: one that puts its authority into the configuration, and one
// after the time that the authority is to be there before the certificate is served.
func settle(t *testing.T, issuer *Issuer, clk *clock) {
	t.Helper()
	reconcile(t, issuer)
	clk.Advance(DefaultSettle)
	reconcile(t, issuer)
}

func TestNothingIsServedAndTheReplicaIsNotReadyBeforeItsAuthorityIsTrusted(t *testing.T) {
	issuer, _ := testIssuer(testClient(t, interceptor.Funcs{}, testConfigurationObject()))

	if _, err := issuer.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Errorf("GetCertificate() served a certificate before there was one")
	}
	if err := issuer.Ready(nil); err == nil {
		t.Errorf("Ready() = nil before the configuration trusts the replica")
	}
}

// The API server reads the configuration through a watch, so a certificate that is served the moment its authority is written
// may meet an API server that does not trust it yet. It is served after the authority has been there for a while.
func TestTheAuthorityIsPutIntoEveryWebhookAndTheCertificateIsServedOnlyAfterTheSettlingTime(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)

	reconcile(t, issuer)

	ca := issuer.next.bundle.CA
	for _, webhook := range configurationOf(t, cl).Webhooks {
		if !bytes.Equal(webhook.ClientConfig.CABundle, ca) {
			t.Errorf("the webhook %s trusts %q, want the authority of the replica", webhook.Name, webhook.ClientConfig.CABundle)
		}
	}
	if _, err := issuer.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Errorf("the certificate was served in the round that wrote its authority")
	}
	clk.Advance(DefaultSettle - time.Second)
	reconcile(t, issuer)
	if err := issuer.Ready(nil); err == nil {
		t.Errorf("Ready() = nil before the authority has been there for the settling time")
	}

	clk.Advance(time.Second)
	reconcile(t, issuer)

	if !bytes.Equal(served(t, issuer), issuer.current.Certificate.Certificate[0]) {
		t.Errorf("the replica does not serve its own certificate")
	}
	if err := issuer.Ready(nil); err != nil {
		t.Errorf("Ready() = %v after the configuration trusts the replica", err)
	}
}

func TestACertificateIsNotServedWhenTheConfigurationCannotBeUpdated(t *testing.T) {
	issuer, clk := testIssuer(testClient(t, interceptor.Funcs{}))

	err := issuer.Reconcile(t.Context())
	clk.Advance(DefaultSettle)
	_ = issuer.Reconcile(t.Context())

	if err == nil || !apierrors.IsNotFound(errors.Unwrap(err)) || !strings.Contains(err.Error(), testConfiguration) {
		t.Errorf("Reconcile() = %v, want an error that names the configuration and wraps that it is not found", err)
	}
	if _, err := issuer.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Errorf("a certificate that no one trusts was served")
	}
	if err := issuer.Ready(nil); err == nil {
		t.Errorf("Ready() = nil with no trust")
	}
}

// A configuration with no webhook trusts no one, and a replica that is told otherwise would be ready for calls that never come.
func TestAConfigurationWithoutAWebhookIsAnErrorAndNothingIsServed(t *testing.T) {
	empty := testConfigurationObject()
	empty.Webhooks = nil
	issuer, clk := testIssuer(testClient(t, interceptor.Funcs{}, empty))

	err := issuer.Reconcile(t.Context())
	clk.Advance(DefaultSettle)
	_ = issuer.Reconcile(t.Context())

	if err == nil || !strings.Contains(err.Error(), "no webhook") {
		t.Errorf("Reconcile() = %v, want an error that says there is no webhook", err)
	}
	if issuer.Ready(nil) == nil {
		t.Errorf("Ready() = nil with no webhook to trust the replica")
	}
}

func TestAReconcileThatNeedsNothingWritesNothing(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)
	settle(t, issuer, clk)
	before, certificate := configurationOf(t, cl), served(t, issuer)

	reconcile(t, issuer)

	if got := configurationOf(t, cl).ResourceVersion; got != before.ResourceVersion {
		t.Errorf("the configuration was written again: resourceVersion %s, was %s", got, before.ResourceVersion)
	}
	if !bytes.Equal(served(t, issuer), certificate) {
		t.Errorf("the certificate changed although it was not due")
	}
}

// A new bundle is trusted first and served after, and the old authority stays until it expires, so that a call that was made
// with the old certificate still verifies and no call finds a certificate that the configuration does not trust.
func TestADueBundleIsServedOnlyAfterItsAuthorityHasSettledAndTheOldAuthorityStays(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)
	settle(t, issuer, clk)
	first, firstCA := served(t, issuer), issuer.current.CA
	clk.Advance(30 * time.Hour)

	reconcile(t, issuer)

	if !bytes.Equal(served(t, issuer), first) {
		t.Fatalf("the certificate was replaced in the round that wrote the authority of the new one")
	}
	newCA := issuer.next.bundle.CA
	if want := joined(firstCA, newCA); !bytes.Equal(bundleOf(t, cl), want) {
		t.Errorf("the bundle is %q, want the old authority and the new one", bundleOf(t, cl))
	}
	clk.Advance(DefaultSettle)
	reconcile(t, issuer)
	if bytes.Equal(served(t, issuer), first) {
		t.Errorf("the certificate was not replaced after the new authority settled")
	}
	if !bytes.Equal(bundleOf(t, cl), joined(firstCA, newCA)) {
		t.Errorf("the bundle is %q after the swap, want both authorities until the old one expires", bundleOf(t, cl))
	}
}

// A write that did not go through leaves the replica with the certificate that it serves, and the next round tries the authority
// that it made, so that the configuration is not given one more each time that a write fails on the way back.
func TestARotationThatCannotWriteKeepsServingTheOldCertificateAndTriesTheSameAuthorityAgain(t *testing.T) {
	failing := false
	cl := testClient(t, interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if failing {
			// The API server committed the change and the answer was lost.
			_ = c.Update(ctx, obj, opts...)
			return errors.New("connection reset")
		}
		return c.Update(ctx, obj, opts...)
	}}, testConfigurationObject())
	issuer, clk := testIssuer(cl)
	settle(t, issuer, clk)
	first, firstCA := served(t, issuer), issuer.current.CA
	clk.Advance(30 * time.Hour)
	failing = true

	if err := issuer.Reconcile(t.Context()); err == nil {
		t.Fatalf("Reconcile() = nil, want the error of the write")
	}
	failing = false
	clk.Advance(DefaultSettle)
	reconcile(t, issuer)
	clk.Advance(DefaultSettle)
	reconcile(t, issuer)

	if held := len(derOf(bundleOf(t, cl))); held != 2 {
		t.Errorf("the bundle holds %d authorities, want the old one and one new one", held)
	}
	if bytes.Equal(served(t, issuer), first) {
		t.Errorf("the replica never moved to the certificate of the authority that it made")
	}
	if !bytes.Contains(bundleOf(t, cl), firstCA) {
		t.Errorf("the old authority was lost")
	}
}

func TestAnAuthorityThatSomeoneTookOutIsPutBack(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)
	settle(t, issuer, clk)
	// What happens when the manifests are applied again by something that sets the field, or replaces the object.
	configuration := configurationOf(t, cl)
	for i := range configuration.Webhooks {
		configuration.Webhooks[i].ClientConfig.CABundle = nil
	}
	if err := cl.Update(t.Context(), configuration); err != nil {
		t.Fatal(err)
	}
	certificate := served(t, issuer)

	reconcile(t, issuer)

	for _, webhook := range configurationOf(t, cl).Webhooks {
		if !bytes.Equal(webhook.ClientConfig.CABundle, issuer.current.CA) {
			t.Errorf("the webhook %s was not given the authority back", webhook.Name)
		}
	}
	if !bytes.Equal(served(t, issuer), certificate) {
		t.Errorf("the certificate changed although only the configuration did")
	}
}

func TestTwoReplicasTrustEachOthersAuthorities(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	first, firstClock := testIssuer(cl)
	second, secondClock := testIssuer(cl)

	settle(t, first, firstClock)
	settle(t, second, secondClock)
	reconcile(t, first)

	if want := joined(first.current.CA, second.current.CA); !bytes.Equal(bundleOf(t, cl), want) {
		t.Errorf("the bundle is %q, want both authorities", bundleOf(t, cl))
	}
}

func TestAnAuthorityOfAReplicaThatIsLongGoneLeavesTheBundleAtTheNextRound(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	gone, goneClock := testIssuer(cl)
	settle(t, gone, goneClock)
	live, liveClock := testIssuer(cl)
	liveClock.Advance(3 * day)

	settle(t, live, liveClock)

	if !bytes.Equal(bundleOf(t, cl), live.current.CA) {
		t.Errorf("the bundle is %q, want the live replica's authority alone", bundleOf(t, cl))
	}
}

// Replicas write the one configuration, so a write that meets another one is read again and made again.
func TestAConflictWithAnotherWriterIsReadAgain(t *testing.T) {
	conflicts := 0
	cl := testClient(t, interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if conflicts == 0 {
			conflicts++
			return apierrors.NewConflict(schema.GroupResource{Group: "admissionregistration.k8s.io", Resource: "mutatingwebhookconfigurations"},
				obj.GetName(), errors.New("the object has been modified"))
		}
		return c.Update(ctx, obj, opts...)
	}}, testConfigurationObject())
	issuer, _ := testIssuer(cl)

	reconcile(t, issuer)

	if conflicts != 1 {
		t.Fatalf("the conflict was not made")
	}
	if !bytes.Equal(bundleOf(t, cl), issuer.next.bundle.CA) {
		t.Errorf("the authority is not in the configuration after a conflict")
	}
}

// The configuration is read and written as it is, so that what a newer API server has in it and this program does not know
// survives each write.
func TestAFieldThatTheProgramDoesNotKnowIsWrittenBackAsItWas(t *testing.T) {
	var written *unstructured.Unstructured
	cl := testClient(t, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			u, ok := obj.(*unstructured.Unstructured)
			if !ok {
				return nil
			}
			webhooks, _, _ := unstructured.NestedSlice(u.Object, "webhooks")
			webhooks[0].(map[string]any)["fieldOfALaterVersion"] = "kept"
			return unstructured.SetNestedSlice(u.Object, webhooks, "webhooks")
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			written, _ = obj.(*unstructured.Unstructured)
			return c.Update(ctx, obj, opts...)
		},
	}, testConfigurationObject())
	issuer, _ := testIssuer(cl)

	reconcile(t, issuer)

	if written == nil {
		t.Fatal("the configuration was written as a typed object, which drops what this program does not know")
	}
	webhooks, _, _ := unstructured.NestedSlice(written.Object, "webhooks")
	if got := webhooks[0].(map[string]any)["fieldOfALaterVersion"]; got != "kept" {
		t.Errorf("fieldOfALaterVersion = %v after the write, want it kept", got)
	}
}

func TestAReplicaThatCannotRenewIsNotReadyOnceItsCertificateHasExpired(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)
	settle(t, issuer, clk)

	clk.Advance(validity + time.Minute)

	if err := issuer.Ready(nil); err == nil {
		t.Errorf("Ready() = nil for a certificate that has expired")
	}
}

func TestStartTrustsTheAuthorityAtOnceAndNotAfterAnInterval(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, _ := testIssuer(cl)
	issuer.Now, issuer.Interval = nil, time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- issuer.Start(ctx) }()

	waitFor(t, "the authority is in the configuration", func() bool { return len(bundleOf(t, cl)) > 0 })

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Start() = %v, want nil when the context ends", err)
	}
}

// The replica serves once the authority has settled, and looks again after the settling time and not after an interval.
func TestStartServesAfterTheSettlingTimeAndNotAfterAnInterval(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, _ := testIssuer(cl)
	issuer.Now, issuer.Interval, issuer.Settle = nil, time.Hour, 20*time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- issuer.Start(ctx) }()

	waitFor(t, "the replica is ready", func() bool { return issuer.Ready(nil) == nil })

	cancel()
	<-done
}

func TestStartReconcilesAgainAndPutsBackWhatSomeoneTookOut(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, _ := testIssuer(cl)
	issuer.Now, issuer.Interval, issuer.Settle = nil, 5*time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- issuer.Start(ctx) }()
	waitFor(t, "the authority is in the configuration", func() bool { return len(bundleOf(t, cl)) > 0 })

	configuration := configurationOf(t, cl)
	configuration.Webhooks[0].ClientConfig.CABundle = nil
	if err := cl.Update(t.Context(), configuration); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the authority is put back", func() bool { return len(bundleOf(t, cl)) > 0 })

	cancel()
	<-done
}

// The configuration may be made after the operator starts, as it is when everything is applied at once; the webhook is not
// what the application needs to start, so the issuer tries again and does not give up.
func TestStartTriesAgainWhenTheConfigurationIsNotThereYet(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{})
	issuer, _ := testIssuer(cl)
	issuer.Now, issuer.Interval, issuer.Settle = nil, 5*time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- issuer.Start(ctx) }()
	time.Sleep(30 * time.Millisecond)
	if err := issuer.Ready(nil); err == nil {
		t.Fatalf("Ready() = nil without a configuration")
	}

	if err := cl.Create(t.Context(), testConfigurationObject()); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "the replica is ready", func() bool { return issuer.Ready(nil) == nil })
	cancel()
	<-done
}

// waitFor polls a condition for a few seconds, which a loop that runs in its own goroutine needs.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestAnIssuerServesWithoutALeader(t *testing.T) {
	if (&Issuer{}).NeedLeaderElection() {
		t.Errorf("an issuer needs the leader: a replica that is not the leader would serve nothing")
	}
}

// pathKeyPattern is the shape of a path that holds a key: the prefix, a slash, and 64 lowercase hex characters.
var pathKeyPattern = regexp.MustCompile(`^/mutate-pods/[0-9a-f]{64}$`)

func testIssuerWithPath(cl client.Client) (*Issuer, *clock) {
	issuer, clk := testIssuer(cl)
	issuer.PathPrefix = "/mutate-pods"
	return issuer, clk
}

func pathOf(t *testing.T, cl client.Client, n int) string {
	t.Helper()
	service := configurationOf(t, cl).Webhooks[n].ClientConfig.Service
	if service == nil || service.Path == nil {
		return ""
	}
	return *service.Path
}

func TestTheIssuerWritesAKeyWhenThePathHasNone(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, _ := testIssuerWithPath(cl)

	reconcile(t, issuer)

	for n := range configurationOf(t, cl).Webhooks {
		if path := pathOf(t, cl, n); !pathKeyPattern.MatchString(path) {
			t.Errorf("webhook %d has the path %q, want it to match %s", n, path, pathKeyPattern)
		}
	}
	if key := issuer.PathKey(); !pathKeyPattern.MatchString("/mutate-pods/" + key) {
		t.Errorf("PathKey() = %q, want 64 lowercase hex characters", key)
	}
	if got := pathOf(t, cl, 0); got != "/mutate-pods/"+issuer.PathKey() {
		t.Errorf("the live path is %q, want it to agree with PathKey()", got)
	}
}

// TestTwoIssuersThatRaceAgreeOnOneKey makes one's write to the configuration race for real: while one is in the middle of its
// own write, two reads the configuration (which still has no key), makes its own, and writes it first. One's write conflicts
// and is retried, and the retry has to read the key that two won with, not keep the one it first made for itself.
func TestTwoIssuersThatRaceAgreeOnOneKey(t *testing.T) {
	var two *Issuer
	raced := false
	cl := testClient(t, interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if raced {
			return c.Update(ctx, obj, opts...)
		}
		raced = true
		if err := two.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		return apierrors.NewConflict(schema.GroupResource{Group: "admissionregistration.k8s.io", Resource: "mutatingwebhookconfigurations"},
			obj.GetName(), errors.New("the object has been modified"))
	}}, testConfigurationObject())
	one, _ := testIssuerWithPath(cl)
	two, _ = testIssuerWithPath(cl)

	if err := one.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if !raced {
		t.Fatalf("the race was not made: two never got between one's read and its write")
	}
	if one.PathKey() != two.PathKey() {
		t.Errorf("the two issuers hold the keys %q and %q, want one key: one's retry kept its own key instead of rereading two's", one.PathKey(), two.PathKey())
	}
	if one.PathKey() == "" {
		t.Errorf("PathKey() is empty after a successful Reconcile")
	}
}

func TestTheIssuerKeepsAKeyThatIsAlreadyThere(t *testing.T) {
	configuration := testConfigurationObject()
	const existing = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	path := "/mutate-pods/" + existing
	for n := range configuration.Webhooks {
		configuration.Webhooks[n].ClientConfig.Service = &admissionregistrationv1.ServiceReference{Path: &path}
	}
	cl := testClient(t, interceptor.Funcs{}, configuration)
	issuer, _ := testIssuerWithPath(cl)

	reconcile(t, issuer)

	if issuer.PathKey() != existing {
		t.Errorf("PathKey() = %q, want the key that was already there, %q", issuer.PathKey(), existing)
	}
	if got := pathOf(t, cl, 0); got != path {
		t.Errorf("the live path is %q, want the one that was already there unchanged", got)
	}
}

func TestTheIssuerReplacesAPathThatIsNotTheRightShape(t *testing.T) {
	for _, bad := range []string{
		"", "/mutate-pods", "/mutate-pods/", "/mutate-pods/" + strings.Repeat("a", 63),
		"/mutate-pods/" + strings.Repeat("A", 64), "/other-path/" + strings.Repeat("a", 64),
	} {
		t.Run(bad, func(t *testing.T) {
			configuration := testConfigurationObject()
			if bad != "" {
				path := bad
				configuration.Webhooks[0].ClientConfig.Service = &admissionregistrationv1.ServiceReference{Path: &path}
			}
			cl := testClient(t, interceptor.Funcs{}, configuration)
			issuer, _ := testIssuerWithPath(cl)

			reconcile(t, issuer)

			if got := pathOf(t, cl, 0); !pathKeyPattern.MatchString(got) {
				t.Errorf("the live path is %q, want a replaced key that matches %s", got, pathKeyPattern)
			}
		})
	}
}

func TestTheIssuerIsNotReadyWithoutAKeyAndIsOnceItHasOne(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuerWithPath(cl)

	if err := issuer.Ready(nil); err == nil {
		t.Errorf("Ready() = nil before a key has been written")
	}

	settle(t, issuer, clk)

	if err := issuer.Ready(nil); err != nil {
		t.Errorf("Ready() = %v once the certificate is trusted and a key is held", err)
	}
}

func TestAnIssuerWithNoPathPrefixManagesNoKey(t *testing.T) {
	cl := testClient(t, interceptor.Funcs{}, testConfigurationObject())
	issuer, clk := testIssuer(cl)

	settle(t, issuer, clk)

	if key := issuer.PathKey(); key != "" {
		t.Errorf("PathKey() = %q, want none: PathPrefix was not set", key)
	}
	if path := pathOf(t, cl, 0); path != "" {
		t.Errorf("the live path is %q, want it untouched: PathPrefix was not set", path)
	}
	if err := issuer.Ready(nil); err != nil {
		t.Errorf("Ready() = %v once the certificate is trusted, with no path to manage", err)
	}
}
