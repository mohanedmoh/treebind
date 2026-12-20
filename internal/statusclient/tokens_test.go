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

package statusclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	operatorNamespace = "treebind-system"
	operatorAccount   = "treebind-controller-manager"
)

// fakeClock is a clock that only moves when a test moves it.
type fakeClock struct{ at time.Time }

func newFakeClock() *fakeClock { return &fakeClock{at: time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time          { return c.at }
func (c *fakeClock) Advance(d time.Duration) { c.at = c.at.Add(d) }

// tokenAPI plays the TokenRequest endpoint of the API server and keeps what it is
// asked.
type tokenAPI struct {
	clock *fakeClock

	mu       sync.Mutex
	requests []tokenAsked
	// lifetime is how long the API server grants a token. Zero grants what is asked.
	lifetime time.Duration
	// noExpiry leaves the expiry out of the answer.
	noExpiry bool
	// empty answers with no token.
	empty bool
	err   error

	// entered counts the requests that reached the API server, before gate holds them, and gate, when it is set, holds each of
	// them until it is closed or the context of the request ends.
	entered atomic.Int32
	gate    chan struct{}
	// panics makes the request panic, once it is let through.
	panics bool
}

type tokenAsked struct {
	account   accountRef
	audiences []string
	seconds   *int64
}

// accountRef is the namespace and name of the service account a token is asked for.
type accountRef struct{ namespace, name string }

func (a *tokenAPI) asked() []tokenAsked {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]tokenAsked(nil), a.requests...)
}

