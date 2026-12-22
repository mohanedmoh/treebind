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

	"github.com/mohanedmoh/treebind/internal/controller"
)

// Each Git host has the default budget unless the installation says another, for all of them or for one, and a setting
// that cannot be read stops the operator, saying which.
func TestTheBudgetOfAGitHostIsTheDefaultUnlessItIsSaid(t *testing.T) {
	for name, test := range map[string]struct {
		perMinute, byHost string
		want              controller.HostBudget
	}{
		"nothing set": {want: controller.HostBudget{PollsPerMinute: controller.DefaultPollsPerMinute}},
		"a number":    {perMinute: "900", want: controller.HostBudget{PollsPerMinute: 900}},
		"no budget":   {perMinute: "0", want: controller.HostBudget{}},
		"hosts of their own": {
			byHost: "git.example.com=0",
			want: controller.HostBudget{PollsPerMinute: controller.DefaultPollsPerMinute,
				Hosts: map[string]int{"git.example.com": 0}},
		},
	} {
		got, err := parseHostBudget(test.perMinute, test.byHost)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v, %v, want %+v and no error", name, got, err, test.want)
		}
	}
	for value, says := range map[[2]string]string{
		{"-1", ""}:                   gitHostPollsEnv + " and --git-host-polls-per-minute",
		{"many", ""}:                 gitHostPollsEnv + " and --git-host-polls-per-minute",
		{"", "github.com"}:           gitHostPollsByHostEnv + " and --git-host-polls-per-minute-by-host",
		{"", "github.com:443=900"}:   gitHostPollsByHostEnv + " and --git-host-polls-per-minute-by-host",
		{"600", "github.com=sooner"}: gitHostPollsByHostEnv + " and --git-host-polls-per-minute-by-host",
	} {
		if _, err := parseHostBudget(value[0], value[1]); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: error %v, want one that says %q", value, err, says)
		}
	}
}

// main cannot be run in a test, so this holds the wiring as it reads: the flags default to the variables, a bad value
// stops the operator, and what writes the floor of the agents counts the Treebinds with the budget.
func TestTheBudgetOfAGitHostReachesWhatWritesTheFloor(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, want := range []string{
		`flag.StringVar(&gitHostPolls, "git-host-polls-per-minute", os.Getenv(gitHostPollsEnv)`,
		`flag.StringVar(&gitHostPollsByHost, "git-host-polls-per-minute-by-host", os.Getenv(gitHostPollsByHostEnv)`,
		`parseHostBudget(gitHostPolls, gitHostPollsByHost)`,
		`Invalid --git-host-polls-per-minute`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("main.go does not hold %q", want)
		}
	}
	// gofmt aligns the fields of a struct, so the space after the colon is not fixed.
	pacer := regexp.MustCompile(`Pace:\s+&controller\.Pacer\{Reader: mgr\.GetClient\(\), Budget: gitHostBudget\},`)
	if got := len(pacer.FindAllString(text, -1)); got != 1 {
		t.Errorf("main.go gives the budget to %d publishers of the keys, want 1", got)
	}
}
