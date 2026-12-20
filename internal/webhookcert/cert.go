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

// Package webhookcert makes the certificate that the operator serves its admission webhook with, and tells the API server which
// authority to trust. Every replica of the operator makes its own, in memory, and adds its authority to the caBundle of the
// webhook configuration, so that nothing is stored: the operator needs no right on Secrets (NFR-21), no cert-manager and no
// other part that must be there before an application can start, and no key of an authority outlives its process.
package webhookcert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"
)

const (
	// pemCertificate is the type of a block of PEM that holds a certificate.
	pemCertificate = "CERTIFICATE"
	day            = 24 * time.Hour
	// validity is how long an authority and its serving certificate are good for. It is short, since a replica makes new ones at
	// every start and half way through this, and the authorities of replicas that are gone leave the configuration when they run
	// out.
	validity = 2 * day
	// backdate lets a clock that is a little behind accept a certificate that was just made.
	backdate = time.Hour
)

// Bundle is an authority and the serving certificate that it signed.
type Bundle struct {
	// CA is the certificate of the authority in PEM, which goes into the configuration of the webhook. Its key is kept only to
	// sign the serving certificate and is not in the bundle.
	CA []byte
	// Certificate is the serving certificate with its key.
	Certificate tls.Certificate
	// NotAfter is when the serving certificate and the authority expire, and issued when they were made.
	NotAfter, issued time.Time
}

// Generate makes an authority and a serving certificate for the names.
func Generate(now time.Time, dnsNames []string) (Bundle, error) {
	if len(dnsNames) == 0 {
		return Bundle{}, errors.New("a serving certificate needs a name")
	}
	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Bundle{}, fmt.Errorf("make the key of the authority: %w", err)
	}
	authority := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "treebind-webhook-ca"},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(validity),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		return Bundle{}, fmt.Errorf("sign the certificate of the authority: %w", err)
	}
	authority, err = x509.ParseCertificate(authorityDER)
	if err != nil {
		return Bundle{}, err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Bundle{}, fmt.Errorf("make the key of the serving certificate: %w", err)
	}
	serving := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		DNSNames:     dnsNames,
		NotBefore:    now.Add(-backdate),
		NotAfter:     now.Add(validity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	servingDER, err := x509.CreateCertificate(rand.Reader, serving, authority, &key.PublicKey, authorityKey)
	if err != nil {
		return Bundle{}, fmt.Errorf("sign the serving certificate: %w", err)
	}
	return Bundle{
		CA:          pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: authorityDER}),
		Certificate: tls.Certificate{Certificate: [][]byte{servingDER}, PrivateKey: key},
		NotAfter:    now.Add(validity),
		issued:      now,
	}, nil
}

// Due says whether it is time to make a new bundle: half of the life of this one has gone, which leaves it time to be trusted
// before the old one is given up.
func (b Bundle) Due(now time.Time) bool {
	return len(b.CA) == 0 || now.Sub(b.issued) >= validity/2
}

// serial is a random serial number, which two certificates of an authority must not share.
func serial() *big.Int {
	number, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("no randomness for a serial number: %v", err))
	}
	return number
}
