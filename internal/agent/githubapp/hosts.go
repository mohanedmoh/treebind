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
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// AnyHost is the one entry of the list of hosts that stands for every host: an installation that trusts whoever may create a
// Treebind sets it, and gives up what the list protects (docs/adr/0081).
const AnyHost = "*"

// httpsPort is the port that an address with none, and the hosts that are GitHub's own, have.
const httpsPort = "443"

// HostAllowed says whether the JWT of an App may go to the API of the host of the repository, which is where APIBase sends it. It
// goes to GitHub's own hosts, github.com and the hosts of GitHub Enterprise Cloud with data residency (any name under .ghe.com),
// at the port of https, and to the hosts that the list names: a host, which is at the port of https, or a host and a port. The
// list can also hold AnyHost. The JWT is not narrowed to a repository, so it is not for a host that whoever writes a Treebind
// chooses (docs/adr/0081).
func HostAllowed(repositoryURL string, listed []string) bool {
	u, err := url.Parse(repositoryURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return false
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	atHTTPS := port == "" || port == httpsPort
	if atHTTPS && (host == "github.com" || strings.HasSuffix(host, ".ghe.com") && len(host) > len(".ghe.com")) {
		return true
	}
	for _, entry := range listed {
		if entry == AnyHost {
			return true
		}
		entryHost, entryPort, hasPort := strings.Cut(entry, ":")
		if entryHost != host {
			continue
		}
		if hasPort && (entryPort == port || entryPort == httpsPort && atHTTPS) || !hasPort && atHTTPS {
			return true
		}
	}
	return false
}

// hostName is a name of a host as the setting takes it: labels of letters, digits and dashes, none that starts or ends with a dash.
var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// ParseHosts reads the setting of the operator that names the hosts of GitHub Enterprise Server that an App may be used with:
// entries separated by commas, each a host name, or a host name and a port, or AnyHost alone. It lower-cases them, and refuses any
// other form, so that no pattern is taken for a host.
func ParseHosts(value string) ([]string, error) {
	var hosts []string
	for entry := range strings.SplitSeq(value, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if err := checkHostEntry(entry); err != nil {
			return nil, fmt.Errorf("%q is not a host name, with its port when it is not %s, or %s for any host: %w", entry, httpsPort, AnyHost, err)
		}
		hosts = append(hosts, normalHostEntry(entry))
	}
	return hosts, nil
}

// normalHostEntry writes an entry that checkHostEntry took in its plain form: the port of https is left out, and a port has no
// leading zeros, so that the entry is compared as it is.
func normalHostEntry(entry string) string {
	host, port, hasPort := strings.Cut(entry, ":")
	if !hasPort {
		return entry
	}
	number, _ := strconv.ParseUint(port, 10, 16)
	if strconv.FormatUint(number, 10) == httpsPort {
		return host
	}
	return host + ":" + strconv.FormatUint(number, 10)
}

// checkHostEntry says what is wrong with an entry that is not AnyHost, a host name, or a host name and a port.
func checkHostEntry(entry string) error {
	if entry == AnyHost {
		return nil
	}
	host, port, hasPort := strings.Cut(entry, ":")
	if !hostName.MatchString(host) {
		return errors.New("the host is not made of labels of letters, digits and dashes")
	}
	// A name of one or two labels is looked for in the namespace of the pod first, by the search path of its resolver, where a Service
	// or a pod that whoever writes a Treebind makes can answer to it.
	if strings.Count(host, ".") < 2 {
		return errors.New("the host has fewer than three labels, so it is not a fully qualified name")
	}
	if hasPort {
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
			return errors.New("the port is not a number from 1 to 65535")
		}
	}
	return nil
}
