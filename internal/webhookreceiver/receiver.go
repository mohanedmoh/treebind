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

// Package webhookreceiver takes the deliveries of the webhook of a Git host in the operator and gives them to the agent of the
// Treebind they are for (docs/adr/0087, docs/adr/0088). The operator never reads a Secret, so it cannot check a signature: the agent
// does, with the secret that is mounted in its pod, and asks its own loop for a pull. What the receiver does is what costs the Git
// host nothing and the agent little: it finds the Treebind from the path and refuses what cannot be a delivery for it, it limits how
// many it forwards, and it gives the answer of the agent back, so that the delivery log of the Git host says what happened.
//
// It speaks plain HTTP. TLS ends at the ingress or the gateway of the cluster, which is where the Git host calls.
package webhookreceiver

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/status"
	"github.com/treebind/treebind/internal/agent/webhook"
)

const (
	// PathPrefix is where a delivery goes: PathPrefix, the namespace of the Treebind, a slash and its name. No payload is read to find
	// the Treebind, so that a caller that has not signed anything cannot make the receiver look at more than a name.
	PathPrefix = "/v1/webhooks/"

	// MaxBodyBytes is the largest body that is read: the one that the agent takes (status.MaxDeliveryBytes). A larger one is refused
	// with 413, and the poll of the agent covers what it would have said.
	MaxBodyBytes = status.MaxDeliveryBytes

	// The limits when a Receiver is given none. A Treebind is given a delivery every 10 seconds with a burst of 3, which is far
	// above what a Git host sends for one repository and below what a caller that is forging them can make cost, and the receiver in
	// all is given 10 a second with a burst of 50. A delivery that is limited is one that the poll covers.
	defaultTreebindEvery = 10 * time.Second
	defaultTreebindBurst = 3
	defaultGlobalEvery   = 100 * time.Millisecond
	defaultGlobalBurst   = 50
	// defaultMaxInFlight is how many deliveries are read and forwarded at once: a body each, and a call each of the agent, which
	// takes 32 of them in all with the polls of the status (status.MaxInFlight).
	defaultMaxInFlight = 32
)

// The results that the receiver counts, one for each request that it answers.
const (
	// ResultAccepted is a delivery that the agent took: a push that asked for a pull, or the ping of a host.
	ResultAccepted = "accepted"
	// ResultIgnored is a delivery of an event that starts nothing, such as the push of a tag in GitLab, or one for a Treebind that
	// is suspended.
	ResultIgnored = "ignored"
	// ResultRefused is a delivery that has no signature, has a body that is too large, or has a signature that the agent says is not
	// right.
	ResultRefused = "refused"
	// ResultLimited is a delivery that was not forwarded because the Treebind, or the receiver, has had its share.
	ResultLimited = "limited"
	// ResultUnknown is a path that names no Treebind that takes a webhook.
	ResultUnknown = "unknown"
	// ResultFailed is a delivery that the agent could not take: no agent that answered, one that does not sync yet, a token that it
	// refused.
	ResultFailed = "failed"
)

// Answer is what the receiver says to the Git host of a delivery that was forwarded: the status that the agent's answer is told as,
// and the Retry-After of it, in seconds, when there is one.
type Answer struct {
	Status     int
	RetryAfter string
}

// Forwarder gives a delivery to the agent of the Treebind, or to the agents of the pods of the application when it runs in them, and
// says what the Git host is to be told. It never fails: what went wrong is a status of the answer.
type Forwarder interface {
	Forward(ctx context.Context, treebind *treebindv1alpha1.Treebind, delivery status.Delivery) Answer
}

// Receiver is the handler of the deliveries.
type Receiver struct {
	// Reader reads the Treebinds, from the cache of the manager. A path that Reader says no Treebind for is one that names none.
	Reader client.Reader
	// Forwarder gives the delivery to the agent.
	Forwarder Forwarder
	// Record is called once for each request that is answered, with the result of it. It may be nil.
	Record func(result string)
	// Now is the clock of the limits. It defaults to time.Now.
	Now func() time.Time

	// TreebindEvery and TreebindBurst are how often a Treebind is given a delivery and how many it may be given at once, and
	// GlobalEvery and GlobalBurst the same for the receiver in all. MaxInFlight is how many deliveries are read and forwarded at once.
	// A zero is the default.
	TreebindEvery time.Duration
	TreebindBurst int
	GlobalEvery   time.Duration
	GlobalBurst   int
	MaxInFlight   int

	once     sync.Once
	inFlight chan struct{}
	mu       sync.Mutex
	buckets  map[types.NamespacedName]*bucket
	global   bucket
	sweptAt  time.Time
}

