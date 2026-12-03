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

package facts

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The words that the tests of the clients repeat.
const (
	noSchedule   = "NoSchedule"
	clientOne    = "client-1"
	clientTwo    = "client-2"
	nameA        = "race-0001"
	nameB        = "race-0002"
	nameC        = "race-0003"
	fileExists   = "sh: can't create race-0001: File exists"
	podOne       = "conformance-client-1"
	podTwo       = "conformance-client-2"
	nodeOne      = "node-a"
	nodeTwo      = "node-b"
	exists       = "File exists"
	aRead        = "read"
	antiAffinity = "0/3 nodes are available: 1 node(s) didn't match pod anti-affinity rules, 2 node(s) had untolerated taint"
)

// linux is the label kubernetes.io/os of a node of Linux.
const linux = "linux"

func TestNodesFromJSONReadsWhatDecidesWhereAPodCanGo(t *testing.T) {
	nodes, err := NodesFromJSON([]byte(`{"items": [
		{"metadata": {"name": "cp", "labels": {"kubernetes.io/os": "linux"}}, "spec": {"taints": [{"key": "node-role.kubernetes.io/control-plane", "effect": "NoSchedule"}]},
		 "status": {"conditions": [{"type": "MemoryPressure", "status": "False"}, {"type": "Ready", "status": "True"}]}},
		{"metadata": {"name": "w1", "labels": {"kubernetes.io/os": "linux"}}, "spec": {}, "status": {"conditions": [{"type": "Ready", "status": "True"},
		 {"type": "DiskPressure", "status": "False"}]}},
		{"metadata": {"name": "w2"}, "spec": {"unschedulable": true}, "status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}},
		{"metadata": {"name": "win", "labels": {"kubernetes.io/os": "windows"}}, "spec": {}, "status": {"conditions": [{"type": "Ready",
		 "status": "True"}]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Node{{Ready: true, OS: linux, Taints: []string{noSchedule}}, {Ready: true, OS: linux}, {Unschedulable: true},
		{Ready: true, OS: "windows"}}
	if len(nodes) != len(want) {
		t.Fatalf("nodes %+v, want %+v", nodes, want)
	}
	for i := range want {
		if nodes[i].Ready != want[i].Ready || nodes[i].Unschedulable != want[i].Unschedulable || nodes[i].OS != want[i].OS ||
			!slices.Equal(nodes[i].Taints, want[i].Taints) {
			t.Errorf("node %d is %+v, want %+v", i, nodes[i], want[i])
		}
	}
	if _, err := NodesFromJSON([]byte("No resources found")); err == nil {
		t.Error("what is not JSON is read as nodes")
	}
}

func TestSchedulableCountsTheNodesThatAPodOfTheSuiteCanGoTo(t *testing.T) {
	ready := Node{Ready: true, OS: linux}
	for name, tc := range map[string]struct {
		nodes []Node
		want  int
	}{
		// The clients run busybox for Linux, and their pods select Linux nodes.
		"a node of another system":            {[]Node{{Ready: true, OS: "windows"}, ready}, 1},
		"a node that does not say its system": {[]Node{{Ready: true}, ready}, 1},
		"no node":                             {nil, 0},
		"one node":                            {[]Node{ready}, 1},
		"two nodes":                           {[]Node{ready, ready}, 2},
		"a control plane that is taint":       {[]Node{{Ready: true, OS: linux, Taints: []string{noSchedule}}, ready, ready}, 2},
		"a taint that evicts":                 {[]Node{{Ready: true, OS: linux, Taints: []string{"NoExecute"}}, ready}, 1},
		"a taint that only steers":            {[]Node{{Ready: true, OS: linux, Taints: []string{"PreferNoSchedule"}}, ready}, 2},
		"a node that is cordoned":             {[]Node{{Ready: true, OS: linux, Unschedulable: true}, ready}, 1},
		"a node that is not ready":            {[]Node{{OS: linux}, ready}, 1},
		"one taint of several":                {[]Node{{Ready: true, OS: linux, Taints: []string{"PreferNoSchedule", noSchedule}}, ready}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Schedulable(tc.nodes); got != tc.want {
				t.Errorf("Schedulable = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTooFewNodesSaysHowManyNodesTheClusterHas(t *testing.T) {
	for _, tc := range []struct {
		schedulable, all int
		want             string
	}{
		{1, 1, "needs two nodes: the cluster has 1 node that a pod can be scheduled on"},
		{0, 0, "needs two nodes: the cluster has 0 nodes that a pod can be scheduled on"},
		{1, 3, "needs two nodes: the cluster has 1 node that a pod can be scheduled on, of 3: the others are cordoned, not Ready, " +
			"not Linux, or have a taint that the pods of the suite do not tolerate"},
	} {
		if got := TooFewNodes(tc.schedulable, tc.all); got != tc.want {
			t.Errorf("TooFewNodes(%d, %d) = %q, want %q", tc.schedulable, tc.all, got, tc.want)
		}
		if !strings.HasPrefix(TooFewNodes(tc.schedulable, tc.all), NeedsTwoNodes+": ") {
			t.Errorf("the reason does not begin with %q", NeedsTwoNodes)
		}
	}
}

func TestPlaceTellsAClusterWithoutASecondNodeFromAClassThatTwoNodesCannotMount(t *testing.T) {
	running := func(name, node string) Client { return Client{Name: name, Node: node, Running: true} }
	for name, tc := range map[string]struct {
		clients []Client
		want    Placement
		reason  string
	}{
		"the anti-affinity cannot be met": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Unschedulable: antiAffinity}}, NoSecondNode,
			"needs two nodes: the cluster has 2 nodes that a pod can be scheduled on, and the scheduler placed conformance-client-2 on " +
				"none of them away from the other client: " + antiAffinity,
		},
		"the volume keeps the client off the other nodes": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Unschedulable: "0/3 nodes are available: 2 node(s) had volume node affinity " +
				"conflict"}}, NotPlaced, "the scheduler cannot put conformance-client-2 on a node of its own because of the volume",
		},
		"the volume is out of the zone of the other nodes": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Unschedulable: "0/3 nodes are available: 2 node(s) had no available " +
				"volume zone"}}, NotPlaced, "the scheduler cannot put conformance-client-2 on a node of its own because of the volume",
		},
		// How many volumes a node may attach is the node's, whatever class the volume is of.
		"the other node has as many volumes as it may attach": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Unschedulable: "0/2 nodes are available: 1 node(s) didn't match pod " +
				"anti-affinity rules, 1 node(s) exceed max volume count"}}, NoSecondNode,
			"needs two nodes: the cluster has 2 nodes that a pod can be scheduled on, and the scheduler placed conformance-client-2 on " +
				"none of them away from the other client: ",
		},
		"the volume does not attach to a second node": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Node: nodeTwo, Waiting: "ContainerCreating",
				Event: "the last event of the pod is Warning FailedAttachVolume: Multi-Attach error"}}, NotPlaced,
			"conformance-client-2 was placed on a node and does not run (ContainerCreating); the last event of the pod is Warning " +
				"FailedAttachVolume: Multi-Attach error",
		},
		"a client that is placed and does not run, with no more to say": {
			[]Client{running(podOne, nodeOne), {Name: podTwo, Node: nodeTwo}}, NotPlaced,
			"conformance-client-2 was placed on a node and does not run",
		},
		"a client that is not placed and says nothing": {
			[]Client{running(podOne, nodeOne), {Name: podTwo}}, NotPlaced, "conformance-client-2 has not been placed on a node",
		},
		"two clients on one node": {
			[]Client{running(podOne, nodeOne), running(podTwo, nodeOne)}, NotPlaced,
			"conformance-client-1 and conformance-client-2 run on one node, which their anti-affinity forbids",
		},
		"one client": {[]Client{running(podOne, nodeOne)}, NotPlaced, "there are 1 pods of the clients, and the suite made two"},
		"no client":  {nil, NotPlaced, "there are 0 pods of the clients"},
		"two clients on two nodes": {
			[]Client{running(podOne, nodeOne), running(podTwo, nodeTwo)}, OnTwoNodes, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, reason := Place(tc.clients, 2)
			if got != tc.want || !strings.HasPrefix(reason, tc.reason) || (tc.reason == "") != (reason == "") {
				t.Errorf("Place = %q, %q, want %q and a reason that begins with %q", got, reason, tc.want, tc.reason)
			}
		})
	}
}

func TestClientsFromJSONReadsHowThePodsOfTheClientsStand(t *testing.T) {
	clients, err := ClientsFromJSON([]byte(`{"items": [
		{"metadata": {"name": "conformance-client-1"}, "spec": {"nodeName": "node-a"},
		 "status": {"phase": "Running", "conditions": [{"type": "PodScheduled", "status": "True"}],
		            "containerStatuses": [{"ready": true, "state": {"running": {}}}]}},
		{"metadata": {"name": "conformance-client-2"}, "spec": {},
		 "status": {"phase": "Pending", "conditions": [{"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
		            "message": "0/1 nodes are available"}]}},
		{"metadata": {"name": "conformance-client-3"}, "spec": {"nodeName": "node-b"},
		 "status": {"phase": "Pending", "containerStatuses": [{"ready": false, "state": {"waiting": {"reason": "ContainerCreating"}}}]}},
		{"metadata": {"name": "conformance-client-4"}, "spec": {"nodeName": "node-b"},
		 "status": {"phase": "Running", "conditions": [{"type": "PodScheduled", "status": "True", "reason": "Unschedulable",
		            "message": "from before it was placed"}],
		            "containerStatuses": [{"ready": false, "state": {"running": {}}}]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Client{
		{Name: podOne, Node: nodeOne, Running: true},
		{Name: podTwo, Unschedulable: "0/1 nodes are available"},
		{Name: "conformance-client-3", Node: nodeTwo, Waiting: "ContainerCreating"},
		{Name: "conformance-client-4", Node: nodeTwo},
	}
	if !slices.Equal(clients, want) {
		t.Errorf("clients %+v, want %+v", clients, want)
	}
	if _, err := ClientsFromJSON([]byte("error: the server could not find")); err == nil {
		t.Error("what is not JSON is read as pods")
	}
}

func TestRunningIsTwoClientsThatBothRun(t *testing.T) {
	up := Client{Running: true}
	for name, tc := range map[string]struct {
		clients []Client
		want    bool
	}{
		"two that run":            {[]Client{up, up}, true},
		"one that does not":       {[]Client{up, {}}, false},
		"one alone":               {[]Client{up}, false},
		"none":                    {nil, false},
		"three, which is not two": {[]Client{up, up, up}, false},
	} {
		if got := Running(tc.clients); got != tc.want {
			t.Errorf("%s: Running = %t, want %t", name, got, tc.want)
		}
	}
}

func TestParseCreatesReadsWhatAClientOfTheRaceSaid(t *testing.T) {
	creates, err := ParseCreates([]string{"ready", "won " + nameA, "lost " + nameB + " " + fileExists, "won " + nameC, "done"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(creates.Won, []string{nameA, nameC}) || len(creates.Lost) != 1 || creates.Lost[nameB] != fileExists {
		t.Errorf("creates %+v", creates)
	}
	if _, err := ParseCreates([]string{"ready", "won " + nameA}); err == nil || !strings.Contains(err.Error(), "won race-0001") {
		t.Errorf("a race that did not end: %v", err)
	}
	if _, err := ParseCreates(nil); err == nil {
		t.Error("a client that said nothing ended the race")
	}
}

func TestParseRaceNamesReadsTheLinesOfGrep(t *testing.T) {
	got := ParseRaceNames([]string{nameA + ":" + clientOne, nameB + ":" + clientTwo, nameB + ":more", "grep: race-*: No such file or directory"})
	want := map[string]string{nameA: clientOne, nameB: clientTwo + "\nmore"}
	if len(got) != len(want) || got[nameA] != want[nameA] || got[nameB] != want[nameB] {
		t.Errorf("contents %q, want %q", got, want)
	}
	if got := ParseRaceNames([]string{"race-0001:with:colons"}); got[nameA] != "with:colons" {
		t.Errorf("a content with a colon is %q", got[nameA])
	}
}

// race is the race of three names in which client-1 created race-0001 and race-0003 and client-2 race-0002, as an exclusive create
// on a shared volume gives it, and both clients read what the winners wrote.
func race() []RaceClient {
	contents := map[string]string{nameA: clientOne, nameB: clientTwo, nameC: clientOne}
	return []RaceClient{
		{ID: clientOne, Creates: Creates{Won: []string{nameA, nameC}, Lost: map[string]string{nameB: exists}}, Read: contents},
		{ID: clientTwo, Creates: Creates{Won: []string{nameB}, Lost: map[string]string{nameA: exists, nameC: exists}},
			Read: contents},
	}
}

func TestExclusiveRaceHoldsWhenEveryNameWasCreatedOnceAndHoldsWhatItsCreatorWrote(t *testing.T) {
	names := []string{nameA, nameB, nameC}
	if got := ExclusiveRace(names, race()); got != "" {
		t.Errorf("a race that held fails: %s", got)
	}

	for name, tc := range map[string]struct {
		change func([]RaceClient)
		want   []string
	}{
		"both clients created every name, as a volume that does not share its creates lets them": {
			func(c []RaceClient) {
				c[0].Creates.Won, c[1].Creates.Won = names, names
				c[1].Read = map[string]string{nameA: clientTwo, nameB: clientTwo, nameC: clientTwo}
			},
			[]string{"3 of 3 names were created by both clients", "race-0001, race-0002, race-0003"},
		},
		"one name was created by both": {
			func(c []RaceClient) { c[1].Creates.Won = []string{nameB, nameC} },
			[]string{"1 of 3 names were created by both clients", nameC},
		},
		"two names were created by neither, and the first is told": {
			func(c []RaceClient) {
				c[0].Creates.Won = []string{nameA}
				c[1].Creates.Won = nil
				c[0].Creates.Lost[nameC] = "said of race-0003"
				c[0].Creates.Lost[nameB] = "said of race-0002"
			},
			[]string{"2 of 3 names were created by neither client: race-0002, race-0003 (for race-0002, client-1 was told \"said of race-0002\""},
		},
		"a name was created by neither": {
			func(c []RaceClient) {
				c[1].Creates.Won = nil
				c[1].Creates.Lost[nameB] = "sh: can't create race-0002: Input/output error"
			},
			[]string{"1 of 3 names were created by neither client: race-0002", "client-2 was told \"sh: can't create race-0002: " +
				"Input/output error\"", "client-1 was told \"File exists\""},
		},
		"a name holds what the other client wrote, as one reads it": {
			func(c []RaceClient) {
				c[1].Read = map[string]string{nameA: clientTwo, nameB: clientTwo, nameC: clientOne}
			},
			[]string{"1 of 3 names do not hold what the client that created them wrote", "race-0001 holds \"client-2\" as client-2 " +
				"reads it, and client-1 created it"},
		},
		"a name that is not there as one reads it": {
			func(c []RaceClient) { c[1].Read = map[string]string{nameA: clientOne, nameB: clientTwo} },
			[]string{"race-0003 holds nothing as client-2 reads it"},
		},
		"a name that is empty": {
			func(c []RaceClient) { c[0].Read = map[string]string{nameA: "", nameB: clientTwo, nameC: clientOne} },
			[]string{"race-0001 holds an empty line as client-1 reads it"},
		},
		"a name that the race did not ask for": {
			func(c []RaceClient) { c[0].Creates.Won = append(c[0].Creates.Won, "race-0009") },
			[]string{"client-1 says it created race-0009, which the race did not ask for"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			clients := race()
			tc.change(clients)
			got := ExclusiveRace(names, clients)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("ExclusiveRace = %q, want it to say %q", got, want)
				}
			}
		})
	}

	if got := ExclusiveRace(nil, race()); got != "the race had 0 names and 2 clients, and needs names and two clients" {
		t.Errorf("a race of no names: %q", got)
	}
	if got := ExclusiveRace(names, race()[:1]); got != "the race had 3 names and 1 clients, and needs names and two clients" {
		t.Errorf("a race of one client: %q", got)
	}
}

func TestExclusiveRaceNamesFiveNamesAndCountsTheRest(t *testing.T) {
	five := []string{"race-0001", "race-0002", "race-0003", "race-0004", "race-0005"}
	if got := someOf(five); got != strings.Join(five, ", ") {
		t.Errorf("someOf(five names) = %q", got)
	}
	var names []string
	for i := 1; i <= 8; i++ {
		names = append(names, fmt.Sprintf("race-%04d", i))
	}
	clients := []RaceClient{{ID: clientOne, Creates: Creates{Won: names}}, {ID: clientTwo, Creates: Creates{Won: names}}}
	got := ExclusiveRace(names, clients)
	if !strings.Contains(got, "race-0001, race-0002, race-0003, race-0004, race-0005 and 3 more") || strings.Contains(got, "race-0006") {
		t.Errorf("ExclusiveRace = %q", got)
	}
}

// split is a race of two clients that created one and two names, as RaceSplit and Uncontested count them.
func split(one, two int) []RaceClient {
	return []RaceClient{
		{ID: clientOne, Creates: Creates{Won: make([]string, one)}}, {ID: clientTwo, Creates: Creates{Won: make([]string, two)}},
	}
}

func TestRaceSplitSaysHowManyOfTheNamesEachClientCreated(t *testing.T) {
	for _, tc := range []struct {
		clients []RaceClient
		names   int
		want    string
	}{
		{race(), 3, "2 and 1 of 3 names"},
		{split(234, 266), 500, "234 and 266 of 500 names"},
		{split(500, 0), 500, "500 and 0 of 500 names"},
	} {
		if got := RaceSplit(tc.names, tc.clients); got != tc.want {
			t.Errorf("RaceSplit = %q, want %q", got, tc.want)
		}
	}
}

func TestUncontestedTellsARaceInWhichAClientCreatedFewerNamesThanTheMinimum(t *testing.T) {
	const minimum = 25
	for _, tc := range []struct {
		one, two int
		want     string
	}{
		{260, 240, ""}, {234, 266, ""}, {minimum, 500 - minimum, ""}, {500 - minimum, minimum, ""},
		{minimum - 1, 501 - minimum, "client-1 created 24 and client-2 created 476 of the 500 names, and each has to create at least 25 " +
			"for the two to have raced"},
		{501 - minimum, minimum - 1, "client-1 created 476 and client-2 created 24 of the 500 names"},
		{500, 0, "client-1 created 500 and client-2 created 0 of the 500 names"},
		{0, 500, "client-1 created 0 and client-2 created 500 of the 500 names"},
	} {
		got := Uncontested(500, split(tc.one, tc.two), minimum)
		if tc.want == "" && got != "" || !strings.HasPrefix(got, tc.want) {
			t.Errorf("Uncontested(%d and %d) = %q, want %q", tc.one, tc.two, got, tc.want)
		}
	}
}

func TestRaceAgainWhileThereAreRacesLeftAndTheTimeForOne(t *testing.T) {
	const took = 10 * time.Second
	for _, tc := range []struct {
		races int
		left  time.Duration
		want  bool
	}{
		{1, 170 * time.Second, true}, {2, 160 * time.Second, true}, {3, 150 * time.Second, false}, {4, time.Hour, false},
		{1, 2*took + 1, true}, {1, 2 * took, false}, {2, 0, false},
	} {
		if got := RaceAgain(tc.races, 3, took, tc.left); got != tc.want {
			t.Errorf("RaceAgain(after race %d, with %s left) = %t", tc.races, tc.left, got)
		}
	}
}

func TestNotContestedSaysHowManyRacesWereRunAndTheLast(t *testing.T) {
	last := "client-1 created 500 and client-2 created 0 of the 500 names"
	for races, want := range map[int]string{
		1: "not contested: the two clients did not overlap in the race: " + last + ". Run the suite again",
		3: "not contested: the two clients did not overlap in 3 races, with fresh names each time; in the last, " + last +
			". Run the suite again",
	} {
		if got := NotContestedReason(races, last); got != want {
			t.Errorf("NotContestedReason(%d) = %q, want %q", races, got, want)
		}
	}
	if !strings.HasPrefix(NotContestedReason(2, last), NotContested+": ") {
		t.Errorf("the reason does not begin with %q", NotContested)
	}
}

func TestVersionLinesAreOfOneSizeAndTellTheirVersion(t *testing.T) {
	if line := VersionLine(7); len(line)+1 != 64 || !strings.HasPrefix(line, "v0007 ") {
		t.Errorf("VersionLine(7) = %q, of %d bytes with its newline", line, len(line)+1)
	}
	for line, want := range map[string]int{
		VersionLine(0): 0, VersionLine(100): 100, "v0007 xx": -1, "w0007 " + versionPad: -1, "v07 " + versionPad: -1,
		"v00a7 " + versionPad: -1, "": -1, VersionLine(7) + "x": -1, "0007 " + versionPad: -1,
		"v0007 " + strings.Repeat("y", len(versionPad)): -1,
	} {
		if got := version(line); got != want {
			t.Errorf("version(%q) = %d, want %d", line, got, want)
		}
	}
}

// whole is a read of a whole version.
func whole(v int) Read { return Read{Runs: []Run{{VersionLines, VersionLine(v)}}} }

func TestParseReadsReadsWhatUniqCountedOfEachRead(t *testing.T) {
	count := func(n int, v int) string { return fmt.Sprintf("%7d %s", n, VersionLine(v)) }
	reads := ParseReads([]string{
		count(VersionLines, 0), aRead, count(VersionLines, 1), aRead, count(1000, 1), count(1048, 2), aRead,
		"uniq: can't open '/clients/rename/target': No such file or directory", aRead, aRead, count(VersionLines, 3),
		// A number alone is not a run: uniq -c puts a space after the count, also before an empty line.
		aRead, "   42", aRead, "     42 ", "end", aRead, count(VersionLines, 4),
	})
	want := []Read{
		whole(1), {Runs: []Run{{1000, VersionLine(1)}, {1048, VersionLine(2)}}},
		{Error: "uniq: can't open '/clients/rename/target': No such file or directory"}, {}, whole(3), {Error: "42"},
		{Runs: []Run{{42, ""}}},
	}
	if len(reads) != len(want) {
		t.Fatalf("reads %+v, want %+v", reads, want)
	}
	for i := range want {
		if reads[i].Error != want[i].Error || !slices.Equal(reads[i].Runs, want[i].Runs) {
			t.Errorf("read %d is %+v, want %+v", i, reads[i], want[i])
		}
	}
}

func TestWholeReadsHoldsWhenEveryReadWasOneWholeVersionAndTheLastWasTheLast(t *testing.T) {
	const last = 100
	if got := WholeReads([]Read{whole(0), whole(0), whole(7), whole(42), whole(last)}, last); got != "" {
		t.Errorf("reads that were whole fail: %s", got)
	}
	// A reader that cached the old file until the end, and then read the new one, read only whole versions.
	if got := WholeReads([]Read{whole(0), whole(last)}, last); got != "" {
		t.Errorf("reads that were whole fail: %s", got)
	}

	for name, tc := range map[string]struct {
		reads []Read
		want  string
	}{
		"nothing was read": {nil, "the reader read nothing"},
		"a missing file": {
			[]Read{whole(0), {Error: "uniq: can't open 'target': No such file or directory"}, whole(last)},
			"1 of 3 reads were not a whole version; the first, read 2: the file was missing: uniq: can't open 'target': No such file",
		},
		"a read that failed": {
			[]Read{whole(0), {Error: "uniq: read error: Stale file handle"}, whole(last)},
			"read 2: the file could not be read: uniq: read error: Stale file handle",
		},
		"an empty file": {[]Read{whole(0), {}, whole(last)}, "read 2: the file was empty"},
		"a mix of the old and the new": {
			[]Read{whole(0), {Runs: []Run{{1000, VersionLine(4)}, {1048, VersionLine(5)}}}, whole(last)},
			"read 2: a mix: 1000 lines of v0004, then 1048 lines of v0005",
		},
		"a file that is cut short": {
			[]Read{whole(0), {Runs: []Run{{512, VersionLine(5)}}}, whole(last)}, "read 2: torn: 512 lines of v0005, of the 2048",
		},
		"a line that no version has": {
			[]Read{whole(0), {Runs: []Run{{VersionLines, "v0005 xx"}}}, whole(last)}, "read 2: not a version: 2048 lines that no version has",
		},
		"a version after the last": {
			[]Read{whole(0), whole(last + 1), whole(last)}, "read 2: not a version: 2048 lines that no version has",
		},
		"the old one and lines that no version has": {
			[]Read{whole(0), {Runs: []Run{{1000, VersionLine(4)}, {1, "garbage"}}}, whole(last)},
			"a mix: 1000 lines of v0004, then 1 lines that no version has",
		},
		"in the end the old one": {
			[]Read{whole(0), whole(42)}, "in the end the reader read v0042, and the last version, which the writer renamed over it, is v0100",
		},
		"two reads that were not whole are counted, and the first is told": {
			[]Read{whole(0), {}, {Error: "x"}, whole(last)}, "2 of 4 reads were not a whole version; the first, read 2: the file was empty",
		},
		"the last read was not whole": {
			[]Read{whole(0), {Runs: []Run{{12, VersionLine(last)}}}}, "1 of 2 reads were not a whole version; the first, read 2: torn",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := WholeReads(tc.reads, last); !strings.Contains(got, tc.want) {
				t.Errorf("WholeReads = %q, want it to say %q", got, tc.want)
			}
		})
	}
}

func TestVersionsCountsTheWholeVersionsThatWereRead(t *testing.T) {
	reads := []Read{whole(0), whole(0), whole(3), {Runs: []Run{{1, "garbage"}}}, {}, whole(9),
		{Runs: []Run{{1000, VersionLine(4)}, {1048, VersionLine(5)}}}}
	if got := Versions(reads); got != 3 {
		t.Errorf("Versions = %d, want 3", got)
	}
}

func TestListingDelayIsTheLongestOfTheFilesOrHowLongOneWasNotSeen(t *testing.T) {
	ms := time.Millisecond
	for name, tc := range map[string]struct {
		delays []time.Duration
		unseen time.Duration
		want   string
	}{
		"three files": {
			[]time.Duration{120 * ms, 2340 * ms, 40 * ms}, 0,
			"2.3s, the longest of 3 files (100ms, 2.3s, under 0.1s), from the end of the create on one node to the first listing on the " +
				"other that had it",
		},
		"a delay below what the suite can tell": {[]time.Duration{-30 * ms}, 0, "under 0.1s, the longest of 1 files (under 0.1s)"},
		"the first file was not seen": {
			nil, 90 * time.Second, "more than 1m30s: file 1, which one node made, was not in a listing on the other after 1m30s",
		},
		"a later file was not seen": {
			[]time.Duration{31 * time.Second}, 90 * time.Second,
			"more than 1m30s: file 2, which one node made, was not in a listing on the other after 1m30s; the files before it took 31s",
		},
		"nothing measured": {nil, 0, "not measured"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ListingDelay(tc.delays, tc.unseen); !strings.HasPrefix(got, tc.want) {
				t.Errorf("ListingDelay = %q, want it to begin with %q", got, tc.want)
			}
		})
	}
}

func TestFileEventsSaysWhetherTheyArriveOrWhyTheyCouldNotBeTested(t *testing.T) {
	for said, want := range map[string]struct {
		value  string
		tested bool
	}{
		"arrived":     {"arrives: a watch on one node had an event of the file that the other node made", true},
		"not-arrived": {"does not arrive: a watch on one node had no event in 30s of the file that the other node made", true},
		"untestable inotifyd ended: inotify_init: Too many open files": {
			"could not be tested: inotifyd ended: inotify_init: Too many open files", false,
		},
		"":         {"could not be tested: the watcher said \"\"", false},
		"whatever": {"could not be tested: the watcher said \"whatever\"", false},
	} {
		value, tested := FileEvents(said, 30*time.Second)
		if !strings.HasPrefix(value, want.value) || tested != want.tested {
			t.Errorf("FileEvents(%q) = %q, %t, want %q, %t", said, value, tested, want.value, want.tested)
		}
	}
	for _, said := range []string{"arrived", "not-arrived", "untestable x", "x"} {
		value, _ := FileEvents(said, time.Second)
		if !strings.HasPrefix(value, EventsArrive) && !strings.HasPrefix(value, EventsDoNotArrive) && !strings.HasPrefix(value, EventsCannotBeTried) {
			t.Errorf("FileEvents(%q) = %q, which begins with none of the three", said, value)
		}
	}
}
