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
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// verified checks the JWT as GitHub does, with the public key of the App, and returns its claims.
func verified(t *testing.T, jwt string, key *rsa.PublicKey) (header map[string]string, claims map[string]any) {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("the JWT has %d parts, want 3: %q", len(parts), jwt)
	}
	decode := func(part string, into any) {
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatalf("a part of the JWT is not base64url without padding: %v", err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	decode(parts[0], &header)
	decode(parts[1], &claims)
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature); err != nil {
		t.Fatalf("the signature does not verify with the public key: %v", err)
	}
	return header, claims
}

func TestSignMakesTheJWTThatGitHubAsksFor(t *testing.T) {
	key := appKey(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	jwt, err := Sign(key, 123456, now)
	if err != nil {
		t.Fatal(err)
	}

	header, claims := verified(t, jwt, &key.PublicKey)
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Errorf("header = %v, want RS256 and JWT", header)
	}
	// A minute back, for a clock that is a little ahead of GitHub's, and nine minutes on, under the ten that GitHub allows.
	if iat, exp := int64(claims["iat"].(float64)), int64(claims["exp"].(float64)); iat != now.Add(-time.Minute).Unix() || exp != now.Add(9*time.Minute).Unix() {
		t.Errorf("iat = %d and exp = %d, want a minute before and nine after %d", iat, exp, now.Unix())
	}
	if claims["iss"] != "123456" {
		t.Errorf("iss = %v, want the id of the App as a string", claims["iss"])
	}
}
