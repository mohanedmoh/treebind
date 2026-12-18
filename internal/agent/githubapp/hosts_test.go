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
	"reflect"
	"strings"
	"testing"
)

const (
	githubRepository      = "https://github.com/acme/x.git"
	sshGitHubRepository   = "ssh://git@github.com/acme/x.git"
	enterpriseRepository  = "https://ghe.example.org:8443/acme/x.git"
	enterpriseHost        = "ghe.example.org"
	enterpriseHostAndPort = "ghe.example.org:8443"
)

// The JWT of an App goes to the API of the host of the repository, so the hosts that it may go to are decided on that host: the
// ones that are GitHub's own, and the ones that the installation of the operator names.
func TestHostAllowedIsGitHubsOwnHostsAndTheOnesTheInstallationNames(t *testing.T) {
	const enterprise = "https://ghe.example.org/acme/x.git"
	for name, test := range map[string]struct {
		url    string
		listed []string
		want   bool
	}{
		"github.com":                                   {githubRepository, nil, true},
		"github.com in capitals":                       {"https://GitHub.COM/acme/x.git", nil, true},
		"github.com at the port of https":              {"https://github.com:443/acme/x.git", nil, true},
		"github.com at another port":                   {"https://github.com:8443/acme/x.git", nil, false},
		"a host of GitHub Enterprise Cloud":            {"https://acme.ghe.com/acme/x.git", nil, true},
		"a deeper host of it":                          {"https://a.b.ghe.com/acme/x.git", nil, true},
		"ghe.com itself":                               {"https://ghe.com/acme/x.git", nil, false},
		"a host that is only the suffix":               {"https://.ghe.com/acme/x.git", nil, false},
		"a host that ends like it":                     {"https://evilghe.com/acme/x.git", nil, false},
		"a host that has it first":                     {"https://github.com.example.org/acme/x.git", nil, false},
		"a host that has it in a user":                 {"https://github.com@evil.example/acme/x.git", nil, false},
		"another host":                                 {enterprise, nil, false},
		"another host with an empty list":              {enterprise, []string{}, false},
		"a listed host":                                {enterprise, []string{enterpriseHost}, true},
		"a listed host in capitals":                    {"https://GHE.Example.org/acme/x.git", []string{enterpriseHost}, true},
		"a listed host at the port of https":           {"https://ghe.example.org:443/acme/x.git", []string{enterpriseHost}, true},
		"a listed host at another port":                {enterpriseRepository, []string{enterpriseHost}, false},
		"a listed host spelled with the port of https": {"https://ghe.example.org/acme/x.git", []string{"ghe.example.org:443"}, true},
		"github.com with a trailing dot":               {"https://github.com./acme/x.git", nil, false},
		"a host that only looks like github.com":       {"https://\u0261ithub.com/acme/x.git", nil, false},
		"a host with an empty first label":             {"https://.github.com/acme/x.git", nil, false},
		"a listed host and port":                       {enterpriseRepository, []string{enterpriseHostAndPort}, true},
		"a listed host and port at another one":        {"https://ghe.example.org:9443/acme/x.git", []string{enterpriseHostAndPort}, false},
		"a listed host with a port, at no port":        {enterprise, []string{enterpriseHostAndPort}, false},
		"another listed host":                          {enterprise, []string{"other.example.org"}, false},
		"a sub domain of a listed host":                {"https://a.ghe.example.org/acme/x.git", []string{enterpriseHost}, false},
		"any host":                                     {"https://anything.example/acme/x.git", []string{"*"}, true},
		"any host, beside others":                      {"https://anything.example/acme/x.git", []string{enterpriseHost, "*"}, true},
		"an address that is ssh":                       {sshGitHubRepository, nil, false},
		"an address that is http":                      {"http://github.com/acme/x.git", nil, false},
		"an address that is no address":                {"github.com/acme/x", []string{"*"}, false},
		"an address with no host":                      {"https:///acme/x.git", []string{"*"}, false},
		"an address in IPv6, listed with its port":     {"https://[::1]:8443/acme/x.git", []string{"::1:8443"}, false},
	} {
		if got := HostAllowed(test.url, test.listed); got != test.want {
			t.Errorf("%s: HostAllowed(%q, %q) = %t, want %t", name, test.url, test.listed, got, test.want)
		}
	}
}

// What HostAllowed says is about the host that the JWT goes to: for every address that both take, the API of an allowed host is the
// one that the JWT would be sent to, and a host that APIBase gives to GitHub is never one that is allowed by the list alone.
func TestTheHostThatIsAllowedIsTheHostThatTheJWTGoesTo(t *testing.T) {
	for url, api := range map[string]string{
		githubRepository:                       "https://api.github.com",
		"https://acme.ghe.com/acme/x.git":      "https://api.acme.ghe.com",
		"https://ghe.example.org/acme/x.git":   "https://ghe.example.org/api/v3",
		"https://ghe.example.org:8443/a/x.git": "https://ghe.example.org:8443/api/v3",
	} {
		got, err := APIBase(url)
		if err != nil || got != api {
			t.Fatalf("APIBase(%q) = %q, %v, want %q", url, got, err, api)
		}
		listed := []string{enterpriseHost, enterpriseHostAndPort}
		if !HostAllowed(url, listed) {
			t.Errorf("HostAllowed(%q) is false, and the JWT would go to %s", url, got)
		}
		if !strings.Contains(got, strings.ToLower(hostOf(t, url))) && !strings.HasPrefix(got, "https://api.") {
			t.Errorf("the API %q of %q is not on the host of the address", got, url)
		}
	}
}

