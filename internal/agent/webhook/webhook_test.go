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

package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
)

// The test vector of the documentation of GitHub for the signature of a delivery.
const (
	docSecret    = "It's a Secret to Everybody"
	docBody      = "Hello, World!"
	docSignature = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"

	// gitlabPushEvent is the one event that GitLab takes.
	gitlabPushEvent = "Push Hook"
	issuesEvent     = "issues"
)

func signed(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func header(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}
	return h
}

func TestTheSignatureOfTheDocumentationOfGitHubIsAccepted(t *testing.T) {
	h := header("X-Hub-Signature-256", docSignature, "X-GitHub-Event", "push")

	kind, err := Verify(GitHub, []byte(docSecret), h, []byte(docBody))

	if err != nil || kind != Push {
		t.Errorf("Verify = %q, %v, want a push", kind, err)
	}
}

func TestADeliveryIsVerifiedByTheRulesOfItsProvider(t *testing.T) {
	const body = `{"ref":"refs/heads/main"}`
	const secret = "s3cret"
	mac := signed(secret, body)
	for _, tc := range []struct {
		name     string
		provider Provider
		header   http.Header
		want     Kind
		err      error
	}{
		{"GitHub push", GitHub, header("X-Hub-Signature-256", "sha256="+mac, "X-GitHub-Event", "push"), Push, nil},
		{"GitHub ping", GitHub, header("X-Hub-Signature-256", "sha256="+mac, "X-GitHub-Event", "ping"), Ping, nil},
		{"GitHub other event", GitHub, header("X-Hub-Signature-256", "sha256="+mac, "X-GitHub-Event", "issues"), "", ErrIgnored},
		{"GitHub wrong secret", GitHub, header("X-Hub-Signature-256", "sha256="+signed("other", body), "X-GitHub-Event", "push"), "", ErrSignature},
		{"GitHub no signature", GitHub, header("X-GitHub-Event", "push"), "", ErrSignature},
		{"GitHub signature without its prefix", GitHub, header("X-Hub-Signature-256", mac, "X-GitHub-Event", "push"), "", ErrSignature},
		{"GitHub the old sha1 header only", GitHub, header("X-Hub-Signature", "sha1="+mac, "X-GitHub-Event", "push"), "", ErrSignature},
		{"GitHub signature that is not hex", GitHub, header("X-Hub-Signature-256", "sha256=zz", "X-GitHub-Event", "push"), "", ErrSignature},
		{"GitHub two signatures", GitHub, header("X-Hub-Signature-256", "sha256="+mac, "X-Hub-Signature-256", "sha256="+mac, "X-GitHub-Event", "push"), "", ErrSignature},
		{"Gitea push", Gitea, header("X-Gitea-Signature", mac, "X-Gitea-Event", "push"), Push, nil},
		{"Gitea other event", Gitea, header("X-Gitea-Signature", mac, "X-Gitea-Event", "issues"), "", ErrIgnored},
		{"Gitea wrong secret", Gitea, header("X-Gitea-Signature", signed("other", body), "X-Gitea-Event", "push"), "", ErrSignature},
		{"Gitea no signature", Gitea, header("X-Gitea-Event", "push"), "", ErrSignature},
		{"Gitea ping, which it does not send", Gitea, header("X-Gitea-Signature", mac, "X-Gitea-Event", "ping"), "", ErrIgnored},
		{"GitHub in the words of GitLab", GitHub, header("X-Hub-Signature-256", "sha256="+mac, "X-GitHub-Event", "Push Hook"), "", ErrIgnored},
		{"GitLab in the words of GitHub", GitLab, header("X-Gitlab-Token", secret, "X-Gitlab-Event", "push"), "", ErrIgnored},
		{"GitLab ping, which it does not send", GitLab, header("X-Gitlab-Token", secret, "X-Gitlab-Event", "ping"), "", ErrIgnored},
		{"GitLab push", GitLab, header("X-Gitlab-Token", secret, "X-Gitlab-Event", "Push Hook"), Push, nil},
		{"GitLab tag push", GitLab, header("X-Gitlab-Token", secret, "X-Gitlab-Event", "Tag Push Hook"), "", ErrIgnored},
		{"GitLab wrong token", GitLab, header("X-Gitlab-Token", "other", "X-Gitlab-Event", "Push Hook"), "", ErrSignature},
		{"GitLab no token", GitLab, header("X-Gitlab-Event", "Push Hook"), "", ErrSignature},
		{"GitLab two tokens", GitLab, header("X-Gitlab-Token", secret, "X-Gitlab-Token", secret, "X-Gitlab-Event", "Push Hook"), "", ErrSignature},
		{"GitLab a token that begins with the secret", GitLab, header("X-Gitlab-Token", secret+"x", "X-Gitlab-Event", "Push Hook"), "", ErrSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, err := Verify(tc.provider, []byte(secret), tc.header, []byte(body))
			if !errors.Is(err, tc.err) || kind != tc.want {
				t.Errorf("Verify = %q, %v, want %q, %v", kind, err, tc.want, tc.err)
			}
		})
	}
}

