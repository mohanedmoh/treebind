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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/pace"
)

const (
	paceHost  = "forge.example.net"
	paceURL   = "https://forge.example.net/a/b.git"
	paceOther = "git.example.net"
)

func TestTheBudgetOfTheOperatorIs600PollsAMinuteUnlessItIsSaid(t *testing.T) {
	cases := []struct {
		perMinute, byHost string
		want              HostBudget
	}{
		{"", "", HostBudget{PollsPerMinute: 600}},
		{"0", "", HostBudget{}},
		{"1000000", "", HostBudget{PollsPerMinute: 1_000_000}},
		{"1200", "forge.example.net=900, Git.Example.net.=0", HostBudget{
			PollsPerMinute: 1200, Hosts: map[string]int{paceHost: 900, paceOther: 0},
		}},
		{" 30 ", " ::1=5, ", HostBudget{PollsPerMinute: 30, Hosts: map[string]int{"::1": 5}}},
	}
	for _, c := range cases {
		got, err := ParseHostBudget(c.perMinute, c.byHost)
		if err != nil {
			t.Errorf("ParseHostBudget(%q, %q) = %v", c.perMinute, c.byHost, err)
			continue
		}
		if got.PollsPerMinute != c.want.PollsPerMinute || !maps.Equal(got.Hosts, c.want.Hosts) {
			t.Errorf("ParseHostBudget(%q, %q) = %+v, want %+v", c.perMinute, c.byHost, got, c.want)
		}
	}
}

func TestABudgetThatCannotBeMeantIsRefused(t *testing.T) {
	for _, perMinute := range []string{"-1", "x", "1000001", "1.5", "600/min"} {
		if _, err := ParseHostBudget(perMinute, ""); err == nil {
			t.Errorf("ParseHostBudget(%q) took it", perMinute)
		}
	}
	for _, byHost := range []string{
		"h.example", "h.example=", "=5", ".=5", "a=1,a=2", "a=1,A.=2", "h.example:22=5", "https://h.example=5",
		"h.example/a=5", "git@h.example=5", "a b=5", "h.example=-1", "h.example=1000001", "[::1]=5",
	} {
		if budget, err := ParseHostBudget("", byHost); err == nil {
			t.Errorf("ParseHostBudget with the hosts %q = %+v, want it refused", byHost, budget)
		}
	}
}

func TestABudgetIsOfTheHostWhenItIsNamed(t *testing.T) {
	budget := HostBudget{PollsPerMinute: 600, Hosts: map[string]int{paceHost: 900, paceOther: 0}}
	for host, want := range map[string]int{paceHost: 900, paceOther: 0, "h.example": 600} {
		if got := budget.of(host); got != want {
			t.Errorf("of(%q) = %d, want %d", host, got, want)
		}
	}
}

func TestTheHostOfARepositoryIsItsNameWithoutUserPortOrFinalDot(t *testing.T) {
	for url, want := range map[string]string{
		"ssh://git@Forge.Example.net:22/a/b.git": paceHost,
		"https://forge.example.net./a/b":         paceHost,
		"https://GIT.example.net:8443/r":         paceOther,
		"ssh://git@[::1]/r":                      "::1",
		"https:///r":                             "",
		"not an address":                         "",
		"::":                                     "",
		"":                                       "",
	} {
		if got := gitHostOf(url); got != want {
			t.Errorf("gitHostOf(%q) = %q, want %q", url, got, want)
		}
	}
}

// pollers makes count Treebinds of the namespace that pull the address at the interval; an interval of zero is unset.
func pollers(namespace, url string, interval time.Duration, count int) []treebindv1alpha1.Treebind {
	treebinds := make([]treebindv1alpha1.Treebind, 0, count)
	for i := range count {
		t := treebindv1alpha1.Treebind{}
		t.Namespace, t.Name = namespace, fmt.Sprintf("v%d-%s", i, interval)
		t.Spec.Repository.URL = url
		if interval > 0 {
			t.Spec.Sync.Interval = &metav1.Duration{Duration: interval}
		}
		treebinds = append(treebinds, t)
	}
	return treebinds
}

func floorOfNamespace(floors map[paceGroup]time.Duration, namespace, host string) time.Duration {
	return floors[paceGroup{namespace: namespace, host: host}]
}