func (a *tokenAPI) create(ctx context.Context, _ client.Client, subResource string, obj client.Object,
	body client.Object, _ ...client.SubResourceCreateOption,
) error {
	a.entered.Add(1)
	if a.gate != nil {
		select {
		case <-a.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if a.panics {
		panic("the request fell over")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if subResource != "token" {
		return fmt.Errorf("unexpected subresource %q", subResource)
	}
	request := body.(*authv1.TokenRequest)
	a.requests = append(a.requests, tokenAsked{
		account:   accountRef{obj.GetNamespace(), obj.GetName()},
		audiences: request.Spec.Audiences,
		seconds:   request.Spec.ExpirationSeconds,
	})
	if a.err != nil {
		return a.err
	}
	granted := a.lifetime
	if granted == 0 {
		granted = time.Duration(*request.Spec.ExpirationSeconds) * time.Second
	}
	if !a.empty {
		request.Status.Token = fmt.Sprintf("token-%d-for-%s", len(a.requests), request.Spec.Audiences[0])
	}
	if !a.noExpiry {
		request.Status.ExpirationTimestamp = metav1.NewTime(a.clock.Now().Add(granted))
	}
	return nil
}

func newTestTokens(api *tokenAPI, clock *fakeClock) *ServiceAccountTokens {
	api.clock = clock
	tokens := &ServiceAccountTokens{
		Client: fake.NewClientBuilder().WithScheme(scheme.Scheme).
			WithInterceptorFuncs(interceptor.Funcs{SubResourceCreate: api.create}).Build(),
		Namespace:      operatorNamespace,
		ServiceAccount: operatorAccount,
	}
	tokens.now = clock.Now
	return tokens
}

func TestTokensAreAskedForTheOperatorsOwnServiceAccount(t *testing.T) {
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())

	token, err := tokens.Token(context.Background(), testAudience)
	if err != nil {
		t.Fatal(err)
	}

	asked := api.asked()
	if len(asked) != 1 {
		t.Fatalf("%d requests, want 1", len(asked))
	}
	if asked[0].account != (accountRef{operatorNamespace, operatorAccount}) {
		t.Errorf("the token was asked for the service account %+v, want the operator's own", asked[0].account)
	}
	if len(asked[0].audiences) != 1 || asked[0].audiences[0] != testAudience {
		t.Errorf("audiences = %v, want only %s: a token with another audience is worth less", asked[0].audiences, testAudience)
	}
	if asked[0].seconds == nil || *asked[0].seconds != 600 {
		t.Errorf("lifetime = %v seconds, want 600, the least the API server grants", asked[0].seconds)
	}
	if token != "token-1-for-"+testAudience {
		t.Errorf("token = %q, want the one the API server gave", token)
	}
}

func TestATokenIsKeptUntilItIsNearlyOver(t *testing.T) {
	api, clock := &tokenAPI{}, newFakeClock()
	tokens := newTestTokens(api, clock)
	ctx := context.Background()
	first, err := tokens.Token(ctx, testAudience)
	if err != nil {
		t.Fatal(err)
	}

	clock.Advance(TokenLifetime - TokenRenewBefore - time.Second)
	again, err := tokens.Token(ctx, testAudience)
	if err != nil || again != first || len(api.asked()) != 1 {
		t.Errorf("just before the renewal: %q, %v after %d requests, want the first token after 1", again, err, len(api.asked()))
	}

	clock.Advance(time.Second)
	renewed, err := tokens.Token(ctx, testAudience)
	if err != nil || renewed == first || len(api.asked()) != 2 {
		t.Errorf("with %v left: %q, %v after %d requests, want a new token after 2", TokenRenewBefore, renewed, err, len(api.asked()))
	}
}

func TestATokenIsKeptForAsLongAsTheAPIServerGrantedIt(t *testing.T) {
	api, clock := &tokenAPI{lifetime: 15 * time.Minute}, newFakeClock()
	tokens := newTestTokens(api, clock)
	ctx := context.Background()
	if _, err := tokens.Token(ctx, testAudience); err != nil {
		t.Fatal(err)
	}

	clock.Advance(10*time.Minute - time.Second) // 5 minutes and a second left of the 15 granted
	if _, err := tokens.Token(ctx, testAudience); err != nil || len(api.asked()) != 1 {
		t.Errorf("a token with more than %v left was asked for again: %v after %d requests", TokenRenewBefore, err, len(api.asked()))
	}
	clock.Advance(time.Second)
	if _, err := tokens.Token(ctx, testAudience); err != nil || len(api.asked()) != 2 {
		t.Errorf("a token with %v left was kept: %v after %d requests", TokenRenewBefore, err, len(api.asked()))
	}
}

func TestATokenWithNoExpiryIsKeptForTheLifetimeThatWasAsked(t *testing.T) {
	api, clock := &tokenAPI{noExpiry: true}, newFakeClock()
	tokens := newTestTokens(api, clock)
	ctx := context.Background()
	if _, err := tokens.Token(ctx, testAudience); err != nil {
		t.Fatal(err)
	}

	clock.Advance(TokenLifetime - TokenRenewBefore - time.Second)
	if _, err := tokens.Token(ctx, testAudience); err != nil || len(api.asked()) != 1 {
		t.Errorf("%v after %d requests, want the token kept", err, len(api.asked()))
	}
	clock.Advance(time.Second)
	if _, err := tokens.Token(ctx, testAudience); err != nil || len(api.asked()) != 2 {
		t.Errorf("%v after %d requests, want a new token", err, len(api.asked()))
	}
}

func TestEveryAudienceHasItsOwnToken(t *testing.T) {
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())
	ctx := context.Background()

	one, _ := tokens.Token(ctx, "treebind.example.org/apps/one")
	two, _ := tokens.Token(ctx, "treebind.example.org/apps/two")
	oneAgain, _ := tokens.Token(ctx, "treebind.example.org/apps/one")

	if one == two || !strings.HasSuffix(one, "/one") || !strings.HasSuffix(two, "/two") {
		t.Errorf("tokens = %q and %q, want one for each audience", one, two)
	}
	if oneAgain != one || len(api.asked()) != 2 {
		t.Errorf("the first audience got %q after %d requests, want its own token kept", oneAgain, len(api.asked()))
	}
}

func TestForgettingATokenAsksForANewOneOnlyForThatAudience(t *testing.T) {
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())
	ctx := context.Background()
	first, _ := tokens.Token(ctx, "treebind.example.org/apps/one")
	other, _ := tokens.Token(ctx, "treebind.example.org/apps/two")

	tokens.Forget("treebind.example.org/apps/one", first)

	renewed, _ := tokens.Token(ctx, "treebind.example.org/apps/one")
	kept, _ := tokens.Token(ctx, "treebind.example.org/apps/two")
	if renewed == first {
		t.Error("the token that was forgotten came back")
	}
	if kept != other {
		t.Error("the token of another audience was forgotten with it")
	}
	tokens.Forget("treebind.example.org/apps/never-asked", "no token") // must not panic
}

func TestForgettingAFormerTokenKeepsTheCurrentOne(t *testing.T) {
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())
	ctx := context.Background()
	current, _ := tokens.Token(ctx, testAudience)

	// The agent refused an earlier token, which says nothing about this one.
	tokens.Forget(testAudience, "an-earlier-token")

	kept, err := tokens.Token(ctx, testAudience)
	if err != nil || kept != current || len(api.asked()) != 1 {
		t.Errorf("the token is %q (%v) after %d requests, want the current one kept", kept, err, len(api.asked()))
	}
}