// bucket is a token bucket: it holds up to a burst of tokens, and gets one back every so often.
type bucket struct {
	tokens float64
	at     time.Time
}

// take fills the bucket for the time since it was used, to the burst, and takes a token if there is one. When there is none it says
// how long it is until there is.
func (b *bucket) take(now time.Time, every time.Duration, burst int) (bool, time.Duration) {
	b.fill(now, every, burst)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) * float64(every))
}

// give puts back a token that take had taken, but never above the burst.
func (b *bucket) give(burst int) {
	b.tokens = math.Min(float64(burst), b.tokens+1)
}

// fill puts back the tokens that the time since the bucket was used gives.
func (b *bucket) fill(now time.Time, every time.Duration, burst int) {
	if now.After(b.at) {
		b.tokens = math.Min(float64(burst), b.tokens+float64(now.Sub(b.at))/float64(every))
		b.at = now
	}
}

func (r *Receiver) init() {
	r.TreebindEvery = positive(r.TreebindEvery, defaultTreebindEvery)
	r.TreebindBurst = positive(r.TreebindBurst, defaultTreebindBurst)
	r.GlobalEvery = positive(r.GlobalEvery, defaultGlobalEvery)
	r.GlobalBurst = positive(r.GlobalBurst, defaultGlobalBurst)
	r.MaxInFlight = positive(r.MaxInFlight, defaultMaxInFlight)
	if r.Now == nil {
		r.Now = time.Now
	}
	r.inFlight = make(chan struct{}, r.MaxInFlight)
	r.buckets = map[types.NamespacedName]*bucket{}
	now := r.Now()
	r.global = bucket{tokens: float64(r.GlobalBurst), at: now}
	r.sweptAt = now
}

func positive[T int | time.Duration](value, fallback T) T {
	if value > 0 {
		return value
	}
	return fallback
}

// ServeHTTP answers a delivery. What it checks comes in the order of what it costs: the path and the method, the Treebind, the
// headers that the provider of the Treebind sends, the size, and only then the limits, which a request that is refused before spends
// nothing of, so that a caller that sends what is refused cannot use up the deliveries of a Treebind. Then the body is read, and the
// agent is asked.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.once.Do(r.init)
	w.Header().Set("Cache-Control", "no-store")

	key, ok := treebindOf(req.URL.Path)
	if !ok {
		r.answer(w, http.StatusNotFound, "", ResultUnknown)
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		r.answer(w, http.StatusMethodNotAllowed, "", ResultRefused)
		return
	}
	var treebind treebindv1alpha1.Treebind
	if err := r.Reader.Get(req.Context(), key, &treebind); err != nil || !takesAWebhook(&treebind) {
		// The same answer for a Treebind that does not exist, one that is in a namespace that the operator does not serve, and one
		// that takes no webhook.
		r.answer(w, http.StatusNotFound, "", ResultUnknown)
		return
	}

	provider := webhook.Provider(treebind.Spec.Repository.Webhook.Provider)
	signature, event := only(req.Header, webhook.SignatureHeader(provider)), only(req.Header, webhook.EventHeader(provider))
	if signature == "" {
		r.answer(w, http.StatusUnauthorized, "", ResultRefused)
		return
	}
	if !webhook.Takes(provider, event) {
		r.answer(w, http.StatusNoContent, "", ResultIgnored)
		return
	}
	if req.ContentLength > MaxBodyBytes {
		r.answer(w, http.StatusRequestEntityTooLarge, "", ResultRefused)
		return
	}

	if wait := r.limited(key); wait > 0 {
		r.answer(w, http.StatusTooManyRequests, seconds(wait), ResultLimited)
		return
	}
	select {
	case r.inFlight <- struct{}{}:
		defer func() { <-r.inFlight }()
	default:
		r.refund(key)
		r.answer(w, http.StatusServiceUnavailable, "1", ResultLimited)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, MaxBodyBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			r.answer(w, http.StatusRequestEntityTooLarge, "", ResultRefused)
			return
		}
		r.answer(w, http.StatusBadRequest, "", ResultRefused)
		return
	}
	// What goes is what the agent reads, the signature and the event, and not what else the Git host or a caller sent.
	header := http.Header{}
	header.Set(webhook.SignatureHeader(provider), signature)
	header.Set(webhook.EventHeader(provider), event)
	answer := r.Forwarder.Forward(req.Context(), &treebind, status.Delivery{Header: header, Body: body})
	r.answer(w, answer.Status, answer.RetryAfter, resultOf(answer.Status))
}

