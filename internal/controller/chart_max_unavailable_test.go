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
	"strings"
	"testing"
)

// maxUnavailableVariable is the variable of the operator that says how many sync pods it replaces at a time for a change
// of its own (docs/adr/0060), which cmd/operator reads.
const maxUnavailableVariable = "AGENT_MAX_UNAVAILABLE"

// atMaxUnavailable is where Helm says that the schema refused the value.
const atMaxUnavailable = "/agent/maxUnavailable"

// maxUnavailableLimit is the largest number that the schema takes, far more than the Treebinds of a cluster.
const maxUnavailableLimit = 1000000

// The kustomize base, and so install.yaml, sets the variable to 1, where a user can see it and change it, and the chart
// sets it from agent.maxUnavailable, which is 1 by default.
func TestTheBaseAndTheChartReplaceOneSyncPodAtATimeAndTheChartTakesItFromItsValue(t *testing.T) {
	config := configDeployment(t)
	got, ok := envValue(container(t, "config/manager/manager.yaml", config.Spec.Template.Spec.Containers).Env, maxUnavailableVariable)
	if !ok || got != "1" {
		t.Errorf("config/manager/manager.yaml sets %s to %q (set: %v), want \"1\"", maxUnavailableVariable, got, ok)
	}
	values := defaultValues(t)
	if values.Agent.MaxUnavailable == nil || *values.Agent.MaxUnavailable != 1 {
		t.Errorf("agent.maxUnavailable is %v in values.yaml, want 1", values.Agent.MaxUnavailable)
	}
	template := chartDeployment(t, values)
	fromValues, ok := envValue(container(t, "the chart's Deployment template", template.Spec.Template.Spec.Containers).Env,
		maxUnavailableVariable)
	if !ok || !strings.Contains(fromValues, "Values_agent_maxUnavailable") {
		t.Errorf("%s of the chart is %q (set: %v), which is not made from agent.maxUnavailable", maxUnavailableVariable, fromValues, ok)
	}
}

// Real Helm writes the number as the operator reads it, whether it came as a number or as a string, and 1 for no value,
// also for a release whose values have no agent.maxUnavailable, as helm upgrade --reuse-values of a release before it
// gives.
func TestRealHelmGivesTheOperatorTheNumberOfSyncPodsToReplaceAtATime(t *testing.T) {
	helmBinary(t)
	for name, test := range map[string]struct {
		values map[string]any
		want   string
	}{
		"the default":         {nil, "1"},
		"a number":            {maxUnavailableValue(3), "3"},
		"a number as a word":  {maxUnavailableValue("12"), "12"},
		"the largest number":  {maxUnavailableValue(maxUnavailableLimit), "1000000"},
		"taken away":          {maxUnavailableValue(nil), "1"},
		"an empty string too": {maxUnavailableValue(""), "1"},
	} {
		t.Run(name, func(t *testing.T) {
			output, stderr, err := helmTemplate(t, test.values)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, stderr)
			}
			if got := managerEnv(t, output, maxUnavailableVariable); got != test.want {
				t.Errorf("%s is %q, want %q", maxUnavailableVariable, got, test.want)
			}
		})
	}
}

// The schema refuses what the operator would refuse at start, so that a typo fails the upgrade and not the operator. A
// number above maxUnavailableLimit is refused too: Sprig's int turns a number that does not fit into 0 or a negative one,
// which the operator refuses at start, after Helm has said that the upgrade went well.
func TestRealHelmRefusesANumberOfSyncPodsToReplaceThatIsNotOneOrMore(t *testing.T) {
	helmBinary(t)
	const notAWholeNumber = "does not match pattern"
	for _, test := range []struct {
		value any
		says  string
	}{
		{0, "minimum: got 0, want 1"},
		{-1, "minimum: got -1, want 1"},
		{"0", notAWholeNumber},
		{"many", notAWholeNumber},
		{"25%", notAWholeNumber},
		{1.5, "got number, want"},
		{true, "got boolean, want"},
		{maxUnavailableLimit + 1, "maximum: got"},
		{"1000001", notAWholeNumber},
		{"99999999999999999999", notAWholeNumber},
		{1e20, "maximum: got"},
	} {
		_, said, err := helmTemplate(t, maxUnavailableValue(test.value))
		refusedBySchema(t, said, err, atMaxUnavailable, test.says)
	}
}

// maxUnavailableValue is the values of the chart with agent.maxUnavailable set to the value.
func maxUnavailableValue(value any) map[string]any {
	return map[string]any{agentValuesKey: map[string]any{"maxUnavailable": value}}
}