// What a delivery says is not looked at before its signature is right, so that a caller that cannot sign learns nothing of the events
// that start a pull.
func TestTheEventIsNotLookedAtBeforeTheSignatureIsRight(t *testing.T) {
	for _, provider := range []Provider{GitHub, GitLab, Gitea} {
		_, err := Verify(provider, []byte("s3cret"), header("X-GitHub-Event", "issues", "X-Gitea-Event", "issues", "X-Gitlab-Event", "Issue Hook"), []byte("{}"))
		if !errors.Is(err, ErrSignature) {
			t.Errorf("%s: error = %v, want the signature, which comes first", provider, err)
		}
	}
}

func TestADeliveryIsNotVerifiedWithNoSecretOrANoProvider(t *testing.T) {
	h := header("X-Hub-Signature-256", "sha256="+signed("", "{}"), "X-GitHub-Event", "push")
	if _, err := Verify(GitHub, nil, h, []byte("{}")); !errors.Is(err, ErrNoSecret) {
		t.Errorf("error = %v, want %v: a signature with a key of nothing is no signature", err, ErrNoSecret)
	}
	if _, err := Verify("Bitbucket", []byte("s3cret"), h, []byte("{}")); !errors.Is(err, ErrProvider) {
		t.Errorf("error = %v, want %v", err, ErrProvider)
	}
}

func TestTheBodyIsPartOfTheSignature(t *testing.T) {
	h := header("X-Hub-Signature-256", docSignature, "X-GitHub-Event", "push")
	if _, err := Verify(GitHub, []byte(docSecret), h, []byte(docBody+" ")); !errors.Is(err, ErrSignature) {
		t.Errorf("error = %v, want the signature of another body to be refused", err)
	}
}

func TestTheProvidersAreThree(t *testing.T) {
	if got := Providers(); len(got) != 3 || got[0] != GitHub || got[1] != GitLab || got[2] != Gitea {
		t.Errorf("Providers = %v, want GitHub, GitLab and Gitea", got)
	}
}

// The receiver of the operator reads the same names as the agent does, from this table, so that the two cannot differ.
func TestTheHeadersAndTheEventsOfAProviderAreTheOnesThatVerifyReads(t *testing.T) {
	for _, tc := range []struct {
		provider       Provider
		signature      string
		event          string
		takes, doesNot []string
	}{
		{GitHub, "X-Hub-Signature-256", "X-GitHub-Event", []string{string(Push), string(Ping)}, []string{issuesEvent, gitlabPushEvent, ""}},
		{Gitea, "X-Gitea-Signature", "X-Gitea-Event", []string{string(Push)}, []string{string(Ping), issuesEvent, gitlabPushEvent, ""}},
		{GitLab, "X-Gitlab-Token", "X-Gitlab-Event", []string{gitlabPushEvent}, []string{string(Push), string(Ping), "Tag Push Hook", ""}},
	} {
		if got := SignatureHeader(tc.provider); got != tc.signature {
			t.Errorf("%s: SignatureHeader = %q, want %q", tc.provider, got, tc.signature)
		}
		if got := EventHeader(tc.provider); got != tc.event {
			t.Errorf("%s: EventHeader = %q, want %q", tc.provider, got, tc.event)
		}
		for _, event := range tc.takes {
			if !Takes(tc.provider, event) {
				t.Errorf("%s: Takes(%q) = false, want true", tc.provider, event)
			}
		}
		for _, event := range tc.doesNot {
			if Takes(tc.provider, event) {
				t.Errorf("%s: Takes(%q) = true, want false", tc.provider, event)
			}
		}
	}
	if SignatureHeader("Bitbucket") != "" || EventHeader("Bitbucket") != "" || Takes("Bitbucket", "push") {
		t.Error("a provider that is not known has a header or takes an event")
	}
}

// What Takes says is what Verify answers with a delivery that is signed: a push or a ping when it takes the event, and ErrIgnored when
// it does not.
func TestTakesAndVerifyAgreeOnWhichEventsAreTaken(t *testing.T) {
	const secret = "s3cret"
	for _, provider := range Providers() {
		for _, event := range []string{"push", "ping", "Push Hook", "Tag Push Hook", "issues"} {
			h := http.Header{}
			h.Set(EventHeader(provider), event)
			if provider == GitLab {
				h.Set(SignatureHeader(provider), secret)
			} else {
				prefix := ""
				if provider == GitHub {
					prefix = "sha256="
				}
				h.Set(SignatureHeader(provider), prefix+signed(secret, "{}"))
			}

			_, err := Verify(provider, []byte(secret), h, []byte("{}"))

			if taken := !errors.Is(err, ErrIgnored); taken != Takes(provider, event) || (err != nil && taken) {
				t.Errorf("%s %q: Verify error = %v, Takes = %v", provider, event, err, Takes(provider, event))
			}
		}
	}
}
