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

// Package webhook checks a delivery of the webhook of a Git host, which the operator forwards to the agent of the Treebind, and says
// what it is (docs/adr/0087). The operator never reads the Secret that the host signs with, so the check is here, in the agent, which
// has the Secret mounted. A delivery only says that something changed: nothing in its body is read, and a verified push is a reason to
// pull, which is all that the agent does with it.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// Provider is the Git host that signs the deliveries.
type Provider string

const (
	// GitHub signs the body with HMAC-SHA256 in X-Hub-Signature-256 and says the event in X-GitHub-Event.
	GitHub Provider = "GitHub"
	// GitLab sends the secret as it is in X-Gitlab-Token, which is no signature of the body, and says the event in X-Gitlab-Event.
	GitLab Provider = "GitLab"
	// Gitea signs the body with HMAC-SHA256 in X-Gitea-Signature and says the event in X-Gitea-Event. Forgejo does the same.
	Gitea Provider = "Gitea"
)

// Providers lists the providers that are known, in the order of the API.
func Providers() []Provider { return []Provider{GitHub, GitLab, Gitea} }

// Kind is what a delivery that is right says.
type Kind string

const (
	// Push says that a branch of the repository changed, and is a reason to pull.
	Push Kind = "push"
	// Ping is the delivery that a host sends when the webhook is made or tried, and is answered and does nothing.
	Ping Kind = "ping"
)

var (
	// ErrSignature is the failure of a delivery that has no signature or token, has more than one, or has one that is not the
	// secret's: the same whichever it is, so that a caller learns nothing of why.
	ErrSignature = errors.New("the signature of the delivery is not right")
	// ErrIgnored is the failure of a delivery that is right and is of an event that does not start a pull.
	ErrIgnored = errors.New("the event of the delivery does not start a pull")
	// ErrNoSecret is the failure of a Treebind whose secret is empty: nothing is verified with a key of nothing.
	ErrNoSecret = errors.New("the secret of the webhook is empty")
	// ErrProvider is the failure of a provider that is not known.
	ErrProvider = errors.New("the provider of the webhook is not known")
	// ErrNotTaken is what an agent says of a Treebind that takes no webhook.
	ErrNotTaken = errors.New("the Treebind takes no webhook")
	// ErrStandby is what an agent says when it has no pull loop to nudge: it waits for the writer lock, or has not made its checkout
	// yet. The delivery is not lost to the Treebind, which polls.
	ErrStandby = errors.New("the agent is not syncing")
)

// Verify checks the delivery of the provider, given the headers and the body as they came, against the secret, and says what it is.
// The signature is checked before anything else of the delivery is looked at, in a time that does not depend on how much of it is
// right.
func Verify(provider Provider, secret []byte, header http.Header, body []byte) (Kind, error) {
	if !knownProvider(provider) {
		return "", ErrProvider
	}
	if len(secret) == 0 {
		return "", ErrNoSecret
	}
	signature, event := only(header, SignatureHeader(provider)), only(header, EventHeader(provider))
	var rightSignature bool
	switch provider {
	case GitHub:
		rightSignature = signedBy(secret, body, signature, "sha256=")
	case Gitea:
		rightSignature = signedBy(secret, body, signature, "")
	case GitLab:
		rightSignature = signature != "" && sameSecret([]byte(signature), secret)
	}
	if !rightSignature {
		return "", ErrSignature
	}
	switch {
	case !Takes(provider, event):
		return "", ErrIgnored
	case event == "ping":
		return Ping, nil
	}
	return Push, nil
}

// SignatureHeader is the header that the provider puts the signature of the body, or for GitLab the token, in. It is nothing for a
// provider that is not known.
func SignatureHeader(provider Provider) string {
	switch provider {
	case GitHub:
		return "X-Hub-Signature-256"
	case Gitea:
		return "X-Gitea-Signature"
	case GitLab:
		return "X-Gitlab-Token"
	}
	return ""
}

// EventHeader is the header that the provider says the event of the delivery in. It is nothing for a provider that is not known.
func EventHeader(provider Provider) string {
	switch provider {
	case GitHub:
		return "X-GitHub-Event"
	case Gitea:
		return "X-Gitea-Event"
	case GitLab:
		return "X-Gitlab-Event"
	}
	return ""
}

// Takes says whether a delivery of the event, as the provider names it in EventHeader, is one that the agent takes: a push, which asks
// for a pull, and the ping that GitHub sends when a webhook is made, which is told that it is there. Every other event is one that starts
// nothing. It does not say that the delivery is signed.
func Takes(provider Provider, event string) bool {
	switch provider {
	case GitHub:
		return event == "push" || event == "ping"
	case Gitea:
		return event == "push"
	case GitLab:
		return event == "Push Hook"
	}
	return false
}

func knownProvider(provider Provider) bool { return slices.Contains(Providers(), provider) }

// only is the value of a header that is there once, and nothing for a header that is not there or is there more than once.
func only(header http.Header, name string) string {
	values := header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// signedBy says whether the value is the prefix and the hex of the HMAC-SHA256 of the body with the secret as the key.
func signedBy(secret, body []byte, value, prefix string) bool {
	hexed, found := strings.CutPrefix(value, prefix)
	if !found {
		return false
	}
	got, err := hex.DecodeString(hexed)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// sameSecret compares a token with the secret in a time that does not depend on where they differ, nor on how long the token is.
func sameSecret(token, secret []byte) bool {
	a, b := sha256.Sum256(token), sha256.Sum256(secret)
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}
