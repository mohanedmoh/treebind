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

package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/status"
	"github.com/mohanedmoh/treebind/internal/agent/syncloop"
)

const (
	webhookSecret = "a-secret-of-the-test"
	// pushEvent is the event that a webhook delivery of the test says.
	pushEvent = "push"
	// webhookInterval is long enough that the phase of the first pull, which comes from the name of the Treebind, is minutes away, so
	// that a pull that begins before the test says so is one that the webhook asked for.
	webhookInterval = 100 * time.Hour
)

// withWebhook gives the agent a GitHub webhook whose secret is in a file, a puller that waits for the test, and a wall clock of
// the system, since the floor of a nudge needs the time. It returns the file, which the test may write again.
func withWebhook(t *testing.T, f *fakePuller, secret string) (func(*Options), string) {
	t.Helper()
	if phase := syncloop.Phase(testNS, testName, webhookInterval); phase < time.Hour {
		t.Fatalf("the phase of the test Treebind is %v, want an hour or more, so that the first pull does not come by itself", phase)
	}
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	change, _ := withPuller(f, nil)
	return func(o *Options) {
		change(o)
		o.SyncClock = nil
		o.Config.SyncInterval = webhookInterval
		o.Config.WebhookProvider = "GitHub"
		o.Config.WebhookSecretFile = file
		o.NudgeFloor = 50 * time.Millisecond
	}, file
}

