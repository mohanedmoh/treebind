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
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const deliveryBody = `{"ref":"refs/heads/main"}`

func aDelivery() status.Delivery {
	return status.Delivery{
		Header: http.Header{"X-Hub-Signature-256": {"sha256=ab"}, "X-Github-Event": {"push"}},
		Body:   []byte(deliveryBody),
	}
}

func TestDeliverPostsTheDeliveryToTheAgentWithTheOperatorsToken(t *testing.T) {
	var got *http.Request
	var body string
	server := answering(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusAccepted)
	})
	tokens := &fakeTokens{token: testToken}

	answer, err := newTestClient(server, tokens).Deliver(context.Background(), testTarget, aDelivery())

	if err != nil || answer == nil || answer.Status != http.StatusAccepted {
		t.Fatalf("answer = %+v, error = %v, want the 202 of the agent", answer, err)
	}
	if got.Method != http.MethodPost || got.URL.Path != status.WebhookPath || got.URL.RawQuery != "" {
		t.Errorf("request = %s %s, want POST %s with no query", got.Method, got.URL, status.WebhookPath)
	}
	if got.Header.Get("Authorization") != "Bearer "+testToken {
		t.Errorf("Authorization = %q, want the token as a bearer token", got.Header.Get("Authorization"))
	}
	if got.Header.Get("X-Hub-Signature-256") != "sha256=ab" || got.Header.Get("X-Github-Event") != "push" {
		t.Errorf("headers = %v, want the headers of the delivery as they were", got.Header)
	}
	if body != deliveryBody || got.ContentLength != int64(len(deliveryBody)) {
		t.Errorf("body = %q of length %d, want the body of the delivery as it was", body, got.ContentLength)
	}
	if len(tokens.asked) != 1 || tokens.asked[0] != testAudience || len(tokens.forgotten) != 0 {
		t.Errorf("the token was asked for %v and dropped %v, want the audience of this Treebind, and kept", tokens.asked, tokens.forgotten)
	}
}

// The token of the operator is the only Authorization that goes: a header of that name that came with the delivery is not the operator's.
func TestDeliverSendsNoAuthorizationButTheOperatorsOwn(t *testing.T) {
	var got []string
	server := answering(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Authorization")
		w.WriteHeader(http.StatusAccepted)
	})
	delivery := aDelivery()
	delivery.Header.Set("Authorization", "Bearer from-the-caller")

	if _, err := newTestClient(server, &fakeTokens{token: testToken}).Deliver(context.Background(), testTarget, delivery); err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0] != "Bearer "+testToken {
		t.Errorf("Authorization = %v, want only the token of the operator", got)
	}
}

// The agent answers 401 for a token that it refuses, with the challenge that says so, and for a signature that is not right, with none.
// The first is the operator's to put right and the second is the Git host's to be told.
func TestDeliverTellsAnAgentThatRefusesTheTokenFromOneThatRefusesTheSignature(t *testing.T) {
	t.Run("the token", func(t *testing.T) {
		server := answering(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		})
		tokens := &fakeTokens{token: testToken}

		answer, err := newTestClient(server, tokens).Deliver(context.Background(), testTarget, aDelivery())

		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != KindTokenRefused || answer != nil {
			t.Fatalf("answer = %+v, error = %v, want the failure KindTokenRefused", answer, err)
		}
		if len(tokens.refused) != 1 || tokens.refused[0] != testToken {
			t.Errorf("the tokens dropped were %v, want the one that was refused", tokens.refused)
		}
	})
	t.Run("the signature", func(t *testing.T) {
		server := answering(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the signature is not right", http.StatusUnauthorized)
		})
		tokens := &fakeTokens{token: testToken}

		answer, err := newTestClient(server, tokens).Deliver(context.Background(), testTarget, aDelivery())

		if err != nil || answer == nil || answer.Status != http.StatusUnauthorized {
			t.Fatalf("answer = %+v, error = %v, want the 401 as an answer", answer, err)
		}
		if len(tokens.refused) != 0 {
			t.Errorf("the tokens dropped were %v, want none: the token was good", tokens.refused)
		}
	})
}

