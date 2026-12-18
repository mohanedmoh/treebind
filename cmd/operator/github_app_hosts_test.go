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

package main

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// enterpriseHost is a host of a GitHub Enterprise Server.
const enterpriseHost = "ghe.example.org"

// The hosts that a GitHub App may be used with, besides GitHub's own, are none unless the
// installation names them, and a value that is not a list of host names stops the operator, so that
// a typo does not leave the JWT of an App free to go where it should not.
func TestTheHostsOfAGitHubAppAreNoneUnlessTheInstallationNamesThem(t *testing.T) {
	for value, want := range map[string][]string{
		"": nil, " ": nil, enterpriseHost: {enterpriseHost}, "*": {"*"},
		"GHE.example.org, b.example.org:8443": {enterpriseHost, "b.example.org:8443"},
	} {
		got, err := parseGitHubAppHosts(value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q, %v, want %q and no error", value, got, err, want)
		}
	}
	for _, value := range []string{"*.example.org", "https://" + enterpriseHost, enterpriseHost + ":0", "[::1]"} {
		if _, err := parseGitHubAppHosts(value); err == nil || !strings.Contains(err.Error(), githubAppHostsEnv) {
			t.Errorf("%q: error %v, want one that names %s", value, err, githubAppHostsEnv)
		}
	}
}

// main cannot be run in a test, so this holds the wiring as it reads: the flag defaults to the
// variable, a bad value stops the operator, and the reconcile of the spec gets the hosts. The poller
// does not: the hosts are not in the pod template.
func TestTheHostsOfAGitHubAppReachTheReconcileOfTheSpec(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, want := range []string{
		`flag.StringVar(&githubAppHosts, "github-app-hosts", os.Getenv(githubAppHostsEnv)`,
		`parseGitHubAppHosts(githubAppHosts)`,
		`Invalid --github-app-hosts`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("main.go does not hold %q", want)
		}
	}
	field := regexp.MustCompile(`GitHubAppHosts:\s+gitHubAppHosts,`)
	if got := len(field.FindAllString(text, -1)); got != 1 {
		t.Errorf("main.go gives the hosts to %d controllers, want the one that reconciles the spec", got)
	}
}
