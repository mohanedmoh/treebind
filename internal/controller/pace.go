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
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	"github.com/treebind/treebind/internal/agent/pace"
	"github.com/treebind/treebind/internal/agent/status"
)

// flooredInterval is how often the agent of the report pulls: the longer of the interval of the Treebind and the floor that
// the agent holds (docs/adr/0091). A floor that is below zero counts as none, and one longer than pace.Max, which no
// operator gives, as that.
func flooredInterval(interval time.Duration, report *status.Report) time.Duration {
	if report.PullFloorSeconds == nil {
		return interval
	}
	seconds := max(min(*report.PullFloorSeconds, int64(pace.Max/time.Second)), 0)
	return max(interval, time.Duration(seconds)*time.Second)
}

// The operator holds the sync agents of one Git host to a budget of polls a minute, by giving each a floor under its pull
// interval (docs/adr/0091, R-19). This file says how the budget is set and how it is shared; pacer.go says when.

const (
	// DefaultPollsPerMinute is the budget of one Git host when the installation says none: 10 a second, under what GitHub
	// recommends for the Git reads of one repository.
	DefaultPollsPerMinute = 600
	// maxPollsPerMinute is the largest budget that can be set, far above what any Git host takes.
	maxPollsPerMinute = 1_000_000

	// publishUp is how much higher than what was counted a floor that rises is told, so that the next few Treebinds do not
	// rewrite every ConfigMap of the host, and publishDown how much lower than what was told it has to fall before it is told
	// again.
	publishUp   = 1.1
	publishDown = 0.8

	// crowdedAt is the share of its budget above which a host that had floors keeps floors.
	crowdedAt = 0.9

	// roundUp is how far above a whole second a floor has to be to be rounded up to the next one, which keeps a floor that is a
	// whole number of seconds from becoming one more by the error of a floating point division.
	roundUp = 1e-6
)

// HostBudget is the budget of polls a minute of the Git hosts: PollsPerMinute for each, and Hosts for those that are named.
// Zero is no budget: no floor is given for the host.
type HostBudget struct {
	PollsPerMinute int
	Hosts          map[string]int
}

// of is the budget of the host, which is written as gitHostOf writes it.
func (b HostBudget) of(host string) int {
	if budget, ok := b.Hosts[host]; ok {
		return budget
	}
	return b.PollsPerMinute
}

// ParseHostBudget reads the two settings of the budget: the polls a minute of each host, DefaultPollsPerMinute when empty,
// and the hosts that have one of their own, as host=polls joined by commas, such as github.com=900,git.example.com=0.
func ParseHostBudget(perMinute, byHost string) (HostBudget, error) {
	budget := HostBudget{PollsPerMinute: DefaultPollsPerMinute}
	if perMinute = strings.TrimSpace(perMinute); perMinute != "" {
		polls, err := parsePolls(perMinute)
		if err != nil {
			return HostBudget{}, fmt.Errorf("the budget of polls a minute of a Git host %w", err)
		}
		budget.PollsPerMinute = polls
	}
	for entry := range strings.SplitSeq(byHost, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		name, value, found := strings.Cut(entry, "=")
		if !found {
			return HostBudget{}, fmt.Errorf("the budget of a host %q must be host=polls", entry)
		}
		host, err := checkBudgetHost(name)
		if err != nil {
			return HostBudget{}, fmt.Errorf("the budget of a host %q %w", entry, err)
		}
		polls, err := parsePolls(strings.TrimSpace(value))
		if err != nil {
			return HostBudget{}, fmt.Errorf("the budget of the host %s %w", host, err)
		}
		if _, twice := budget.Hosts[host]; twice {
			return HostBudget{}, fmt.Errorf("the host %s has two budgets", host)
		}
		if budget.Hosts == nil {
			budget.Hosts = map[string]int{}
		}
		budget.Hosts[host] = polls
	}
	return budget, nil
}

func parsePolls(value string) (int, error) {
	polls, err := strconv.Atoi(value)
	if err != nil || polls < 0 || polls > maxPollsPerMinute {
		return 0, fmt.Errorf("must be a number from 0 to %d, and is %q", maxPollsPerMinute, value)
	}
	return polls, nil
}

// checkBudgetHost is the name of a host of the settings as gitHostOf writes a host, or why it names none. A port, a user,
// a scheme or a path cannot match a host and would be silently without effect, so they are refused. A colon is one of an
// IPv6 address only.
func checkBudgetHost(name string) (string, error) {
	host := normalHost(strings.TrimSpace(name))
	switch {
	case host == "":
		return "", errors.New("names no host")
	case strings.ContainsAny(host, "/@[] \t"):
		return "", errors.New("must be the name of a host alone, with no scheme, user, port or path")
	case strings.Contains(host, ":") && net.ParseIP(host) == nil:
		return "", errors.New("must be the name of a host alone, with no scheme or port")
	}
	return host, nil
}

