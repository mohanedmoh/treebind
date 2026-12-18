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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"sync"
	"testing"
)

// theKey is an RSA key for the tests, made once.
var (
	keyOnce sync.Once
	theKey  *rsa.PrivateKey
)

func appKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		var err error
		if theKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
	return theKey
}

func pemOf(typ string, der []byte, headers map[string]string) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der, Headers: headers})
}

func TestParseKeyTakesTheFormsThatGitHubAndOpensslGive(t *testing.T) {
	key := appKey(t)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string][]byte{
		"PKCS#1, as GitHub gives it": pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key), nil),
		"PKCS#8":                     pemOf("PRIVATE KEY", pkcs8, nil),
		"with text before and after": append(append([]byte("made by hand\n"), pemOf("PRIVATE KEY", pkcs8, nil)...), "\n"...),
		"with windows line endings":  []byte(strings.ReplaceAll(string(pemOf("PRIVATE KEY", pkcs8, nil)), "\n", "\r\n")),
		"with no newline at the end": []byte(strings.TrimRight(string(pemOf("PRIVATE KEY", pkcs8, nil)), "\n")),
	} {
		got, err := ParseKey(file)
		if err != nil || !got.Equal(key) {
			t.Errorf("%s: ParseKey = %v, %v, want the key", name, got, err)
		}
	}
}

func TestParseKeyRefusesWhatIsNoKeyOfTheApp(t *testing.T) {
	key := appKey(t)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		file []byte
		want string
	}{
		"nothing":                          {nil, "holds no PEM block"},
		"a text":                           {[]byte("not a key"), "holds no PEM block"},
		"a key of another kind":            {pemOf("PRIVATE KEY", ecDER, nil), "not an RSA key"},
		"a public key":                     {pemOf("PUBLIC KEY", publicDER, nil), "not a private key"},
		"a certificate":                    {pemOf("CERTIFICATE", []byte("x"), nil), "not a private key"},
		"bytes that are no key":            {pemOf("RSA PRIVATE KEY", []byte("not der"), nil), "cannot be read"},
		"a key with a passphrase (PKCS#8)": {pemOf("ENCRYPTED PRIVATE KEY", []byte("x"), nil), "passphrase"},
		"a key with a passphrase (legacy)": {pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key),
			map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00112233445566778899aabbccddeeff"}), "passphrase"},
	} {
		_, err := ParseKey(test.file)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: ParseKey error = %v, want %q", name, err, test.want)
			continue
		}
		// What is said of a file that holds a key never holds what the key is.
		if body := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key))[:40]; strings.Contains(err.Error(), body) {
			t.Errorf("%s: the error holds the key: %v", name, err)
		}
	}
}