func TestAFailedRequestIsReportedAndNotKept(t *testing.T) {
	cause := errors.New("serviceaccounts \"treebind-controller-manager\" is forbidden")
	api, clock := &tokenAPI{err: cause}, newFakeClock()
	tokens := newTestTokens(api, clock)
	ctx := context.Background()

	_, err := tokens.Token(ctx, testAudience)

	if !errors.Is(err, cause) || !strings.Contains(err.Error(), testAudience) {
		t.Errorf("error = %v, want the cause, wrapped, with the audience it was for", err)
	}
	api.mu.Lock()
	api.err = nil
	api.mu.Unlock()
	if _, err := tokens.Token(ctx, testAudience); err != nil || len(api.asked()) != 2 {
		t.Errorf("after the failure: %v after %d requests, want a second request that works", err, len(api.asked()))
	}
}

func TestAnAnswerWithNoTokenIsAnError(t *testing.T) {
	tokens := newTestTokens(&tokenAPI{empty: true}, newFakeClock())

	token, err := tokens.Token(context.Background(), testAudience)

	if err == nil || token != "" || !strings.Contains(err.Error(), "no token") {
		t.Errorf("Token = %q, %v, want an error that says the API server sent no token", token, err)
	}
}

func TestNoTokenIsAskedForWithoutAnAudience(t *testing.T) {
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())

	if _, err := tokens.Token(context.Background(), ""); err == nil {
		t.Error("a token with no audience was asked for: it would be good for the API server itself")
	}
	if len(api.asked()) != 0 {
		t.Errorf("%d requests were made", len(api.asked()))
	}
}

func TestTokensThatRanOutAreForgottenWhenAnotherIsKept(t *testing.T) {
	api, clock := &tokenAPI{}, newFakeClock()
	tokens := newTestTokens(api, clock)
	ctx := context.Background()
	if _, err := tokens.Token(ctx, "treebind.example.org/apps/gone"); err != nil {
		t.Fatal(err)
	}

	clock.Advance(TokenLifetime - time.Second) // not over, but past the renewal
	if _, err := tokens.Token(ctx, "treebind.example.org/apps/new"); err != nil {
		t.Fatal(err)
	}
	if _, kept := tokens.kept["treebind.example.org/apps/gone"]; !kept {
		t.Error("a token that has not run out was forgotten")
	}

	clock.Advance(tokenPruneEvery)
	if _, err := tokens.Token(ctx, "treebind.example.org/apps/newer"); err != nil {
		t.Fatal(err)
	}
	if _, kept := tokens.kept["treebind.example.org/apps/gone"]; kept {
		t.Error("a token that ran out is still kept, so the tokens of deleted Treebinds pile up")
	}
	if _, kept := tokens.kept["treebind.example.org/apps/newer"]; !kept {
		t.Error("the token that was just asked for was forgotten")
	}
}

func TestTokensAreSafeToAskForFromManyGoroutines(t *testing.T) {
	tokens := newTestTokens(&tokenAPI{}, newFakeClock())

	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			audience := fmt.Sprintf("treebind.example.org/apps/%d", i%8)
			if _, err := tokens.Token(context.Background(), audience); err != nil {
				t.Error(err)
			}
			if i%5 == 0 {
				tokens.Forget(audience, "a-token")
			}
		})
	}
	wg.Wait()
}

func TestTokensCarryTheNamespaceOfTheOperatorAndNotOfTheTreebind(t *testing.T) {
	// The token is for the operator's service account, which lives in the operator's
	// namespace, whichever namespace the Treebind is in.
	api := &tokenAPI{}
	tokens := newTestTokens(api, newFakeClock())

	if _, err := tokens.Token(context.Background(), "treebind.example.org/elsewhere/x"); err != nil {
		t.Fatal(err)
	}
	if got := api.asked()[0].account.namespace; got != operatorNamespace {
		t.Errorf("namespace = %s, want %s", got, operatorNamespace)
	}
}

// The agents of a Treebind that runs in the pods of its application are polled at once, all with the audience of the Treebind, and
// the API server is asked for one token for them.
func TestCallsForOneAudienceThatMissTheCacheTogetherAskTheAPIServerOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{})}
		tokens := newTestTokens(api, newFakeClock())
		got := make([]string, 16)
		var done sync.WaitGroup
		for i := range got {
			done.Go(func() {
				token, err := tokens.Token(t.Context(), "dashboards")
				if err != nil {
					t.Errorf("Token = %v, want a token", err)
				}
				got[i] = token
			})
		}
		synctest.Wait()

		if n := api.entered.Load(); n != 1 {
			t.Errorf("%d requests reached the API server while the calls waited, want one", n)
		}
		close(api.gate)
		done.Wait()

		for i, token := range got {
			if token != got[0] || token == "" {
				t.Errorf("call %d got %q, want the token that the one request made, %q", i, token, got[0])
			}
		}
		if n := len(api.asked()); n != 1 {
			t.Errorf("the API server was asked %d times, want once", n)
		}
	})
}

