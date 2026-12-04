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
	"regexp"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

// docs/operator-replicas.md gives a values file that makes the spread of the operator's replicas required, and says that it
// is the default spread of the chart with DoNotSchedule in place of ScheduleAnyway. A spread whose selector counts no pod
// keeps nothing apart and says nothing, so these tests hold the file to the default of values.yaml, and have real Helm put it
// on the pods of the operator.

const operatorReplicasPage = "operator-replicas.md"

// requiredSpreadOnPage is the values file of the page that sets manager.topologySpreadConstraints: a fenced yaml block that
// starts with the two keys.
func requiredSpreadOnPage(t *testing.T) string {
	t.Helper()
	blocks := regexp.MustCompile("(?ms)^```yaml\n(manager:\n  topologySpreadConstraints:\n.*?)^```$").
		FindAllStringSubmatch(pageOf(t, operatorReplicasPage), -1)
	if len(blocks) != 1 {
		t.Fatalf("docs/%s has %d yaml blocks that set manager.topologySpreadConstraints, want 1", operatorReplicasPage, len(blocks))
	}
	return blocks[0][1]
}

func TestTheRequiredSpreadOfTheDocsIsTheDefaultSpreadThatDoesNotSchedule(t *testing.T) {
	var documented chartValues
	if err := yaml.UnmarshalStrict([]byte(requiredSpreadOnPage(t)), &documented); err != nil {
		t.Fatalf("the values file of docs/%s does not parse as values of the chart: %v", operatorReplicasPage, err)
	}
	want := defaultValues(t).Manager.TopologySpreadConstraints
	for i := range want {
		want[i].WhenUnsatisfiable = corev1.DoNotSchedule
	}
	if asJSON(documented.Manager.TopologySpreadConstraints) != asJSON(want) {
		t.Errorf("the required spread of docs/%s is not the default spread with %s\n  the page: %s\n  want:     %s",
			operatorReplicasPage, corev1.DoNotSchedule, asJSON(documented.Manager.TopologySpreadConstraints), asJSON(want))
	}
}

func TestRealHelmPutsTheRequiredSpreadOfTheDocsOnThePodsOfTheOperator(t *testing.T) {
	helmBinary(t)
	output, said, err := helmTemplateText(t, requiredSpreadOnPage(t))
	if err != nil {
		t.Fatalf("helm template with the values file of docs/%s failed: %v\n%s", operatorReplicasPage, err, said)
	}
	var deployments []appsv1.Deployment
	for _, document := range helmDocuments(output) {
		var object appsv1.Deployment
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			t.Fatalf("a document of helm template does not parse: %v\n%s", err, document)
		}
		if object.Kind == kindDeployment {
			deployments = append(deployments, object)
		}
	}
	if len(deployments) != 1 {
		t.Fatalf("helm template wrote %d Deployments, want the one of the operator", len(deployments))
	}
	pod := deployments[0].Spec.Template
	constraints := pod.Spec.TopologySpreadConstraints
	if len(constraints) != 1 {
		t.Fatalf("the Deployment has %d topology spread constraints, want the one of the page: %s", len(constraints), asJSON(constraints))
	}
	constraint := constraints[0]
	if constraint.WhenUnsatisfiable != corev1.DoNotSchedule || constraint.TopologyKey != corev1.LabelHostname ||
		constraint.MaxSkew != 1 || !slices.Equal(constraint.MatchLabelKeys, []string{appsv1.DefaultDeploymentUniqueLabelKey}) {
		t.Errorf("the Deployment does not spread its pods over nodes as the page says: %s", asJSON(constraint))
	}
	selector, err := metav1.LabelSelectorAsSelector(constraint.LabelSelector)
	if err != nil || constraint.LabelSelector == nil || len(constraint.LabelSelector.MatchLabels) == 0 {
		t.Fatalf("the constraint has the label selector %s, which counts no pod or every pod: %v", asJSON(constraint.LabelSelector), err)
	}
	if !selector.Matches(labels.Set(pod.Labels)) {
		t.Errorf("the constraint counts the pods with %v, which the pods of the operator, with %v, do not carry",
			constraint.LabelSelector.MatchLabels, pod.Labels)
	}
}
