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
	"crypto/x509"
	"testing"
	"time"
)

var (
	testNow   = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	testNames = []string{"treebind-webhook.treebind-system.svc", "treebind-webhook.treebind-system.svc.cluster.local"}
)

func mustGenerate(t *testing.T, now time.Time) Bundle {
	t.Helper()
	bundle, err := Generate(now, testNames)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	return bundle
}

// What the API server does with the webhook: it trusts the authority of the configuration and checks the name of the Service.
func TestTheServingCertificateVerifiesAgainstTheAuthorityForEveryNameOfTheService(t *testing.T) {
	bundle := mustGenerate(t, testNow)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle.CA) {
		t.Fatal("the authority is not a certificate")
	}
	serving, err := x509.ParseCertificate(bundle.Certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range testNames {
		if _, err := serving.Verify(x509.VerifyOptions{
			Roots: roots, DNSName: name, CurrentTime: testNow.Add(day), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Errorf("the certificate does not verify for %s: %v", name, err)
		}
	}
	if _, err := serving.Verify(x509.VerifyOptions{Roots: roots, DNSName: "another.svc", CurrentTime: testNow}); err == nil {
		t.Errorf("the certificate verifies for a name that is not the Service's")
	}
}

func TestACertificateIsGoodForAClockThatIsALittleBehindAndNotForTwoDays(t *testing.T) {
	bundle := mustGenerate(t, testNow)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(bundle.CA)
	serving, err := x509.ParseCertificate(bundle.Certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		at   time.Time
		ok   bool
	}{
		{"a clock 30 minutes behind", testNow.Add(-30 * time.Minute), true},
		{"a day on", testNow.Add(day), true},
		{"after two days", testNow.Add(2*day + time.Minute), false},
	} {
		_, err := serving.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: tc.at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
		if (err == nil) != tc.ok {
			t.Errorf("%s: Verify() = %v, want ok: %v", tc.name, err, tc.ok)
		}
	}
}

func TestEveryBundleHasItsOwnAuthorityAndKey(t *testing.T) {
	first, second := mustGenerate(t, testNow), mustGenerate(t, testNow)

	if string(first.CA) == string(second.CA) {
		t.Errorf("two bundles share an authority")
	}
	if first.Certificate.PrivateKey == second.Certificate.PrivateKey {
		t.Errorf("two bundles share a key")
	}
}

func TestABundleIsDueWhenHalfOfItsLifeHasGone(t *testing.T) {
	bundle := mustGenerate(t, testNow)

	for _, tc := range []struct {
		at   time.Time
		want bool
	}{
		{testNow, false},
		{testNow.Add(23 * time.Hour), false},
		{testNow.Add(day), true},
		{testNow.Add(3 * day), true},
	} {
		if got := bundle.Due(tc.at); got != tc.want {
			t.Errorf("Due(%s after it was made) = %v, want %v", tc.at.Sub(testNow), got, tc.want)
		}
	}
	if !(Bundle{}).Due(testNow) {
		t.Errorf("an empty bundle is not due")
	}
}

func TestACertificateNeedsAName(t *testing.T) {
	if _, err := Generate(testNow, nil); err == nil {
		t.Errorf("Generate() without a name = nil, want an error")
	}
}