// deliver posts a delivery of GitHub to the agent as the operator does, signed with the secret.
func (r *running) deliver(t *testing.T, event, secret, authorization string) (int, string) {
	t.Helper()
	const body = `{"ref":"refs/heads/release"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	request, err := http.NewRequest(http.MethodPost, r.url+status.WebhookPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Event", event)
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// noPull waits a while for a pull that must not begin.
func (f *fakePuller) noPull(t *testing.T) {
	t.Helper()
	select {
	case <-f.began:
		t.Fatal("a pull began")
	case <-time.After(300 * time.Millisecond):
	}
}

// waitsForTheLoop waits until the agent has made its checkout and its loop waits for the first pull, which is when a delivery is taken.
func waitsForTheLoop(t *testing.T, r *running) {
	t.Helper()
	eventually(t, "the checkout", func() bool {
		_, ok := checkoutCheck(t, r)
		return ok
	})
	eventually(t, "the loop to wait for the pull", func() bool {
		check, _ := pullCheck(t, r)
		return strings.Contains(check.Message, "the first pull is due in")
	})
}

func TestAPushThatIsSignedAsksForAPullAtOnce(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, webhookSecret)
	r := start(t, change)
	waitsForTheLoop(t, r)

	code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken)

	if code != http.StatusAccepted {
		t.Fatalf("the delivery was answered %d %q, want 202", code, body)
	}
	f.awaitBegun(t)
}

func TestADeliveryThatIsNotRightAsksForNoPull(t *testing.T) {
	for _, tc := range []struct {
		name          string
		event, secret string
		authorization string
		want          int
	}{
		{"a signature of another secret", pushEvent, "another-secret", "Bearer " + goodToken, http.StatusUnauthorized},
		{"a ping, which is answered", "ping", webhookSecret, "Bearer " + goodToken, http.StatusOK},
		{"an event that starts nothing", "issues", webhookSecret, "Bearer " + goodToken, http.StatusNoContent},
		{"a caller that is not the operator", pushEvent, webhookSecret, "Bearer other.token", http.StatusUnauthorized},
		{"a caller with no token", pushEvent, webhookSecret, "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePuller()
			change, _ := withWebhook(t, f, webhookSecret)
			r := start(t, change)
			waitsForTheLoop(t, r)

			if code, body := r.deliver(t, tc.event, tc.secret, tc.authorization); code != tc.want {
				t.Errorf("the delivery was answered %d %q, want %d", code, body, tc.want)
			}

			f.noPull(t)
		})
	}
}

func TestATreebindWithNoWebhookHasNoPathForADelivery(t *testing.T) {
	f := newFakePuller()
	change, _ := withPuller(f, &loopClock{})
	r := start(t, change)
	f.awaitBegun(t)

	if code, _ := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusNotFound {
		t.Errorf("the delivery was answered %d, want 404", code)
	}
}

// An agent that has no pull loop, because it waits for the writer lock or has not made its checkout, cannot pull, and says so, so that
// the host shows that the delivery did nothing.
func TestAnAgentThatDoesNotSyncYetSaysSo(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, webhookSecret)
	release := make(chan struct{})
	r := start(t, func(o *Options) {
		change(o)
		o.Checkout = func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return cloned(ctx, options)
		}
	})
	defer close(release)

	var code int
	eventually(t, "the agent to answer", func() bool {
		code, _ = r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken)
		return code != 0
	})

	if code != http.StatusServiceUnavailable {
		t.Errorf("the delivery was answered %d, want 503", code)
	}
}

// The secret is read at each delivery, so that a Secret that is changed is used by the next one with no restart.
func TestTheSecretIsReadAtEachDeliveryAndANewlineAtItsEndIsNotPartOfIt(t *testing.T) {
	f := newFakePuller()
	change, file := withWebhook(t, f, webhookSecret+"\n")
	r := start(t, change)
	waitsForTheLoop(t, r)

	if code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusAccepted {
		t.Fatalf("the delivery was answered %d %q, want 202: the newline that a file has at its end is not the secret's", code, body)
	}
	f.awaitBegun(t)
	f.answers <- upToDate(testCommit)

	if err := os.WriteFile(file, []byte("a-new-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusUnauthorized {
		t.Errorf("a delivery signed with the old secret was answered %d, want 401", code)
	}
	if code, body := r.deliver(t, pushEvent, "a-new-secret", "Bearer "+goodToken); code != http.StatusAccepted {
		t.Errorf("a delivery signed with the new secret was answered %d %q, want 202", code, body)
	}
	f.awaitBegun(t)
}

// A file that a person made on another system may end in a carriage return and a newline.
func TestACarriageReturnAtTheEndOfTheSecretIsNotPartOfItEither(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, webhookSecret+"\r\n")
	r := start(t, change)
	waitsForTheLoop(t, r)

	if code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusAccepted {
		t.Fatalf("the delivery was answered %d %q, want 202", code, body)
	}
	f.awaitBegun(t)
	f.answers <- upToDate(testCommit)
}

func TestASecretThatCannotBeReadIsNotTakenForAnEmptyOne(t *testing.T) {
	f := newFakePuller()
	change, file := withWebhook(t, f, webhookSecret)
	r := start(t, change)
	waitsForTheLoop(t, r)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	code, body := r.deliver(t, pushEvent, "", "Bearer "+goodToken)

	if code != http.StatusInternalServerError || strings.Contains(body, file) {
		t.Errorf("the delivery was answered %d %q, want 500 that does not say where the file is", code, body)
	}
	f.noPull(t)
}

// A secret that is empty, which is a Secret key with no value, is said in the log as one that cannot be read is, and not only answered.
func TestASecretThatIsEmptyIsAnsweredAndSaidInTheLog(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, "\n")
	r := start(t, change)
	waitsForTheLoop(t, r)

	code, body := r.deliver(t, pushEvent, "", "Bearer "+goodToken)

	if code != http.StatusInternalServerError {
		t.Errorf("the delivery was answered %d %q, want 500", code, body)
	}
	r.waitForLog(t, "the secret of the webhook cannot be used")
	f.noPull(t)
}

// Pushes that come one after the other are pulls one after the other, with the floor between them, and the loop goes on.
func TestPushesThatComeOneAfterTheOtherArePullsOneAfterTheOther(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, webhookSecret)
	r := start(t, change)
	waitsForTheLoop(t, r)

	for range 3 {
		if code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusAccepted {
			t.Fatalf("the delivery was answered %d %q, want 202", code, body)
		}
		f.awaitBegun(t)
		f.answers <- upToDate(testCommit)
		time.Sleep(100 * time.Millisecond)
	}
}

// Pushes that come while a pull is made are one pull more, and none of them waits for the loop, which does not take them while it pulls.
func TestPushesThatComeWhileAPullIsMadeAreOnePullMoreAndNoneWaitsForTheLoop(t *testing.T) {
	f := newFakePuller()
	change, _ := withWebhook(t, f, webhookSecret)
	r := start(t, change)
	waitsForTheLoop(t, r)

	if code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusAccepted {
		t.Fatalf("the first delivery was answered %d %q, want 202", code, body)
	}
	f.awaitBegun(t)
	for range 3 {
		if code, body := r.deliver(t, pushEvent, webhookSecret, "Bearer "+goodToken); code != http.StatusAccepted {
			t.Fatalf("a delivery while the pull is made was answered %d %q, want 202 at once", code, body)
		}
	}
	f.answers <- upToDate(testCommit)

	f.awaitBegun(t)
	f.answers <- upToDate(testCommit)
	f.noPull(t)
}
