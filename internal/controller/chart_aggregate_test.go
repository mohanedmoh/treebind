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
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// rbac.helpers.aggregate puts the aggregation labels of Kubernetes on the helper roles, so that the built-in admin, edit
// and view roles include Treebinds (docs/rbac.md).

const (
	editorRoleFile = "rbac/treebind-editor-role.yaml"
	viewerRoleFile = "rbac/treebind-viewer-role.yaml"
	adminRoleFile  = "rbac/treebind-admin-role.yaml"
	// aggregationPrefix begins every label by which a built-in ClusterRole takes the rules of another.
	aggregationPrefix = "rbac.authorization.k8s.io/"
)

// helperValues are the values of a chart with the switches of rbac.helpers as given, and the roles namespaced or not.
func helperValues(t *testing.T, enabled, aggregate, namespaced bool) map[string]any {
	t.Helper()
	var values map[string]any
	given := fmt.Sprintf("rbac: {namespaced: %t, helpers: {enabled: %t, aggregate: %t}}", namespaced, enabled, aggregate)
	if err := yaml.Unmarshal([]byte(given), &values); err != nil {
		t.Fatal(err)
	}
	return values
}

// aggregationLabels are the labels of an object by which another role takes its rules.
func aggregationLabels(object renderedObject) map[string]string {
	labels := maps.Clone(object.Metadata.Labels)
	maps.DeleteFunc(labels, func(key, _ string) bool { return !strings.HasPrefix(key, aggregationPrefix) })
	return labels
}

func TestTheHelperRolesAreAggregatedOnlyWhenAsked(t *testing.T) {
	want := map[string]map[string]string{
		editorRoleFile: {aggregationPrefix + "aggregate-to-edit": envTrue},
		viewerRoleFile: {aggregationPrefix + "aggregate-to-view": envTrue},
		// The built-in admin role takes the rules of edit, so a label of its own would add nothing that is needed.
		adminRoleFile: {},
	}
	for file, labels := range want {
		t.Run(file, func(t *testing.T) {
			plain := rendered(t, file, helperValues(t, true, false, false))
			aggregated := rendered(t, file, helperValues(t, true, true, false))
			if len(plain) != 1 || len(aggregated) != 1 {
				t.Fatalf("%d and %d objects, want one each", len(plain), len(aggregated))
			}
			if got := aggregationLabels(plain[0]); len(got) != 0 {
				t.Errorf("without rbac.helpers.aggregate the role has %v", got)
			}
			if got := aggregationLabels(aggregated[0]); !maps.Equal(got, labels) {
				t.Errorf("with rbac.helpers.aggregate the role has %v, want %v", got, labels)
			}
			// Aggregation changes who holds the rules and not the rules.
			if !reflect.DeepEqual(plain[0].Rules, aggregated[0].Rules) {
				t.Errorf("the rules differ: %v and %v", plain[0].Rules, aggregated[0].Rules)
			}
			if aggregated[0].Kind != kindClusterRole {
				t.Errorf("kind = %s, want %s", aggregated[0].Kind, kindClusterRole)
			}
		})
	}
}

func TestTheChartRefusesAnAggregationThatWouldDoNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		values map[string]any
		says   string
	}{
		"without the helper roles": {helperValues(t, false, true, false), "rbac.helpers.enabled"},
		"with namespaced roles":    {helperValues(t, true, true, true), "rbac.namespaced"},
	} {
		for _, file := range []string{editorRoleFile, viewerRoleFile} {
			t.Run(name+" "+file, func(t *testing.T) {
				out, err := renderChart(t, file, tt.values)
				if err == nil || !strings.Contains(err.Error(), tt.says) {
					t.Errorf("render = %v, want a failure that names %s:\n%s", err, tt.says, out)
				}
			})
		}
	}
}

func TestRealHelmAggregatesTheHelperRolesAndRefusesWhatWouldDoNothing(t *testing.T) {
	helmBinary(t)
	output, said, err := helmTemplate(t, helperValues(t, true, true, false))
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	for _, label := range []string{`aggregate-to-edit: "true"`, `aggregate-to-view: "true"`} {
		if got := strings.Count(output, aggregationPrefix+label); got != 1 {
			t.Errorf("%s is on %d objects, want 1", label, got)
		}
	}
	for _, values := range []map[string]any{helperValues(t, false, true, false), helperValues(t, true, true, true)} {
		if output, said, err := helmTemplate(t, values); err == nil || !strings.Contains(said, "rbac.helpers.aggregate") {
			t.Errorf("helm template of %v = %v, want a refusal that names rbac.helpers.aggregate:\n%s%s", values, err, output, said)
		}
	}
}
