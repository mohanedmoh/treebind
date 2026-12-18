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
	"strings"
)

// APIBase is the address of the API of the host that the repository is on, and of that host only, so that the JWT of the App goes
// nowhere else: api.<host> for github.com and for the hosts of GitHub Enterprise Cloud with data residency, which are of
// *.ghe.com, and <host>/api/v3 for any other host, which is a GitHub Enterprise Server. It has no trailing slash.
func APIBase(repositoryURL string) (string, error) {
	u, err := url.Parse(repositoryURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("the address of the repository must be an https:// address that names a host")
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" || strings.HasSuffix(host, ".ghe.com") {
		suffix := ""
		if port := u.Port(); port != "" {
			suffix = ":" + port
		}
		return "https://api." + host + suffix, nil
	}
	// u.Host keeps the brackets of an address in IPv6 and the port.
	return "https://" + strings.ToLower(u.Host) + "/api/v3", nil
}

// namePart is what GitHub allows in the name of an owner and of a repository.
var namePart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Repository is the owner and the name of the repository that an address names, as owner/name with or without .git, which is
// what a token is narrowed to.
func Repository(repositoryURL string) (owner, name string, err error) {
	u, err := url.Parse(repositoryURL)
	if err != nil {
		return "", "", errors.New("the address of the repository cannot be read")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("the address of the repository must end with owner/name, and its path is %q", u.Path)
	}
	owner, name = parts[0], strings.TrimSuffix(parts[1], ".git")
	for _, part := range []string{owner, name} {
		if !namePart.MatchString(part) || part == "." || part == ".." {
			return "", "", fmt.Errorf("%q is not a name that GitHub gives an owner or a repository", part)
		}
	}
	return owner, name, nil
}