// normalHost writes a host name the way that it is counted: in lower case and with no final dot.
func normalHost(host string) string {
	return strings.TrimRight(strings.ToLower(host), ".")
}

// gitHostOf is the host of the address of a repository, by which the polls are counted: its name in lower case, with no
// port, user or final dot. It is empty for an address with none.
func gitHostOf(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return normalHost(parsed.Hostname())
}

// paceGroup is the Treebinds of one namespace that pull from one host: they get one floor.
type paceGroup struct {
	namespace, host string
}

// demand is how often the Treebinds of each host ask it for the repository, in polls a minute, by namespace. A Treebind that
// is being deleted or is suspended, or whose address names no host, asks for nothing.
func demand(treebinds []treebindv1alpha1.Treebind) map[string]map[string][]float64 {
	hosts := map[string]map[string][]float64{}
	for i := range treebinds {
		treebind := &treebinds[i]
		host := gitHostOf(treebind.Spec.Repository.URL)
		if host == "" || treebind.DeletionTimestamp != nil || suspended(treebind) {
			continue
		}
		namespaces := hosts[host]
		if namespaces == nil {
			namespaces = map[string][]float64{}
			hosts[host] = namespaces
		}
		namespaces[treebind.Namespace] = append(namespaces[treebind.Namespace], float64(time.Minute)/float64(syncInterval(treebind)))
	}
	return hosts
}

// floorsOf is the floor of each group of Treebinds that asks a host for more than its share of the budget. The budget of a
// host is shared max-min between the namespaces that pull from it, and the share of a namespace max-min between its
// Treebinds, so that a member that asks for less than the others keeps what it asks for, and what it does not use goes to
// those that ask for more. A group that is not slowed has no floor.
func floorsOf(treebinds []treebindv1alpha1.Treebind, budget HostBudget) map[paceGroup]time.Duration {
	return floorsFrom(demand(treebinds), budget, 1)
}

// floorsFrom is floorsOf of a demand that was counted already, within the part of each budget: 1 for all of it.
func floorsFrom(asked map[string]map[string][]float64, budget HostBudget, part float64) map[paceGroup]time.Duration {
	var floors map[paceGroup]time.Duration
	for host, namespaces := range asked {
		polls := part * float64(budget.of(host))
		if polls <= 0 {
			continue
		}
		totals := make([]float64, 0, len(namespaces))
		for _, asks := range namespaces {
			totals = append(totals, sum(asks))
		}
		share, limited := level(totals, polls)
		if !limited {
			continue
		}
		for namespace, asks := range namespaces {
			if sum(asks) <= share {
				continue
			}
			// The share is less than what the namespace asks for, so there is a level.
			each, _ := level(asks, share)
			if floors == nil {
				floors = map[paceGroup]time.Duration{}
			}
			floors[paceGroup{namespace: namespace, host: host}] = floorOfSeconds(60 / each)
		}
	}
	return floors
}

// level is the max-min level of the demands in a capacity: the most that any of them gets when those that ask for less keep
// what they ask for. It is false when all of them fit.
func level(demands []float64, capacity float64) (float64, bool) {
	sorted := slices.Clone(demands)
	slices.Sort(sorted)
	for i, asked := range sorted {
		if rest := len(sorted) - i; asked*float64(rest) > capacity {
			return capacity / float64(rest), true
		}
		capacity -= asked
	}
	return 0, false
}

func sum(values []float64) float64 {
	var total float64
	for _, v := range values {
		total += v
	}
	return total
}

// floorOfSeconds is a floor of that many seconds, rounded up, and at most pace.Max.
func floorOfSeconds(seconds float64) time.Duration {
	// Capped before it is made a duration, which a huge number of seconds would overflow.
	return time.Duration(math.Ceil(math.Min(seconds, pace.Max.Seconds())-roundUp)) * time.Second
}

// publishedFloor is the floor that is told of a group whose floor was told as previous and is counted as computed now. A
// floor that rises is told higher than it is counted, and one that falls a little is left as it was, so that a Treebind that
// comes or goes does not rewrite the ConfigMap of every other.
func publishedFloor(previous, computed time.Duration) time.Duration {
	switch {
	case computed <= 0:
		return 0
	case previous <= 0:
		return computed
	case computed > previous:
		return floorOfSeconds(computed.Seconds() * publishUp)
	case computed.Seconds() < previous.Seconds()*publishDown:
		return computed
	}
	return previous
}
