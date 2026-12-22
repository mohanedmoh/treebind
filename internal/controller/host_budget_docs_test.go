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
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/pace"
)

// The page of pulling (docs/pull.md) says the budget of polls a minute of a Git host, how it is shared and what it does to
// some sets of Treebinds. These tests hold its numbers to the code.

// budgetSection is the section of the page of pulling that says what the budget of a Git host is.
func budgetSection(t *testing.T) string {
	t.Helper()
	_, section, found := strings.Cut(readRepoFile(t, docsDir, "pull.md"), "\n## A budget for each Git host\n")
	if !found {
		t.Fatal("docs/pull.md has no section called A budget for each Git host")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	return section
}

func TestThePullingPageSaysTheNumbersOfTheBudgetOfAGitHost(t *testing.T) {
	section := strings.Join(strings.Fields(budgetSection(t)), " ")
	if publishUp != 1.1 || publishDown != 0.8 || crowdedAt != 0.9 || statusKeysRepublish != 10*time.Minute {
		t.Error("the page says a tenth higher, a fifth lower, nine tenths of the budget and 10 minutes: change it and this test")
	}
	for _, words := range []string{
		fmt.Sprintf("**%d polls a minute**", DefaultPollsPerMinute),
		"a tenth higher", "by a fifth", "nine tenths", "within 10 minutes",
		"GIT_HOST_POLLS_PER_MINUTE", "GIT_HOST_POLLS_PER_MINUTE_BY_HOST",
		"gitHostBudget", pace.Key, "spec.sync.interval",
	} {
		if !strings.Contains(section, words) {
			t.Errorf("the section does not say %q", words)
		}
	}
}

// Each row of the table of the page is what the operator does to such a set of Treebinds with the default budget.
func TestThePullingPageShowsWhatTheBudgetDoes(t *testing.T) {
	section := budgetSection(t)
	const slow, fast = 30 * time.Second, time.Second
	for _, test := range []struct {
		row   string
		asked map[string]map[time.Duration]int
		// floors are the namespaces that have a floor, and what it is.
		floors map[string]time.Duration
	}{
		{
			row:   "| 200 Treebinds at 30s (400 polls a minute) | Nothing changes |",
			asked: map[string]map[time.Duration]int{"a": {slow: 200}},
		},
		{
			row:    "| 1,000 Treebinds at 30s (2,000 polls a minute) | Each pulls every 100s |",
			asked:  map[string]map[time.Duration]int{"a": {slow: 1000}},
			floors: map[string]time.Duration{"a": 100 * time.Second},
		},
		{
			row:    "| 900 Treebinds at 30s in one namespace and 10 at 30s in another | The 10 keep 30s, and the 900 pull every 94s |",
			asked:  map[string]map[time.Duration]int{"a": {slow: 900}, "b": {slow: 10}},
			floors: map[string]time.Duration{"a": 94 * time.Second},
		},
		{
			row:    "| 100 Treebinds at 30s and 20 at 1s, in one namespace | The 100 keep 30s, and the 20 pull every 3s |",
			asked:  map[string]map[time.Duration]int{"a": {slow: 100, fast: 20}},
			floors: map[string]time.Duration{"a": 3 * time.Second},
		},
	} {
		if !strings.Contains(section, test.row) {
			t.Errorf("the table has no row %q", test.row)
		}
		asked := pollers("none", "", 0, 0)
		for namespace, intervals := range test.asked {
			for interval, count := range intervals {
				asked = append(asked, pollers(namespace, paceURL, interval, count)...)
			}
		}
		want := map[paceGroup]time.Duration{}
		for namespace, floor := range test.floors {
			want[paceGroup{namespace: namespace, host: paceHost}] = floor
		}
		got := floorsOf(asked, HostBudget{PollsPerMinute: DefaultPollsPerMinute})
		if !maps.Equal(got, want) {
			t.Errorf("%s: the floors are %v, want %v", test.row, got, want)
		}
	}
}

// The values that the page shows are taken by the chart and read by the operator.
func TestRealHelmTakesTheBudgetThatThePullingPageShows(t *testing.T) {
	helmBinary(t)
	_, block, found := strings.Cut(budgetSection(t), "```yaml\n")
	block, _, closed := strings.Cut(block, "```")
	if !found || !closed {
		t.Fatal("the section has no values in yaml")
	}
	env := managerEnvOf(t, block)
	budget, err := ParseHostBudget(env[hostPollsVariable], env[hostPollsByHostVariable])
	want := HostBudget{PollsPerMinute: 600, Hosts: map[string]int{"github.com": 900, "git.example.com": 0}}
	if err != nil || budget.PollsPerMinute != want.PollsPerMinute || !maps.Equal(budget.Hosts, want.Hosts) {
		t.Errorf("the operator reads %+v, %v, want %+v", budget, err, want)
	}
}
