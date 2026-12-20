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
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	// DefaultInterval is how often a replica looks at whether its authorities are in the configuration, and whether its bundle
	// is due.
	DefaultInterval = 30 * time.Second
	// DefaultSettle is how long an authority is in the configuration before the certificate that it signed is served. An API
	// server reads the configuration through a watch, and one that has not seen the change yet would call a replica that serves
	// what it does not trust.
	DefaultSettle = 5 * time.Second
)

// configurationKind is the kind that the issuer works with. The configuration is read and written as it is, field by field, so
// that a field that a newer API server has and this program does not know stays as it was.
var configurationKind = schema.GroupVersionKind{
	Group: "admissionregistration.k8s.io", Version: "v1", Kind: "MutatingWebhookConfiguration",
}

// Issuer makes the certificate that this replica serves the webhook with, and keeps its authority in the configuration of the
// webhook. Every replica runs one: they all serve, and none needs to know of another, since the bundle in the configuration
// holds the authority of each. An authority is never taken out: it leaves with the day that it expires, which a replica that
// stops or crashes could not wait for anyway.
type Issuer struct {
	// Reader reads the MutatingWebhookConfiguration and Client updates it. The reader must not be a cache: the operator may get
	// and update that one configuration and nothing else of its kind, which a cache cannot do (it lists and watches).
	Reader client.Reader
	Client client.Client
	// Configuration is the name of that one configuration, which the manifests make with no caBundle.
	Configuration string
	// DNSNames are the names of the Service of the webhook, which the serving certificate is made for.
	DNSNames []string
	// Interval is DefaultInterval when zero, Settle is DefaultSettle, and Now is time.Now when nil.
	Interval, Settle time.Duration
	Now              func() time.Time

	mu sync.Mutex
	// current is the bundle that is served. It is the one whose authority has been in the configuration for Settle.
	current *Bundle
	// next is a bundle that is made and has been put into the configuration, and waits to be served. It is kept across rounds, so
	// that a write that failed on the way back is tried again with the same authority, and no other is left behind.
	next *pending
}

// pending is a bundle that is not served yet, and when its authority was seen in the configuration first.
type pending struct {
	bundle    Bundle
	trustedAt time.Time
}

// GetCertificate is the tls.Config.GetCertificate of the webhook server. It fails until the authority of the first bundle has
// been in the configuration for a while, since the API server would not trust the certificate; the API server meets that as a
// webhook that is down.
func (i *Issuer) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.current == nil {
		return nil, errNotTrusted
	}
	return &i.current.Certificate, nil
}

var errNotTrusted = errors.New("the authority of this replica is not in the webhook configuration yet")

// Ready is the readiness check of the replica: it is ready to be called by the API server once the configuration trusts its
// authority, so that a rolling update of the operator never routes the webhook to a replica that is not trusted yet. It stays
// ready when the configuration cannot be reached later, since what the API server trusts does not change by that, until the
// certificate that it serves runs out: then it is no use to be called.
func (i *Issuer) Ready(*http.Request) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.current == nil {
		return errNotTrusted
	}
	if !i.now().Before(i.current.NotAfter) {
		return errors.New("the certificate of this replica has expired and could not be replaced")
	}
	return nil
}

// Reconcile makes a bundle when there is none or the one that is served is due, puts its authority into the configuration, and
// serves it when its authority has been there for Settle. It puts the authorities back when someone took them out, as happens
// when the manifests are applied again by something that sets the field, and it drops the ones that have expired. It is not safe to call from two goroutines at
// once.
func (i *Issuer) Reconcile(ctx context.Context) error {
	now := i.now()
	i.mu.Lock()
	current, next := i.current, i.next
	i.mu.Unlock()

	if next == nil && (current == nil || current.Due(now)) {
		made, err := Generate(now, i.DNSNames)
		if err != nil {
			return err
		}
		next = &pending{bundle: made}
		i.mu.Lock()
		i.next = next
		i.mu.Unlock()
	}
	var authorities []byte
	if current != nil {
		authorities = append(authorities, current.CA...)
	}
	if next != nil {
		authorities = append(authorities, next.bundle.CA...)
	}
	if err := i.trust(ctx, now, authorities); err != nil {
		return err
	}
	if next == nil {
		return nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	switch {
	case next.trustedAt.IsZero():
		next.trustedAt = now
	case now.Sub(next.trustedAt) >= i.settle():
		i.current, i.next = &next.bundle, nil
	}
	return nil
}

// trust puts the authorities into the bundle of every webhook of the configuration, next to the authorities that are there and
// still good, and writes only when that changes something. A conflict with another writer of the configuration (a replica) starts
// over from a new read.
func (i *Issuer) trust(ctx context.Context, now time.Time, authorities []byte) error {
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		configuration := &unstructured.Unstructured{}
		configuration.SetGroupVersionKind(configurationKind)
		if err := i.Reader.Get(ctx, client.ObjectKey{Name: i.Configuration}, configuration); err != nil {
			return err
		}
		webhooks, _, err := unstructured.NestedSlice(configuration.Object, "webhooks")
		if err != nil {
			return err
		}
		if len(webhooks) == 0 {
			return errors.New("it has no webhook, so there is nothing that could trust this replica")
		}
		changed := false
		for n := range webhooks {
			webhook, ok := webhooks[n].(map[string]any)
			if !ok {
				return fmt.Errorf("webhook %d is not an object", n)
			}
			existing, err := caBundleOf(webhook)
			if err != nil {
				return fmt.Errorf("webhook %d: %w", n, err)
			}
			if want := mergeAuthorities(existing, now, authorities); !bytes.Equal(want, existing) {
				if err := unstructured.SetNestedField(webhook, base64.StdEncoding.EncodeToString(want), "clientConfig", "caBundle"); err != nil {
					return err
				}
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if err := unstructured.SetNestedSlice(configuration.Object, webhooks, "webhooks"); err != nil {
			return err
		}
		return i.Client.Update(ctx, configuration)
	})
	if err != nil {
		return fmt.Errorf("update the caBundle of the webhook configuration %s: %w", i.Configuration, err)
	}
	return nil
}

// caBundleOf is the caBundle of a webhook, which an object that is read as it is has as base64 text.
func caBundleOf(webhook map[string]any) ([]byte, error) {
	encoded, _, err := unstructured.NestedString(webhook, "clientConfig", "caBundle")
	if err != nil {
		return nil, err
	}
	bundle, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("the caBundle is not base64: %w", err)
	}
	return bundle, nil
}

// Start reconciles at once and then every Interval, until the context ends. While a bundle waits to be served it looks again
// after Settle. A failure is logged and tried again, since the webhook is not what the application needs to start.
func (i *Issuer) Start(ctx context.Context) error {
	log := logf.FromContext(ctx).WithName("webhook-certificate")
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		if err := i.Reconcile(ctx); err != nil {
			log.Error(err, "The webhook certificate is not in place; trying again")
		}
		timer.Reset(i.wait())
	}
}

// wait is how long Start waits before the next round.
func (i *Issuer) wait() time.Duration {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.next != nil {
		return min(i.interval(), i.settle())
	}
	return i.interval()
}

// NeedLeaderElection is false: every replica serves.
func (i *Issuer) NeedLeaderElection() bool { return false }

func (i *Issuer) now() time.Time {
	if i.Now != nil {
		return i.Now()
	}
	return time.Now()
}

func (i *Issuer) interval() time.Duration {
	if i.Interval > 0 {
		return i.Interval
	}
	return DefaultInterval
}

func (i *Issuer) settle() time.Duration {
	if i.Settle > 0 {
		return i.Settle
	}
	return DefaultSettle
}