func TestDeliverGivesTheStatusAndTheRetryAfterOfTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
	}{
		{"standby", http.StatusServiceUnavailable, "30"},
		{"busy", http.StatusServiceUnavailable, "1"},
		{"ping", http.StatusOK, ""},
		{"ignored", http.StatusNoContent, ""},
		{"too large", http.StatusRequestEntityTooLarge, ""},
		{"not taken", http.StatusNotFound, ""},
		{"the secret", http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := answering(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
			})

			answer, err := newTestClient(server, &fakeTokens{token: testToken}).Deliver(context.Background(), testTarget, aDelivery())

			if err != nil || answer == nil || answer.Status != tc.status || answer.RetryAfter != tc.retryAfter {
				t.Errorf("answer = %+v, error = %v, want %d with Retry-After %q", answer, err, tc.status, tc.retryAfter)
			}
		})
	}
}

// A pod that answers in the place of an agent cannot send the token on: a redirect is an answer, and is not followed.
func TestDeliverDoesNotFollowARedirect(t *testing.T) {
	followed := false
	elsewhere := answering(t, func(http.ResponseWriter, *http.Request) { followed = true })
	server := answering(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})

	answer, err := newTestClient(server, &fakeTokens{token: testToken}).Deliver(context.Background(), testTarget, aDelivery())

	if err != nil || answer == nil || answer.Status != http.StatusTemporaryRedirect || followed {
		t.Errorf("answer = %+v, error = %v, followed = %v, want the 307 as an answer and no call elsewhere", answer, err, followed)
	}
}

func TestDeliverSaysWhyItCouldNotGetAnAnswer(t *testing.T) {
	t.Run("no token", func(t *testing.T) {
		server := answering(t, func(http.ResponseWriter, *http.Request) { t.Error("the agent was called with no token") })

		_, err := newTestClient(server, &fakeTokens{err: errors.New("the API server is away")}).Deliver(context.Background(), testTarget, aDelivery())

		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != KindTokenUnavailable {
			t.Errorf("error = %v, want KindTokenUnavailable", err)
		}
	})
	t.Run("nobody there", func(t *testing.T) {
		server := answering(t, func(http.ResponseWriter, *http.Request) {})
		client := newTestClient(server, &fakeTokens{token: testToken})
		server.Close()

		_, err := client.Deliver(context.Background(), testTarget, aDelivery())

		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != KindConnectionFailed {
			t.Errorf("error = %v, want KindConnectionFailed", err)
		}
	})
	t.Run("an address that names no pod", func(t *testing.T) {
		client := New(&fakeTokens{token: testToken})

		_, err := client.Deliver(context.Background(), Target{Namespace: "Not_A_Label", Name: grafanaName, Audience: testAudience}, aDelivery())

		if err == nil || strings.Contains(err.Error(), testToken) {
			t.Errorf("error = %v, want a refusal of the name", err)
		}
	})
	t.Run("the caller gave up while the token was asked for", func(t *testing.T) {
		server := answering(t, func(http.ResponseWriter, *http.Request) { t.Error("the agent was called with no token") })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := newTestClient(server, &fakeTokens{err: ctx.Err()}).Deliver(ctx, testTarget, aDelivery())

		var failure *Error
		if !errors.Is(err, context.Canceled) || errors.As(err, &failure) {
			t.Errorf("error = %v, want the cancellation as it is, and not a token that cannot be had", err)
		}
	})
	t.Run("the caller gave up", func(t *testing.T) {
		server := answering(t, func(http.ResponseWriter, *http.Request) {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := newTestClient(server, &fakeTokens{token: testToken}).Deliver(ctx, testTarget, aDelivery())

		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the cancellation as it is: it says nothing of the agent", err)
		}
	})
}
