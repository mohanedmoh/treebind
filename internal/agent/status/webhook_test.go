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

package status

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/webhook"
)

// delivered is what a test of the webhook endpoint saw the handler give its function.
type delivered struct {
	calls  int
	header http.Header
	body   string
}

// webhookHandler is a handler with a webhook function that records the delivery and answers as the test says.
func webhookHandler(kind webhook.Kind, err error) (*Handler, *delivered) {
	got := &delivered{}
	handler := newHandler(onlyGoodToken)
	handler.Webhook = func(d Delivery) (webhook.Kind, error) {
		got.calls++
		got.header, got.body = d.Header, string(d.Body)
		return kind, err
	}
	return handler, got
}

func post(handler *Handler, path, body string, headers map[string]string, authorization ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for _, value := range authorization {
		r.Header.Add("Authorization", value)
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestADeliveryOfTheOperatorIsGivenWithItsHeadersAndItsBodyAsTheyCame(t *testing.T) {
	handler, got := webhookHandler(webhook.Push, nil)

	w := post(handler, WebhookPath, `{"ref":"refs/heads/main"}`, map[string]string{"X-Hub-Signature-256": "sha256=ab"}, "Bearer "+goodToken)

	if w.Code != http.StatusAccepted {
		t.Errorf("status %d, want 202 for a push", w.Code)
	}
	if got.calls != 1 || got.body != `{"ref":"refs/heads/main"}` || got.header.Get("X-Hub-Signature-256") != "sha256=ab" {
		t.Errorf("the function was given %+v, want the body and the headers as they came, once", got)
	}
	if got.header.Get("Authorization") != "" {
		t.Error("the function was given the token of the operator, which is not for it")
	}
}

// failsWhenRead is the body of a request that must not be read.
type failsWhenRead struct{ t *testing.T }

func (f failsWhenRead) Read([]byte) (int, error) {
	f.t.Error("the body was read")
	return 0, errors.New("the body was read")
}

// A caller that is not the operator costs the agent nothing of its body: it is not read before the token is accepted.
func TestTheBodyOfACallerThatIsNotTheOperatorIsNotRead(t *testing.T) {
	for _, authorization := range []string{"", "Bearer other.token"} {
		handler, got := webhookHandler(webhook.Push, nil)
		r := httptest.NewRequest(http.MethodPost, WebhookPath, failsWhenRead{t})
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, r)

		if w.Code != http.StatusUnauthorized || got.calls != 0 {
			t.Errorf("authorization %q: status %d, %d calls, want 401 and none", authorization, w.Code, got.calls)
		}
	}
}

func TestWhatTheAgentDoesWithADeliveryIsAnswered(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind webhook.Kind
		err  error
		want int
	}{
		{"a push", webhook.Push, nil, http.StatusAccepted},
		{"a ping", webhook.Ping, nil, http.StatusOK},
		{"a signature that is not right", "", webhook.ErrSignature, http.StatusUnauthorized},
		{"an event that does not start a pull", "", webhook.ErrIgnored, http.StatusNoContent},
		{"an agent that does not sync yet", "", webhook.ErrStandby, http.StatusServiceUnavailable},
		{"a Treebind that takes no webhook", "", webhook.ErrNotTaken, http.StatusNotFound},
		{"a secret that is empty", "", webhook.ErrNoSecret, http.StatusInternalServerError},
		{"a secret that cannot be read", "", errors.New("open /etc/treebind/webhook/secret: no such file"), http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _ := webhookHandler(tc.kind, tc.err)

			w := post(handler, WebhookPath, "{}", nil, "Bearer "+goodToken)

			if w.Code != tc.want {
				t.Errorf("status %d, want %d", w.Code, tc.want)
			}
			if strings.Contains(w.Body.String(), "/etc/treebind") {
				t.Errorf("the answer is %q, which says a path of the pod to whoever asked", w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
			}
		})
	}
}

// An agent that does not sync yet says when the operator may come back, so that the delivery is not asked again at once.
func TestAnAgentThatDoesNotSyncYetAsksToBeAskedAgainLater(t *testing.T) {
	handler, _ := webhookHandler("", webhook.ErrStandby)

	w := post(handler, WebhookPath, "{}", nil, "Bearer "+goodToken)

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "30" {
		t.Errorf("status %d with Retry-After %q, want 503 and 30", w.Code, w.Header().Get("Retry-After"))
	}
}