func TestTheFloorsShareTheBudgetOfAHostFairly(t *testing.T) {
	cases := []struct {
		name      string
		treebinds []treebindv1alpha1.Treebind
		budget    *HostBudget // nil is 600 polls a minute
		want      map[paceGroup]time.Duration
	}{
		{name: "within the budget", treebinds: pollers("a", paceURL, 30*time.Second, 300), want: nil},
		{name: "the default interval of the CRD", treebinds: pollers("a", paceURL, 0, 1000),
			want: map[paceGroup]time.Duration{{"a", paceHost}: 100 * time.Second}},
		{name: "twice the budget", treebinds: pollers("a", paceURL, 30*time.Second, 1000),
			want: map[paceGroup]time.Duration{{"a", paceHost}: 100 * time.Second}},
		// 60 / (600 / 520) is a little over 52 in floating point, and is 52.
		{name: "a floor of whole seconds is not rounded up by the error of the division", treebinds: pollers("a", paceURL, 30*time.Second, 520),
			want: map[paceGroup]time.Duration{{"a", paceHost}: 52 * time.Second}},
		{name: "a namespace with few keeps its interval",
			treebinds: append(pollers("a", paceURL, 30*time.Second, 900), pollers("b", paceURL, 30*time.Second, 10)...),
			want:      map[paceGroup]time.Duration{{"a", paceHost}: 94 * time.Second}},
		{name: "the short intervals of a namespace share what its long ones leave",
			treebinds: append(pollers("a", paceURL, 30*time.Second, 100), pollers("a", paceURL, time.Second, 20)...),
			want:      map[paceGroup]time.Duration{{"a", paceHost}: 3 * time.Second}},
		{name: "a budget of its own for a host", treebinds: pollers("a", paceURL, 30*time.Second, 1000),
			budget: &HostBudget{PollsPerMinute: 600, Hosts: map[string]int{paceHost: 1200}},
			want:   map[paceGroup]time.Duration{{"a", paceHost}: 50 * time.Second}},
		{name: "a host that is left alone", treebinds: pollers("a", paceURL, 30*time.Second, 1000),
			budget: &HostBudget{PollsPerMinute: 600, Hosts: map[string]int{paceHost: 0}}},
		{name: "a budget that is off", treebinds: pollers("a", paceURL, time.Second, 1000), budget: &HostBudget{}},
		{name: "two addresses of one host are one host",
			treebinds: append(pollers("a", paceURL, 30*time.Second, 151), pollers("b", "ssh://git@Forge.Example.net./c", 30*time.Second, 150)...),
			want:      map[paceGroup]time.Duration{{"a", paceHost}: 31 * time.Second}},
		{name: "a floor is no longer than a day", treebinds: pollers("a", paceURL, 30*time.Second, 2000),
			budget: &HostBudget{PollsPerMinute: 1}, want: map[paceGroup]time.Duration{{"a", paceHost}: pace.Max}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			budget := HostBudget{PollsPerMinute: 600}
			if c.budget != nil {
				budget = *c.budget
			}
			if got := floorsOf(c.treebinds, budget); !maps.Equal(got, c.want) {
				t.Errorf("floorsOf = %v, want %v", got, c.want)
			}
		})
	}
}

func TestATreebindThatIsGoingAwayOrNamesNoHostIsNotCounted(t *testing.T) {
	treebinds := pollers("a", paceURL, 30*time.Second, 300)
	gone := pollers("a", paceURL, time.Second, 100)
	now := metav1.Now()
	for i := range gone {
		gone[i].DeletionTimestamp = &now
	}
	treebinds = append(append(treebinds, gone...), pollers("a", "not an address", time.Second, 100)...)

	if got := floorsOf(treebinds, HostBudget{PollsPerMinute: 600}); len(got) != 0 {
		t.Errorf("floorsOf = %v, want none: the others are within the budget", got)
	}
}

// However many Treebinds another namespace makes, a namespace that asks for less than its equal share of the budget keeps its
// interval (R-19).
func TestAnotherNamespaceDoesNotRaiseTheFloorOfOneThatAsksForLittle(t *testing.T) {
	quiet := pollers("quiet", paceURL, 30*time.Second, 10)
	for _, count := range []int{1, 100, 1000, 100_000} {
		got := floorsOf(append(pollers("loud", paceURL, time.Second, count), quiet...), HostBudget{PollsPerMinute: 600})
		if floor := floorOfNamespace(got, "quiet", paceHost); floor != 0 {
			t.Errorf("with %d Treebinds in another namespace the floor of the quiet one is %v, want none", count, floor)
		}
	}
}

func TestAFloorIsPublishedInSteps(t *testing.T) {
	s := time.Second
	for _, c := range []struct{ previous, computed, want time.Duration }{
		{0, 0, 0},
		{100 * s, 0, 0},
		{0, 100 * s, 100 * s},
		{100 * s, 101 * s, 112 * s}, // a rise is told a tenth higher, so that the next few do not rewrite it
		{100 * s, 100 * s, 100 * s},
		{112 * s, 101 * s, 112 * s},
		{100 * s, 80 * s, 100 * s},
		{100 * s, 79 * s, 79 * s},
		{80000 * s, 86000 * s, pace.Max},
	} {
		if got := publishedFloor(c.previous, c.computed); got != c.want {
			t.Errorf("publishedFloor(%v, %v) = %v, want %v", c.previous, c.computed, got, c.want)
		}
	}
}
