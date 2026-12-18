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

// Package githubapp makes the installation token of a GitHub App for the sync agent (docs/adr/0080): it reads the private key of
// the App, signs the JWT that GitHub asks for, trades it for a token that is narrowed to the repository of the Treebind, and keeps
// that token in a file that the credential helper of Git reads. Nothing of the key or the token is in any error or message of it.
package githubapp

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// ParseKey reads the private key of an App from the file that GitHub gives, which is PKCS#1 ("RSA PRIVATE KEY"), or from one
// that openssl makes, which is PKCS#8 ("PRIVATE KEY"). Text before and after the block is ignored. A key that a passphrase protects
// is refused, and what it says of any file never holds a byte of the key.
func ParseKey(file []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(file)
	if block == nil {
		return nil, errors.New("the file holds no PEM block")
	}
	if strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED") || block.Type == "ENCRYPTED PRIVATE KEY" {
		return nil, errors.New("the key is protected by a passphrase, which is not supported: give the key as GitHub makes it")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("the key cannot be read as a PKCS#1 RSA key")
		}
		return key, nil
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("the key cannot be read as a PKCS#8 key")
		}
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the key is not an RSA key, which is what GitHub gives an App")
		}
		return key, nil
	}
	return nil, fmt.Errorf("the PEM block is of the type %q, not a private key", block.Type)
}