// The operator is the only caller: a delivery with no token or a token that is not accepted is refused before the signature is looked
// at, and the function is never called.
func TestADeliveryFromACallerThatIsNotTheOperatorIsRefusedBeforeItIsLookedAt(t *testing.T) {
	for _, authorization := range [][]string{nil, {"Bearer other.token"}, {"Basic " + goodToken}, {"Bearer " + goodToken, "Bearer " + goodToken}} {
		handler, got := webhookHandler(webhook.Push, nil)

		w := post(handler, WebhookPath, "{}", nil, authorization...)

		if w.Code != http.StatusUnauthorized || got.calls != 0 {
			t.Errorf("%v: status %d with %d calls, want 401 and none", authorization, w.Code, got.calls)
		}
	}
}

func TestADeliveryIsOnlyAPost(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete} {
		handler, got := webhookHandler(webhook.Push, nil)
		r := httptest.NewRequest(method, WebhookPath, nil)
		r.Header.Set("Authorization", "Bearer "+goodToken)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, r)

		if w.Code != http.StatusMethodNotAllowed || got.calls != 0 || w.Header().Get("Allow") != "POST" {
			t.Errorf("%s: status %d, Allow %q, %d calls, want 405 for POST only and none", method, w.Code, w.Header().Get("Allow"), got.calls)
		}
	}
}

func TestAReportIsStillOnlyAGetOrAHead(t *testing.T) {
	handler, got := webhookHandler(webhook.Push, nil)

	if w := post(handler, Path, "{}", nil, "Bearer "+goodToken); w.Code != http.StatusMethodNotAllowed || got.calls != 0 {
		t.Errorf("POST to the report: status %d with %d calls, want 405 and none", w.Code, got.calls)
	}
}

func TestADeliveryBeyondTheLimitIsRefusedAndNotGiven(t *testing.T) {
	handler, got := webhookHandler(webhook.Push, nil)

	w := post(handler, WebhookPath, strings.Repeat("x", MaxDeliveryBytes+1), nil, "Bearer "+goodToken)

	if w.Code != http.StatusRequestEntityTooLarge || got.calls != 0 {
		t.Errorf("status %d with %d calls, want 413 and none", w.Code, got.calls)
	}
	handler, got = webhookHandler(webhook.Push, nil)
	if w := post(handler, WebhookPath, strings.Repeat("x", MaxDeliveryBytes), nil, "Bearer "+goodToken); w.Code != http.StatusAccepted || got.calls != 1 {
		t.Errorf("a body of exactly the limit: status %d with %d calls, want it taken", w.Code, got.calls)
	}
}

// With no function, the agent takes no webhook, and the path is not there: as for anyone who does not know it.
func TestWithNoWebhookTheDeliveryPathIsNotFound(t *testing.T) {
	handler := newHandler(onlyGoodToken)

	w := post(handler, WebhookPath, "{}", nil, "Bearer "+goodToken)

	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", w.Code)
	}
}

func TestTheDeliveryPathIsComparedAsItWasSent(t *testing.T) {
	handler, got := webhookHandler(webhook.Push, nil)

	for _, path := range []string{"//v1/webhook", "/v1/webhook/", "/v1/%77ebhook", "/V1/webhook"} {
		if w := post(handler, path, "{}", nil, "Bearer "+goodToken); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}
	if got.calls != 0 {
		t.Errorf("%d calls, want none", got.calls)
	}
}

func TestTheRoutesTakeTheDeliveryPathToTheHandler(t *testing.T) {
	handler, got := webhookHandler(webhook.Push, nil)
	routes := Routes(handler, func() bool { return true }, func() bool { return true })
	r := httptest.NewRequest(http.MethodPost, WebhookPath, strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+goodToken)
	w := httptest.NewRecorder()

	routes.ServeHTTP(w, r)

	if w.Code != http.StatusAccepted || got.calls != 1 {
		t.Errorf("status %d with %d calls, want the delivery taken", w.Code, got.calls)
	}
}