// treebindOf is the Treebind that a path names: PathPrefix, a namespace, a slash and a name, which are a DNS label and a DNS subdomain
// as Kubernetes makes them, and nothing else.
func treebindOf(path string) (types.NamespacedName, bool) {
	rest, ok := strings.CutPrefix(path, PathPrefix)
	if !ok {
		return types.NamespacedName{}, false
	}
	namespace, name, ok := strings.Cut(rest, "/")
	if !ok || len(validation.IsDNS1123Label(namespace)) > 0 || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return types.NamespacedName{}, false
	}
	return types.NamespacedName{Namespace: namespace, Name: name}, true
}

func takesAWebhook(treebind *treebindv1alpha1.Treebind) bool {
	spec := treebind.Spec.Repository.Webhook
	return spec != nil && slices.Contains(webhook.Providers(), webhook.Provider(spec.Provider))
}

// only is the value of a header that is there once, and nothing for one that is not there or is there more than once.
func only(header http.Header, name string) string {
	values := header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// limited takes a delivery of the share of the Treebind and of the receiver in all, and says how long to wait when there is none left,
// which is nothing when the delivery may go. The share of the receiver is not taken from when the Treebind has had its own, so that a
// Treebind that is flooded does not use up what the others have, and the share of the Treebind is given back when the receiver has none
// left: a delivery that was turned away was not one that the Treebind was given.
func (r *Receiver) limited(key types.NamespacedName) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Now()
	r.sweep(now)
	b, found := r.buckets[key]
	if !found {
		b = &bucket{tokens: float64(r.TreebindBurst), at: now}
		r.buckets[key] = b
	}
	if ok, wait := b.take(now, r.TreebindEvery, r.TreebindBurst); !ok {
		return wait
	}
	if ok, wait := r.global.take(now, r.GlobalEvery, r.GlobalBurst); !ok {
		b.give(r.TreebindBurst)
		return wait
	}
	return 0
}

// refund gives back what limited took for a delivery that was turned away after it, for want of a place to forward it in.
func (r *Receiver) refund(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, found := r.buckets[key]; found {
		b.give(r.TreebindBurst)
	}
	r.global.give(r.GlobalBurst)
}

// sweep forgets the buckets that are full again, which is the same as having none, so that what the receiver remembers is the
// Treebinds that were given a delivery in the last while and not all the Treebinds that ever were. It looks as often as a bucket
// takes to fill.
func (r *Receiver) sweep(now time.Time) {
	if now.Sub(r.sweptAt) < time.Duration(r.TreebindBurst)*r.TreebindEvery {
		return
	}
	r.sweptAt = now
	for key, b := range r.buckets {
		b.fill(now, r.TreebindEvery, r.TreebindBurst)
		if b.tokens >= float64(r.TreebindBurst) {
			delete(r.buckets, key)
		}
	}
}

// seconds is a wait as the Retry-After header says it: whole seconds, rounded up, and at least one.
func seconds(wait time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
}

// resultOf is what an answer that the agent gave is counted as.
func resultOf(code int) string {
	switch code {
	case http.StatusAccepted, http.StatusOK:
		return ResultAccepted
	case http.StatusNoContent:
		return ResultIgnored
	case http.StatusUnauthorized, http.StatusRequestEntityTooLarge:
		return ResultRefused
	}
	return ResultFailed
}

// answer says the status to the Git host, with a fixed sentence that holds nothing of what the agent or the caller said, and counts it.
func (r *Receiver) answer(w http.ResponseWriter, code int, retryAfter, result string) {
	if r.Record != nil {
		r.Record(result)
	}
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	if code == http.StatusNoContent {
		w.WriteHeader(code)
		return
	}
	http.Error(w, http.StatusText(code), code)
}
