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
	"strings"
	"testing"
)

const (
	acme       = "acme"
	dashboards = "dashboards"
)

func TestAPIBaseIsOfTheHostOfTheRepositoryAndOnlyOfIt(t *testing.T) {
	for url, want := range map[string]string{
		repositoryURL:                                 apiGitHub,
		"https://GitHub.com/acme/dashboards":          apiGitHub,
		"https://acme.ghe.com/acme/dashboards.git":    "https://api.acme.ghe.com",
		"https://ghe.example.org/acme/dashboards.git": "https://ghe.example.org/api/v3",
		"https://ghe.example.org:8443/acme/x.git":     "https://ghe.example.org:8443/api/v3",
		"https://[fd00::1]:8443/acme/x.git":           "https://[fd00::1]:8443/api/v3",
		// A host that only looks like one of GitHub's is a server of its own.
		"https://github.com.example.org/acme/x.git": "https://github.com.example.org/api/v3",
		"https://evilgithub.com/acme/x.git":         "https://evilgithub.com/api/v3",
		"https://ghe.com/acme/x.git":                "https://ghe.com/api/v3",
	} {
		if got, err := APIBase(url); err != nil || got != want {
			t.Errorf("APIBase(%q) = %q, %v, want %q", url, got, err, want)
		}
	}
	for _, url := range []string{"ssh://git@github.com/acme/x.git", "http://github.com/acme/x.git", "github.com/acme/x", "https:///acme/x", ""} {
		if got, err := APIBase(url); err == nil || !strings.Contains(err.Error(), "https://") {
			t.Errorf("APIBase(%q) = %q, %v, want an error that asks for an https:// address", url, got, err)
		}
	}
}

func TestRepositoryIsTheNameThatTheTokenIsNarrowedTo(t *testing.T) {
	for url, want := range map[string][2]string{
		repositoryURL:                             {acme, dashboards},
		"https://github.com/acme/dashboards":      {acme, dashboards},
		"https://github.com/acme/dashboards/":     {acme, dashboards},
		"https://github.com/Acme/Dash.boards.git": {"Acme", "Dash.boards"},
		"https://github.com/a-b/c_d.git":          {"a-b", "c_d"},
	} {
		if owner, name, err := Repository(url); err != nil || [2]string{owner, name} != want {
			t.Errorf("Repository(%q) = %q, %q, %v, want %v", url, owner, name, err, want)
		}
	}
	for _, url := range []string{
		"https://github.com/acme", "https://github.com/", "https://github.com/acme/x/y", "https://github.com/acme/.git",
		"https://github.com/acme/..", "https://github.com/acme/%2e%2e", "https://github.com/acme/a%20b", "https://github.com/acme/a b",
	} {
		if owner, name, err := Repository(url); err == nil {
			t.Errorf("Repository(%q) = %q, %q, want an error", url, owner, name)
		}
	}
}
