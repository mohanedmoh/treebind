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
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The variables of the operator that set the budget of polls a minute of the Git hosts (docs/adr/0091), which
// cmd/operator reads.
const (
	hostPollsVariable       = "GIT_HOST_POLLS_PER_MINUTE"
	hostPollsByHostVariable = "GIT_HOST_POLLS_PER_MINUTE_BY_HOST"
)

// ownBudgetHost is a host that a case gives a budget of its own.
const ownBudgetHost = "code.example.net"

// The kustomize base, and so install.yaml, and the chart set the default budget of the operator, where a user can see it
// and change it, and no host with its own.
func TestTheBaseAndTheChartSetTheDefaultBudgetOfAGitHost(t *testing.T) {
	config := container(t, "config/manager/manager.yaml", configDeployment(t).Spec.Template.Spec.Containers).Env
	want := strconv.Itoa(DefaultPollsPerMinute)
	if got, ok := envValue(config, hostPollsVariable); !ok || got != want {
		t.Errorf("config/manager/manager.yaml sets %s to %q (set: %v), want %q", hostPollsVariable, got, ok, want)
	}
	if got, ok := envValue(config, hostPollsByHostVariable); !ok || got != "" {
		t.Errorf("config/manager/manager.yaml sets %s to %q (set: %v), want it empty", hostPollsByHostVariable, got, ok)
	}

	values := defaultValues(t)
	if polls := values.GitHostBudget.PollsPerMinute; polls == nil || *polls != DefaultPollsPerMinute {
		t.Errorf("gitHostBudget.pollsPerMinute is %v in values.yaml, want %d", polls, DefaultPollsPerMinute)
	}
	if hosts := values.GitHostBudget.Hosts; hosts == nil || len(hosts) != 0 {
		t.Errorf("gitHostBudget.hosts is %v in values.yaml, want {}", hosts)
	}
	template := chartDeployment(t, values)
	env := container(t, "the chart's Deployment template", template.Spec.Template.Spec.Containers).Env
	for variable, from := range map[string]string{
		hostPollsVariable:       "include_treebind_gitHostPollsPerMinute",
		hostPollsByHostVariable: "include_treebind_gitHostPollsByHost",
	} {
		if got, ok := envValue(env, variable); !ok || !strings.Contains(got, from) {
			t.Errorf("%s of the chart is %q (set: %v), which is not made by %s", variable, got, ok, from)
		}
	}
}

// Real Helm writes the two settings as the operator reads them, whether a number came as a number or as a word, and the
// default budget for no value, also for a release whose values have no gitHostBudget, as helm upgrade --reuse-values of
// a release before it gives. The hosts are written in one order, so that an upgrade that changes none replaces no pod of
// the operator.
func TestRealHelmGivesTheOperatorTheBudgetOfTheGitHosts(t *testing.T) {
	helmBinary(t)
	for name, test := range map[string]struct {
		values     string
		args       []string
		polls      string
		byHost     string
		wantBudget HostBudget
	}{
		"as it comes":   {polls: "600", wantBudget: HostBudget{PollsPerMinute: 600}},
		"no block":      {values: "gitHostBudget: null", polls: "600", wantBudget: HostBudget{PollsPerMinute: 600}},
		"no number":     {values: "gitHostBudget: {pollsPerMinute: null}", polls: "600", wantBudget: HostBudget{PollsPerMinute: 600}},
		"an empty word": {values: `gitHostBudget: {pollsPerMinute: ""}`, polls: "600", wantBudget: HostBudget{PollsPerMinute: 600}},
		"no budget":     {values: "gitHostBudget: {pollsPerMinute: 0}", polls: "0"},
		"a word":        {values: `gitHostBudget: {pollsPerMinute: "900"}`, polls: "900", wantBudget: HostBudget{PollsPerMinute: 900}},
		"the largest": {values: "gitHostBudget: {pollsPerMinute: 1000000}", polls: "1000000",
			wantBudget: HostBudget{PollsPerMinute: 1_000_000}},
		"hosts of their own": {
			values: `gitHostBudget: {hosts: {forge.example.net: 900, code.example.net: 0, "2001:db8::1": "1000000"}}`,
			polls:  "600", byHost: "2001:db8::1=1000000,code.example.net=0,forge.example.net=900",
			wantBudget: HostBudget{PollsPerMinute: 600,
				Hosts: map[string]int{"2001:db8::1": 1_000_000, ownBudgetHost: 0, paceHost: 900}},
		},
		"a host with --set": {
			args:  []string{"--set", `gitHostBudget.hosts.code\.example\.net=900`},
			polls: "600", byHost: ownBudgetHost + "=900",
			wantBudget: HostBudget{PollsPerMinute: 600, Hosts: map[string]int{ownBudgetHost: 900}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := managerEnvOf(t, test.values, test.args...)

			polls, byHost := env[hostPollsVariable], env[hostPollsByHostVariable]
			if polls != test.polls || byHost != test.byHost {
				t.Errorf("%s = %q and %s = %q, want %q and %q",
					hostPollsVariable, polls, hostPollsByHostVariable, byHost, test.polls, test.byHost)
			}
			budget, err := ParseHostBudget(polls, byHost)
			if err != nil || !reflect.DeepEqual(budget, test.wantBudget) {
				t.Errorf("the operator reads %+v, %v, want %+v", budget, err, test.wantBudget)
			}
		})
	}
}

// The schema refuses what the operator would refuse at start, and a host that could match no address, so that a typo
// fails the upgrade and not the operator, and does not stay without effect.
func TestRealHelmRefusesABudgetOfAGitHostThatTheOperatorWouldNotTake(t *testing.T) {
	helmBinary(t)
	const (
		atPolls = "/gitHostBudget/pollsPerMinute"
		atHosts = "/gitHostBudget/hosts"
		atHost  = "/gitHostBudget/hosts/github.com"
	)
	for _, test := range []struct{ values, at, says string }{
		{"gitHostBudget: {pollsPerMinute: -1}", atPolls, "minimum: got -1, want 0"},
		{"gitHostBudget: {pollsPerMinute: many}", atPolls, "'many' does not match pattern"},
		{`gitHostBudget: {pollsPerMinute: "1000001"}`, atPolls, "'1000001' does not match pattern"},
		{"gitHostBudget: {pollsPerMinute: 1000001}", atPolls, "maximum: got 1.000001"},
		{"gitHostBudget: {pollsPerMinute: 1.5}", atPolls, "got number, want"},
		{"gitHostBudget: {hosts: {github.com: -1}}", atHost, "minimum: got -1, want 0"},
		{"gitHostBudget: {hosts: {github.com: sooner}}", atHost, "'sooner' does not match pattern"},
		{"gitHostBudget: {hosts: {github.com: 1000001}}", atHost, "maximum: got 1.000001"},
		{`gitHostBudget: {hosts: {"github.com:443": 5}}`, atHosts, "additional properties 'github.com:443' not allowed"},
		{`gitHostBudget: {hosts: {"https://github.com": 5}}`, atHosts, "additional properties 'https://github.com' not allowed"},
		{`gitHostBudget: {hosts: {"github.com,git.example.com": 5}}`, atHosts, "not allowed"},
		{`gitHostBudget: {hosts: {"git@github.com": 5}}`, atHosts, "additional properties 'git@github.com' not allowed"},
	} {
		_, said, err := helmTemplateText(t, test.values)
		refusedBySchema(t, said, err, test.at, test.says)
	}
}
