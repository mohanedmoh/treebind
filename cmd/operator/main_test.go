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

package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/mohanedmoh/treebind/internal/webhookcert"
)

// The manager only builds its leader elector when it starts, so timings that break
// client-go's rules would show up as a crash loop of both replicas in a cluster.
// This hands the configured timings to the same constructor, which holds the rules,
// so a change to one of them fails here first.
func TestLeaderElectionTimingsAreAccepted(t *testing.T) {
	const name = "test"
	_, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Name: name, Namespace: name},
			LockConfig: resourcelock.ResourceLockConfig{Identity: name},
		},
		LeaseDuration: leaderLeaseDuration,
		RenewDeadline: leaderRenewDeadline,
		RetryPeriod:   leaderRetryPeriod,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(context.Context) {},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		t.Fatalf("client-go does not accept the leader election timings (lease %s, renew deadline %s, retry %s): %v",
			leaderLeaseDuration, leaderRenewDeadline, leaderRetryPeriod, err)
	}
}

// docs/operator-replicas.md quotes the timings, and a reader plans around them, so
// the page has to follow the code.
func TestLeaderElectionTimingsAreInTheDocumentation(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "operator-replicas.md"))
	if err != nil {
		t.Fatalf("read the page that documents the timings: %v", err)
	}

	tests := []struct {
		name  string
		value time.Duration
	}{
		{"Lease duration", leaderLeaseDuration},
		{"Renew deadline", leaderRenewDeadline},
		{"Retry period", leaderRetryPeriod},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := fmt.Sprintf("| %s | %d seconds |", tt.name, int(tt.value/time.Second))
			if !strings.Contains(string(page), row) {
				t.Errorf("docs/operator-replicas.md has no table row that starts %q; change it and the timing together", row)
			}
		})
	}
}

// main cannot be run in a test, so this holds the wiring of --watch-namespaces as it reads: the flag is read
// with the parser that checks it, an invalid list stops the operator before it connects to anything, and the
// namespaces reach the cache of the manager. The cluster run of #30 held that it works.
func TestTheFlagForNamespacesIsParsedAndReachesTheCacheOfTheManager(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, want := range []string{
		`flag.StringVar(&watchNamespaces, "watch-namespaces"`,
		`controller.ParseWatchNamespaces(watchNamespaces)`,
		`Invalid --watch-namespaces`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("main.go does not hold %q", want)
		}
	}
	if !regexp.MustCompile(`Cache:\s+controller\.CacheOptions\(namespaces\),`).MatchString(text) {
		t.Error("main.go does not give the manager the cache options that the namespaces make")
	}
	// The list is read and checked before the operator connects to the API server, so that a bad one fails at once.
	if strings.Index(text, "ParseWatchNamespaces") > strings.Index(text, "ctrl.GetConfigOrDie()") {
		t.Error("the list of namespaces is read after the operator has connected to the API server")
	}
}

// The webhook server needs a certificate to start, and a manager that has a webhook registered and none fails to start.
// So the webhook of the sidecar is registered only when the operator is given a directory with its certificate or makes
// one itself, and not when the server is switched off with -1.
func TestTheWebhookOfTheSidecarIsRegisteredOnlyWithACertificateAndAPort(t *testing.T) {
	const certDir = "/certs"
	for _, tc := range []struct {
		name         string
		port         int
		certPath     string
		certificates bool
		want         bool
	}{
		{"a certificate and the default port", 9443, certDir, false, true},
		{"a certificate and another port", 8443, certDir, false, true},
		{"a certificate that the operator makes", 9443, "", true, true},
		{"no certificate", 9443, "", false, false},
		{"the server is off", -1, certDir, false, false},
		{"the server is off and the operator would make a certificate", -1, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := servesTheSidecarWebhook(tc.port, tc.certPath, tc.certificates); got != tc.want {
				t.Errorf("servesTheSidecarWebhook(%d, %q, %v) = %v, want %v", tc.port, tc.certPath, tc.certificates, got, tc.want)
			}
		})
	}
}

