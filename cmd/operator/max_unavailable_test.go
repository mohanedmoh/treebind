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
	"regexp"
	"strings"
	"testing"
)

// One sync pod at a time unless it is said, and an install.yaml or a chart of an older release sets nothing. A value
// that is not a whole number of 1 or more stops the operator, so that a typo does not replace every sync pod at once,
// or none.
func TestTheLimitOfSyncPodsReplacedAtATimeIsOneUnlessItIsSaid(t *testing.T) {
	for value, want := range map[string]int{"": 1, "1": 1, "3": 3, "250": 250} {
		got, err := parseMaxUnavailable(value)
		if err != nil || got != want {
			t.Errorf("%q: %v, %v, want %v and no error", value, got, err, want)
		}
	}
	for _, value := range []string{"0", "-1", "two", "1.5", " 2", "25%"} {
		if _, err := parseMaxUnavailable(value); err == nil || !strings.Contains(err.Error(), maxUnavailableEnv) {
			t.Errorf("%q: error %v, want one that names %s", value, err, maxUnavailableEnv)
		}
	}
}

// main cannot be run in a test, so this holds the wiring as it reads: the flag defaults to the variable, a bad value
// stops the operator, and the reconcile of the spec gets the setting. The poller does not need it: a template that
// waits says so on its StatefulSet.
func TestTheLimitOfSyncPodsReplacedAtATimeReachesTheReconcileOfTheSpec(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, want := range []string{
		`flag.StringVar(&maxUnavailable, "agent-max-unavailable", os.Getenv(maxUnavailableEnv)`,
		`parseMaxUnavailable(maxUnavailable)`,
		`Invalid --agent-max-unavailable`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("main.go does not hold %q", want)
		}
	}
	// gofmt aligns the fields of a struct, so the space after the colon is not fixed.
	field := regexp.MustCompile(`AgentMaxUnavailable:\s+agentMaxUnavailable,`)
	if got := len(field.FindAllString(text, -1)); got != 1 {
		t.Errorf("main.go gives the setting to %d controllers, want 1", got)
	}
}
