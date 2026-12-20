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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/agent/webhook"
	"github.com/mohanedmoh/treebind/internal/statusclient"
	"github.com/mohanedmoh/treebind/internal/webhookreceiver"
)

// The receiver, the client of the operator and the endpoint of the agent are each tested alone. This puts the real ones against each
// other, with a Git host's delivery in at one end and the agent's check of its signature at the other, so that what one says in a
// status, a header or a path is what the next reads. Nothing here is a cluster: the agent's side is its own handler and the checks of
// package webhook, the operator's token is a string that the handler accepts, and the pods are addressed by the test.
const (
	contractToken  = "operator-token-of-the-test"
	contractSecret = "the secret of the webhook"
	contractBody   = `{"ref":"refs/heads/main","commits":[]}`
)

type onlyToken string

func (o onlyToken) Verify(token string) error {
	if token != string(o) {
		return errors.New("not the token")
	}
	return nil
}

// contract is the agent's side: its handler, and what its webhook function was given.
type contract struct {
	mu       sync.Mutex
	handled  []status.Delivery
	standby  bool
	tokens   *fakeAudienceTokens
	receiver *webhookreceiver.Receiver
}

func newContract(t *testing.T, agentToken string) *contract {
	t.Helper()
	c := &contract{}
	handler := status.NewHandler(func() status.Report { return status.Report{} }, onlyToken(agentToken))
	handler.Webhook = func(d status.Delivery) (webhook.Kind, error) {
		c.mu.Lock()
		c.handled = append(c.handled, d)
		standby := c.standby
		c.mu.Unlock()
		kind, err := webhook.Verify(webhook.GitHub, []byte(contractSecret), d.Header, d.Body)
		if err == nil && kind == webhook.Push && standby {
			return "", webhook.ErrStandby
		}
		return kind, err
	}
	agent := httptest.NewServer(handler)
	t.Cleanup(agent.Close)

	c.tokens = &fakeAudienceTokens{token: contractToken}
	agents := statusclient.New(c.tokens)
	agents.Address = func(statusclient.Target) (string, error) { return strings.TrimPrefix(agent.URL, "http://"), nil }

	treebind := newTreebind(testTreebindName)
	treebind.Spec.Repository.Webhook = &treebindv1alpha1.WebhookSpec{
		Provider: treebindv1alpha1.WebhookProviderGitHub, SecretRef: treebindv1alpha1.KeySelector{Name: "webhook", Key: "secret"},
	}
	c.receiver = &webhookreceiver.Receiver{
		Reader:    fake.NewClientBuilder().WithScheme(testScheme).WithObjects(treebind).Build(),
		Forwarder: &WebhookForwarder{Agents: agents},
	}
	return c
}

// fakeAudienceTokens gives one token for any audience.
type fakeAudienceTokens struct {
	mu        sync.Mutex
	token     string
	forgotten []string
}

func (f *fakeAudienceTokens) Token(context.Context, string) (string, error) { return f.token, nil }

func (f *fakeAudienceTokens) Forget(_, token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgotten = append(f.forgotten, token)
}

func (c *contract) deliver(event, secret string) *httptest.ResponseRecorder {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(contractBody))
	path := webhookreceiver.PathPrefix + newTreebind(testTreebindName).Namespace + "/" + testTreebindName
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(contractBody))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-GitHub-Event", event)
	w := httptest.NewRecorder()
	c.receiver.ServeHTTP(w, r)
	return w
}

func (c *contract) agentSaw() []status.Delivery {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]status.Delivery(nil), c.handled...)
}

func TestASignedPushGoesFromTheGitHostThroughTheOperatorToTheAgentAndIsTakenThere(t *testing.T) {
	c := newContract(t, contractToken)

	w := c.deliver("push", contractSecret)

	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202 from the agent", w.Code)
	}
	saw := c.agentSaw()
	if len(saw) != 1 || string(saw[0].Body) != contractBody || saw[0].Header.Get("Authorization") != "" {
		t.Errorf("the agent saw %+v, want the body as it came, and the token of the operator not handed to what checks it", saw)
	}
}

func TestAPingIsTakenAndAnEventThatStartsNothingIsNotGivenToTheAgent(t *testing.T) {
	c := newContract(t, contractToken)

	if w := c.deliver("ping", contractSecret); w.Code != http.StatusOK {
		t.Errorf("a ping: status %d, want 200", w.Code)
	}
	if w := c.deliver("issues", contractSecret); w.Code != http.StatusNoContent {
		t.Errorf("an issue: status %d, want 204", w.Code)
	}
	if n := len(c.agentSaw()); n != 1 {
		t.Errorf("the agent was given %d deliveries, want the ping only: an event that starts nothing is not worth a call", n)
	}
}

// What the agent says of a signature that is not right is what the Git host reads in its delivery log.
func TestASignatureOfAnotherSecretIsRefusedByTheAgentAndTheGitHostIsToldSo(t *testing.T) {
	c := newContract(t, contractToken)

	w := c.deliver("push", "another secret")

	if w.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", w.Code)
	}
}

// An agent that does not accept the token of the operator is not a signature that is wrong: the Git host is told that the operator could
// not give the delivery, and the token is dropped so that the next call asks for another.
func TestAnAgentThatRefusesTheTokenOfTheOperatorIsNotASignatureThatIsWrong(t *testing.T) {
	c := newContract(t, "another token than the operator's")

	w := c.deliver("push", contractSecret)

	if w.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502: the operator's to put right", w.Code)
	}
	if n := len(c.agentSaw()); n != 0 {
		t.Errorf("the agent was given %d deliveries, want none: it refused the caller", n)
	}
	if len(c.tokens.forgotten) != 1 || c.tokens.forgotten[0] != contractToken {
		t.Errorf("the tokens dropped were %v, want the one that was refused", c.tokens.forgotten)
	}
}

func TestAnAgentThatDoesNotSyncYetIsToldToTheGitHostWithWhenToComeBack(t *testing.T) {
	c := newContract(t, contractToken)
	c.standby = true

	w := c.deliver("push", contractSecret)

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "30" {
		t.Errorf("status %d with Retry-After %q, want 503 and 30", w.Code, w.Header().Get("Retry-After"))
	}
}
