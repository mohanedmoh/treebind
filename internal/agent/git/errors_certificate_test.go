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

package git

import "testing"

func TestCertificateRefusalsAreReadFromGitsWords(t *testing.T) {
	const access = "fatal: unable to access 'https://h/x.git/': "
	for name, c := range map[string]struct {
		stderr string
		want   bool
	}{
		"the image, an authority that is not known": {access + "SSL certificate OpenSSL verify result: unable to get local issuer certificate (20)", true},
		"the image, an expired certificate":         {access + "SSL certificate OpenSSL verify result: certificate has expired (10)", true},
		"curl's other wording":                      {access + "SSL certificate problem: unable to get local issuer certificate", true},
		"the image, a name not in the certificate":  {access + "SSL: no alternative certificate subject name matches target hostname 'h'", true},
		"the image, a file with no certificate":     {access + "error adding trust anchors from file: /etc/treebind/ca/ca.crt", true},
		"GnuTLS, an authority that is not known":    {access + "server certificate verification failed. CAfile: /x CRLfile: none", true},
		"GnuTLS of a newer libcurl, not known":      {access + "SSL certificate verification failed: certificate signer not trusted. (CAfile: /x CRLfile: none)", true},
		"GnuTLS, a name not in the certificate":     {access + "SSL: certificate subject name (server) does not match target host name 'h'", true},
		"GnuTLS, a CA file that is not there":       {access + "Problem with the SSL CA cert (path? access rights?)", true},
		"after another line":                        {"warning: x\n" + access + "SSL certificate problem: x\n", true},

		"said by the repository":         {"remote: " + access + "SSL certificate problem: x", false},
		"a host that has no address":     {access + "Could not resolve host: h", false},
		"a proxy that refuses":           {access + "Received HTTP code 403 from proxy after CONNECT", false},
		"the words inside the address":   {"fatal: unable to access 'https://h/': SSL certificate problem: /x.git/': Could not resolve host: h", false},
		"a refused credential":           {"fatal: Authentication failed for 'https://h/x.git/'", false},
		"the words on a line of another": {"error: SSL certificate problem: x", false},
	} {
		if got := certificateRefused(c.stderr); got != c.want {
			t.Errorf("%s: certificateRefused(%q) = %v, want %v", name, c.stderr, got, c.want)
		}
	}
}

func TestAFileOfAuthoritiesThatGitCannotUseIsToldFromACertificateItRefused(t *testing.T) {
	const access = "fatal: unable to access 'https://h/x.git/': "
	for name, c := range map[string]struct {
		stderr string
		want   bool
	}{
		"the image, a file with no certificate":  {access + "error adding trust anchors from file: /etc/treebind/ca/ca.crt", true},
		"GnuTLS, a CA file that is not there":    {access + "Problem with the SSL CA cert (path? access rights?)", true},
		"the image, an authority not known":      {access + "SSL certificate OpenSSL verify result: unable to get local issuer certificate (20)", false},
		"the image, an expired certificate":      {access + "SSL certificate OpenSSL verify result: certificate has expired (10)", false},
		"GnuTLS, an authority that is not known": {access + "server certificate verification failed. CAfile: /x CRLfile: none", false},
		"said by the repository":                 {"remote: " + access + "error adding trust anchors from file: /x", false},
	} {
		if got := certificateFileRefused(c.stderr); got != c.want {
			t.Errorf("%s: certificateFileRefused(%q) = %v, want %v", name, c.stderr, got, c.want)
		}
	}
}
