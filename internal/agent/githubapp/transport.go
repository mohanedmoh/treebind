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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

// maxAuthorities is the most that is read of the file of the certificate authorities.
const maxAuthorities = 1 << 20

// NewHTTPClient is the client that calls the API of the host of the repository, with what the Treebind says: the proxy, as
// http://host:port, and the file of the certificate authorities that replaces the ones of the system, as for Git (docs/adr/0071,
// docs/adr/0072). It takes nothing of the environment of the pod. The file is read when the client is made, which is for each token,
// so that a changed ConfigMap is used with no restart.
func NewHTTPClient(proxy, authorities string) (*http.Client, error) {
	transport := &http.Transport{
		// None, and not the one of the environment: a Treebind says which proxy its calls go through.
		Proxy:               nil,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		DisableKeepAlives:   true,
	}
	if proxy != "" {
		address, err := url.Parse(proxy)
		if err != nil {
			return nil, errors.New("the address of the proxy cannot be read")
		}
		transport.Proxy = http.ProxyURL(address)
	}
	if authorities != "" {
		pool, err := authorityPool(authorities)
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: transport}, nil
}

// authorityPool reads the certificates of the authorities from the file, and refuses a file that holds none.
func authorityPool(file string) (*x509.CertPool, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("the file of the certificate authorities cannot be read: %w", pathless(err))
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, maxAuthorities))
	if err != nil {
		return nil, fmt.Errorf("the file of the certificate authorities cannot be read: %w", pathless(err))
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(content) {
		return nil, errors.New("the file of the certificate authorities holds no certificate that can be read")
	}
	return pool, nil
}