func TestCallsForTwoAudiencesAreNotMadeOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{})}
		tokens := newTestTokens(api, newFakeClock())
		var done sync.WaitGroup
		for _, audience := range []string{"dashboards", "reports"} {
			done.Go(func() {
				if _, err := tokens.Token(t.Context(), audience); err != nil {
					t.Errorf("Token(%q) = %v, want a token", audience, err)
				}
			})
		}
		synctest.Wait()
		close(api.gate)
		done.Wait()

		if n := len(api.asked()); n != 2 {
			t.Errorf("the API server was asked %d times, want once for each audience", n)
		}
	})
}

// A failure of the API server is the failure of every call that waited for it, so that a server that does not answer is asked once and
// not once for each pod.
func TestCallsThatWaitedForARequestThatFailedAllGetItsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{}), err: errors.New("the API server is down")}
		tokens := newTestTokens(api, newFakeClock())
		errs := make([]error, 4)
		var done sync.WaitGroup
		for i := range errs {
			done.Go(func() { _, errs[i] = tokens.Token(t.Context(), "dashboards") })
		}
		synctest.Wait()
		close(api.gate)
		done.Wait()

		for i, err := range errs {
			if err == nil || !strings.Contains(err.Error(), "the API server is down") {
				t.Errorf("call %d = %v, want the failure of the request", i, err)
			}
		}
		if n := len(api.asked()); n != 1 {
			t.Errorf("the API server was asked %d times, want once", n)
		}
	})
}

// The call that asks is the one of a pod, and its context ends with the poll. The calls that waited for it have contexts of their
// own, and one of them asks in its turn.
func TestCallsThatWaitedForARequestThatWasCancelledAskForThemselves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{})}
		tokens := newTestTokens(api, newFakeClock())
		leading, stop := context.WithCancel(t.Context())
		var leaderErr, followerErr error
		var follower string
		var done sync.WaitGroup
		done.Go(func() { _, leaderErr = tokens.Token(leading, "dashboards") })
		synctest.Wait()
		done.Go(func() { follower, followerErr = tokens.Token(t.Context(), "dashboards") })
		synctest.Wait()

		stop()
		synctest.Wait()
		if n := api.entered.Load(); n != 2 {
			t.Errorf("%d requests reached the API server, want the one that was cancelled and the one of the call that waited", n)
		}
		close(api.gate)
		done.Wait()

		if !errors.Is(leaderErr, context.Canceled) {
			t.Errorf("the call that was cancelled = %v, want %v", leaderErr, context.Canceled)
		}
		if followerErr != nil || follower == "" {
			t.Errorf("the call that waited = %q, %v, want a token", follower, followerErr)
		}
	})
}

func TestACallThatWaitsForATokenGivesUpWhenItsContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{})}
		tokens := newTestTokens(api, newFakeClock())
		var done sync.WaitGroup
		done.Go(func() { _, _ = tokens.Token(t.Context(), "dashboards") })
		synctest.Wait()

		waiting, stop := context.WithCancel(t.Context())
		var waitErr error
		done.Go(func() { _, waitErr = tokens.Token(waiting, "dashboards") })
		synctest.Wait()
		stop()
		synctest.Wait()

		if !errors.Is(waitErr, context.Canceled) {
			t.Errorf("the call that waited = %v, want it to end with its own context", waitErr)
		}
		close(api.gate)
		done.Wait()
	})
}

// A request that panics ends with no answer, and the calls that waited for it do not take that for a token.
func TestCallsThatWaitedForARequestThatPanickedGetAFailureAndNoToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &tokenAPI{gate: make(chan struct{}), panics: true}
		tokens := newTestTokens(api, newFakeClock())
		var done sync.WaitGroup
		done.Go(func() {
			defer func() { _ = recover() }()
			_, _ = tokens.Token(t.Context(), "dashboards")
		})
		synctest.Wait()
		var token string
		var err error
		done.Go(func() { token, err = tokens.Token(t.Context(), "dashboards") })
		synctest.Wait()
		close(api.gate)
		done.Wait()

		if err == nil || token != "" {
			t.Errorf("Token = %q, %v, want a failure and no token from a request that fell over", token, err)
		}
	})
}
