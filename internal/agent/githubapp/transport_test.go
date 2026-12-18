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

package githubapp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// authorityOf writes the certificate of the server of a test as the file of the authorities that a Treebind names.
func authorityOf(t *testing.T, server *httptest.Server) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ca.crt")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(file, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// anotherAuthority writes a certificate of an authority that signed nothing.
func anotherAuthority(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "other.crt")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func getThrough(client *http.Client, url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err == nil {
		_ = response.Body.Close()
	}
	return err
}

func TestTheClientTrustsTheAuthoritiesOfTheTreebindAndOnlyThose(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)

	named, err := NewHTTPClient("", authorityOf(t, server))
	if err != nil {
		t.Fatal(err)
	}
	if err := getThrough(named, server.URL); err != nil {
		t.Errorf("a server of the authority that the Treebind names: %v", err)
	}
	// The servers of the tests all have one certificate, so another authority is another file.
	elsewhere, err := NewHTTPClient("", anotherAuthority(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := getThrough(elsewhere, server.URL); err == nil {
		t.Error("a server of an authority that is not named was trusted")
	}
	// With none named, the call is made with the authorities that the system has, which a server of a test is not of.
	system, err := NewHTTPClient("", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := getThrough(system, server.URL); err == nil {
		t.Error("a server that no authority of the system signed was trusted")
	}
}

func TestTheClientRefusesAFileOfAuthoritiesThatHoldsNone(t *testing.T) {
	for name, content := range map[string]string{"text": "not a certificate", "empty": ""} {
		file := filepath.Join(t.TempDir(), "ca.crt")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewHTTPClient("", file); err == nil || !strings.Contains(err.Error(), "no certificate") {
			t.Errorf("%s: error = %v, want it to say that the file holds no certificate", name, err)
		}
	}
	if _, err := NewHTTPClient("", filepath.Join(t.TempDir(), "missing.crt")); err == nil {
		t.Error("a file that is not there was taken")
	}
}

// What the Treebind says of its proxy is what the call goes through, a CONNECT to the host, and what it does not say is not
// taken from the environment of the pod.
func TestTheClientGoesThroughTheProxyOfTheTreebindAndOnlyThatOne(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "only CONNECT", http.StatusBadRequest)
			return
		}
		connects.Add(1)
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hijacked, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(hijacked, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(upstream, hijacked); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(hijacked, upstream); _ = hijacked.Close() }()
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	through, err := NewHTTPClient(proxy.URL, authorityOf(t, server))
	if err != nil {
		t.Fatal(err)
	}
	if err := getThrough(through, server.URL); err != nil || connects.Load() != 1 {
		t.Errorf("through the proxy: %v, %d CONNECTs, want one", err, connects.Load())
	}
	// A client with no proxy goes direct. It is asked about a host that is not on the loopback, which the proxy of the environment is
	// never used for, so that the answer says what a call to GitHub would do.
	direct, err := NewHTTPClient("", "")
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, "https://api.github.com/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	if proxyOf := direct.Transport.(*http.Transport).Proxy; proxyOf != nil {
		if chosen, err := proxyOf(request); chosen != nil || err != nil {
			t.Errorf("with no proxy the call goes through %v, %v, want it to go direct and not through the proxy of the environment", chosen, err)
		}
	}
	if connects.Load() != 1 {
		t.Errorf("%d CONNECTs, want the one of the first call", connects.Load())
	}
}
