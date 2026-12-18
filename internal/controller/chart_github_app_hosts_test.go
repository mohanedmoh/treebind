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

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// managerEnvOf renders the chart with real Helm and returns the environment of the container of the operator.
func managerEnvOf(t *testing.T, values string, args ...string) map[string]string {
	t.Helper()
	helmBinary(t)
	stdout, said, err := helmTemplateText(t, values, args...)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	for document := range strings.SplitSeq(stdout, "\n---\n") {
		var deployment appsv1.Deployment
		if yaml.Unmarshal([]byte(document), &deployment) != nil || deployment.Kind != "Deployment" {
			continue
		}
		env := map[string]string{}
		for _, variable := range deployment.Spec.Template.Spec.Containers[0].Env {
			env[variable.Name] = variable.Value
		}
		return env
	}
	t.Fatal("the chart rendered no Deployment")
	return nil
}

const githubAppHostsVariable = "AGENT_GITHUB_APP_HOSTS"

// The hosts that a GitHub App may be used with, besides GitHub's own, are none unless the installation names them, and the chart
// passes the list to the operator as the one variable that it reads (docs/adr/0081).
func TestTheChartPassesTheHostsOfAGitHubAppToTheOperator(t *testing.T) {
	for name, test := range map[string]struct {
		values string
		args   []string
		want   string
	}{
		"nothing set":          {"", nil, ""},
		"an empty list":        {"agent: {githubAppHosts: []}", nil, ""},
		"null":                 {"agent: {githubAppHosts: null}", nil, ""},
		"a host":               {"", []string{"--set", "agent.githubAppHosts={" + enterpriseHost + "}"}, enterpriseHost},
		"two hosts and a port": {"agent: {githubAppHosts: [" + enterpriseHost + ", 'other.example.org:8443']}", nil, enterpriseHost + ",other.example.org:8443"},
		"any host":             {"agent: {githubAppHosts: ['*']}", nil, "*"},
	} {
		t.Run(name, func(t *testing.T) {
			env := managerEnvOf(t, test.values, test.args...)

			got, set := env[githubAppHostsVariable]
			if !set || got != test.want {
				t.Errorf("%s = %q (set %t), want %q", githubAppHostsVariable, got, set, test.want)
			}
		})
	}
}

// The installation with kustomize says the same, with the same default, so that the two ways of installing do not differ.
func TestTheKustomizeBaseHasTheSameSettingOfTheHostsOfAGitHubApp(t *testing.T) {
	var found bool
	for _, container := range configDeployment(t).Spec.Template.Spec.Containers {
		for _, variable := range container.Env {
			if variable.Name == githubAppHostsVariable {
				found = true
				if variable.Value != "" || variable.ValueFrom != nil {
					t.Errorf("%s of config/manager is %+v, want it empty by default", githubAppHostsVariable, variable)
				}
			}
		}
	}
	if !found {
		t.Errorf("config/manager/manager.yaml does not set %s", githubAppHostsVariable)
	}
}