// The certificate that the operator makes is for the names that the API server calls the Service by, and the operator
// needs to know the Service and the configuration it works with, since it may touch that one and no other.
func TestTheSettingsOfTheCertificatesThatTheOperatorMakes(t *testing.T) {
	const (
		service       = "treebind-webhook"
		configuration = "treebind-sidecar"
		namespace     = "treebind-system"
	)
	for _, tc := range []struct {
		name          string
		on            bool
		port          int
		certPath      string
		service       string
		configuration string
		namespace     string
		wantErr       string
		wantNames     []string
	}{
		{name: "off", on: false, port: 9443},
		// The server is off, so nothing is made and nothing that it would need is asked for.
		{name: "on and the server is off", on: true, port: -1},
		{name: "on and the server is off, with a directory of certificates", on: true, port: -1, certPath: "/certs"},
		{
			name: "on", on: true, port: 9443, service: service, configuration: configuration, namespace: namespace,
			wantNames: []string{"treebind-webhook.treebind-system.svc", "treebind-webhook.treebind-system.svc.cluster.local"},
		},
		{
			name: "on with a directory of certificates", on: true, port: 9443, certPath: "/certs", service: service,
			configuration: configuration, namespace: namespace, wantErr: "--webhook-cert-path",
		},
		{
			name: "on without the Service", on: true, port: 9443, configuration: configuration, namespace: namespace,
			wantErr: "--webhook-service",
		},
		{
			name: "on without the configuration", on: true, port: 9443, service: service, namespace: namespace,
			wantErr: "--webhook-configuration",
		},
		{
			name: "on without the namespace", on: true, port: 9443, service: service, configuration: configuration,
			wantErr: "POD_NAMESPACE",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWebhookCertificates(tc.on, tc.port, tc.certPath, tc.service, tc.configuration, tc.namespace)

			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %v, want one that names %q", err, tc.wantErr)
				}
			case err != nil:
				t.Errorf("error = %v", err)
			case (!tc.on || tc.port < 0) && got != nil:
				t.Errorf("settings = %+v, want none when the option or the server is off", got)
			case (!tc.on || tc.port < 0):
			case !slices.Equal(got.DNSNames(), tc.wantNames):
				t.Errorf("names = %v, want %v", got.DNSNames(), tc.wantNames)
			}
		})
	}
}

// The server of the webhook asks the issuer for its certificate, and keeps the options it was given (http2 is off).
func TestTheWebhookServerServesWhatTheIssuerMakesAndKeepsItsOtherOptions(t *testing.T) {
	var marked bool
	tlsOpts := make([]func(*tls.Config), 1, 4) // room to grow: an append in place would be seen by whoever holds the slice
	tlsOpts[0] = func(*tls.Config) { marked = true }
	given := webhook.Options{TLSOpts: tlsOpts}
	issuer := &webhookcert.Issuer{}

	got := withIssuedCertificate(given, issuer)

	config := &tls.Config{}
	for _, apply := range got.TLSOpts {
		apply(config)
	}
	if !marked {
		t.Errorf("an option that the server had is gone")
	}
	if config.GetCertificate == nil {
		t.Fatalf("the server does not ask the issuer for a certificate")
	}
	if _, err := config.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Errorf("a certificate was served before the issuer has one")
	}
	if extra := tlsOpts[:2][1]; extra != nil {
		t.Errorf("the options that were given were written into")
	}
}

// A setting that is misspelt must not turn the webhook off without a word, since the pods then start with no sidecar.
func TestTheSettingOfTheCertificatesInTheEnvironmentTakesTrueOrFalseAndNothingElse(t *testing.T) {
	for value, want := range map[string]bool{"": false, "true": true, "false": false, "1": true, "True": true} {
		got, err := parseWebhookCertificatesEnv(value)
		if err != nil || got != want {
			t.Errorf("parseWebhookCertificatesEnv(%q) = %v, %v, want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"yes", "on", "enabled"} {
		if _, err := parseWebhookCertificatesEnv(value); err == nil || !strings.Contains(err.Error(), value) {
			t.Errorf("parseWebhookCertificatesEnv(%q) error = %v, want one that names the value", value, err)
		}
	}
}
