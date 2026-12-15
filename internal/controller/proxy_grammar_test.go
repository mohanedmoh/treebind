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

package controller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/mohanedmoh/treebind/internal/agent/reach"
)

// walk follows keys of maps and indexes of lists through what yaml.Unmarshal gave.
func walk(t *testing.T, node any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch key := step.(type) {
		case string:
			object, ok := node.(map[string]any)
			if !ok || object[key] == nil {
				t.Fatalf("the CRD has no %q on the way to the rule of httpsProxy", key)
			}
			node = object[key]
		case int:
			list, ok := node.([]any)
			if !ok || key >= len(list) {
				t.Fatalf("the CRD has no item %d on the way to the rule of httpsProxy", key)
			}
			node = list[key]
		}
	}
	return node
}

// The agent refuses an address that the API server takes, and the pod then fails to start with a message that the user
// has to find. CEL and Go both read RE2, so one pattern is one set of addresses; the port range is the same two numbers.
func TestTheRuleOfTheAPIAndTheAgentTakeTheSameProxyAddresses(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "bases", "treebind.example.org_treebinds.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd map[string]any
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}

	rule, _ := walk(t, crd, "spec", "versions", 0, "schema", "openAPIV3Schema", "properties", "spec", "properties",
		"agent", "properties", "network", "properties", "httpsProxy", "x-kubernetes-validations", 0, "rule").(string)

	for _, want := range []string{
		"self.matches('" + reach.ProxyAddressPattern + "')",
		"int(self.substring(self.lastIndexOf(':') + 1)) >= 1",
		"int(self.substring(self.lastIndexOf(':') + 1)) <= 65535",
	} {
		if !strings.Contains(rule, want) {
			t.Errorf("the rule of httpsProxy in the CRD is %q, which does not hold %q of reach.ProxyTarget", rule, want)
		}
	}
}