func hostOf(t *testing.T, address string) string {
	t.Helper()
	rest := strings.TrimPrefix(address, "https://")
	host, _, _ := strings.Cut(rest, "/")
	return host
}

func TestParseHostsReadsTheSettingOfTheOperatorAndNothingElse(t *testing.T) {
	for name, test := range map[string]struct {
		value string
		want  []string
	}{
		"nothing":                      {"", nil},
		"only commas and spaces":       {" , ,", nil},
		"a host":                       {enterpriseHost, []string{enterpriseHost}},
		"a host in capitals":           {"GHE.Example.org", []string{enterpriseHost}},
		"two hosts, with spaces":       {"ghe.example.org, other.example.org ", []string{enterpriseHost, "other.example.org"}},
		"a host and a port":            {enterpriseHostAndPort, []string{enterpriseHostAndPort}},
		"any host":                     {"*", []string{"*"}},
		"an address of IPv4":           {"10.0.0.5:8443", []string{"10.0.0.5:8443"}},
		"a host with a trailing comma": {"ghe.example.org,", []string{enterpriseHost}},
		"a host with a dash":           {"ghe-1.example.org", []string{"ghe-1.example.org"}},
		"the port of https, spelled":   {"ghe.example.org:443", []string{"ghe.example.org"}},
		"a port with a leading zero":   {"ghe.example.org:08443", []string{"ghe.example.org:8443"}},
		"the port of https with zeros": {"ghe.example.org:0443", []string{"ghe.example.org"}},
		"the highest port":             {"ghe.example.org:65535", []string{"ghe.example.org:65535"}},
		"the same host twice":          {"a.example.org,a.example.org", []string{"a.example.org", "a.example.org"}},
		"the empty value of the chart": {"   ", nil},
	} {
		got, err := ParseHosts(test.value)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: ParseHosts(%q) = %q, %v, want %q", name, test.value, got, err, test.want)
		}
	}
	for name, value := range map[string]string{
		"a pattern":                  "*.example.org",
		"a star beside letters":      "ghe*",
		"a scheme":                   "https://ghe.example.org",
		"a path":                     "ghe.example.org/x",
		"a user":                     "user@ghe.example.org",
		"a port that is no number":   "ghe.example.org:https",
		"a port of zero":             "ghe.example.org:0",
		"a port that is too high":    "ghe.example.org:65536",
		"an empty port":              "ghe.example.org:",
		"a host that starts with -":  "-ghe.example.org",
		"a host that ends with -":    "ghe-.example.org",
		"an empty label":             "ghe..example.org",
		"a trailing dot":             "ghe.example.org.",
		"a space inside":             "ghe example.org",
		"an address in IPv6":         "[::1]:8443",
		"an underscore":              "ghe_1.example.org",
		"a letter that is not ASCII": "ghé.example.org",
		"a port on the star":         "*:443",
		"a host of one label":        "ghe",
		"a host of two labels":       "ghe.corp",
		"a one label host with port": "ghe:8443",
		"a good host and a bad one":  "ghe.example.org,https://x",
	} {
		if got, err := ParseHosts(value); err == nil {
			t.Errorf("%s: ParseHosts(%q) = %q, want an error", name, value, got)
		} else if !strings.Contains(err.Error(), "host name") {
			t.Errorf("%s: ParseHosts(%q) error = %q, want it to say what a host is", name, value, err)
		}
	}
}

// Whatever the built-in rule allows with no list at all is a host whose API is GitHub's own, so the JWT of an App goes to GitHub
// and not to a host that only looks like it.
func TestWhatIsAllowedWithNoListIsGitHubsOwnAPI(t *testing.T) {
	var allowed int
	for _, host := range []string{
		"github.com", "GITHUB.COM", "github.com:443", "github.com:8443", "github.com.", "github.com.evil.example", "evilgithub.com",
		"api.github.com", "x.github.com", "acme.ghe.com", "a.b.ghe.com", "ghe.com", ".ghe.com", "evilghe.com", "acme.ghe.com.evil.example",
		"acme.ghe.com:8443", "acme.ghe.com:443", "xn--ithub-3ib.com", "github.com\u3002evil.example", "github.com%2eevil.example",
		"user@github.com", "github.com@evil.example", "[::1]", "1.2.3.4",
	} {
		address := "https://" + host + "/acme/x.git"
		if !HostAllowed(address, nil) {
			continue
		}
		allowed++
		api, err := APIBase(address)
		api = strings.TrimSuffix(api, ":"+httpsPort)
		ownAPI := api == "https://api.github.com" || strings.HasPrefix(api, "https://api.") && strings.HasSuffix(api, ".ghe.com")
		if err != nil || !ownAPI {
			t.Errorf("%q is allowed with no list, and the JWT would go to %q, %v", address, api, err)
		}
	}
	if allowed < 4 {
		t.Errorf("%d of the hosts are allowed, so the check says nothing", allowed)
	}
}
