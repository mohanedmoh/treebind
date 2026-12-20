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
	"crypto/x509"
	"encoding/pem"
	"slices"
	"time"
)

// maxAuthorities is how many authorities a bundle holds at most. A replica that crashes after it trusted leaves its authority
// behind until it expires, and a configuration is an object of a limited size, which a crash loop could fill: nothing could be
// written after that, by a replica that is well too.
const maxAuthorities = 32

// pemSize is about the size of the PEM of the certificate of an authority, which sizes a bundle that is built.
const pemSize = 600

// mergeAuthorities returns the caBundle that holds the authorities of existing that are still good at now, minus those in
// remove, and the authorities in add. It drops what is expired and what is not a certificate, since nothing can be trusted
// through it, and it never repeats one. It holds at most maxAuthorities: it drops the oldest of those that are not in add. The
// bundle is written the way pem.EncodeToMemory writes it, which is how this package wrote it, so that a bundle that needs no
// change comes back the same and the caller can tell with a comparison and write nothing.
func mergeAuthorities(existing []byte, now time.Time, add []byte, remove ...[]byte) []byte {
	removed := make([][]byte, 0, len(remove))
	for _, authority := range remove {
		removed = append(removed, derOf(authority)...)
	}
	added := derOf(add)
	type authority struct {
		der       []byte
		notBefore time.Time
		own       bool
	}
	var kept []authority
	keep := func(der []byte) {
		if slices.ContainsFunc(kept, func(held authority) bool { return bytes.Equal(held.der, der) }) || slicesContain(removed, der) {
			return
		}
		certificate, err := x509.ParseCertificate(der)
		if err != nil || !certificate.NotAfter.After(now) {
			return
		}
		kept = append(kept, authority{der: der, notBefore: certificate.NotBefore, own: slicesContain(added, der)})
	}
	for _, der := range derOf(existing) {
		keep(der)
	}
	for _, der := range derOf(add) {
		keep(der)
	}
	for len(kept) > maxAuthorities {
		oldest := -1
		for n, held := range kept {
			if !held.own && (oldest < 0 || held.notBefore.Before(kept[oldest].notBefore)) {
				oldest = n
			}
		}
		if oldest < 0 {
			break // every one of them was added: there is nothing that may go
		}
		kept = slices.Delete(kept, oldest, oldest+1)
	}
	merged := make([]byte, 0, len(kept)*pemSize)
	for _, held := range kept {
		merged = append(merged, pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: held.der})...)
	}
	return merged
}

// derOf returns the certificates in a PEM bundle, each as DER, and nothing else that is in it.
func derOf(bundle []byte) [][]byte {
	var found [][]byte
	for {
		var block *pem.Block
		block, bundle = pem.Decode(bundle)
		if block == nil {
			return found
		}
		if block.Type == pemCertificate {
			found = append(found, block.Bytes)
		}
	}
}

func slicesContain(list [][]byte, item []byte) bool {
	for _, held := range list {
		if bytes.Equal(held, item) {
			return true
		}
	}
	return false
}
