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
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What the checks of several clients (group 4 of the suite, for ReadWriteMany) decide from what two pods on two nodes said: whether
// the cluster has the nodes for them, who won the race of exclusive creates, whether a read of a file that the other node renames
// over was whole, and the values of the two measures.

// Node is what a node says of itself that decides whether a pod of the suite can be scheduled on it.
type Node struct {
	Ready, Unschedulable bool
	// OS is the label kubernetes.io/os of the node: the clients run busybox for Linux, and select nodes whose OS is linux.
	OS string
	// Taints are the effects of the taints of the node.
	Taints []string
}

// NodesFromJSON reads the nodes of the cluster from what `kubectl get nodes -o json` prints.
func NodesFromJSON(data []byte) ([]Node, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
				Taints        []struct {
					Effect string `json:"effect"`
				} `json:"taints"`
			} `json:"spec"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("read the nodes: %w", err)
	}
	nodes := make([]Node, 0, len(list.Items))
	for _, item := range list.Items {
		node := Node{Unschedulable: item.Spec.Unschedulable, OS: item.Metadata.Labels[OSLabel]}
		for _, condition := range item.Status.Conditions {
			if condition.Type == "Ready" {
				node.Ready = condition.Status == "True"
			}
		}
		for _, taint := range item.Spec.Taints {
			node.Taints = append(node.Taints, taint.Effect)
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

// OSLabel is the label of a node that says its system, and LinuxOS its value on a node of Linux, which the clients select.
const (
	OSLabel = "kubernetes.io/os"
	LinuxOS = "linux"
)

// Schedulable is how many of the nodes a client can be scheduled on: one of Linux that is Ready, not cordoned, and has no taint
// with the effect NoSchedule or NoExecute, as the pods of the suite tolerate none. PreferNoSchedule only steers the scheduler.
func Schedulable(nodes []Node) int {
	count := 0
	for _, node := range nodes {
		if node.Ready && node.OS == LinuxOS && !node.Unschedulable && !slices.Contains(node.Taints, "NoSchedule") &&
			!slices.Contains(node.Taints, "NoExecute") {
			count++
		}
	}
	return count
}

// NeedsTwoNodes begins the reason of a check that needs two clients on two nodes, on a cluster that does not have them.
const NeedsTwoNodes = "needs two nodes"

// TooFewNodes is the reason of a check that needs two nodes on a cluster where a pod can be scheduled on fewer: how many it has.
func TooFewNodes(schedulable, all int) string {
	reason := fmt.Sprintf("%s: the cluster has %d %s that a pod can be scheduled on", NeedsTwoNodes, schedulable, nodesWord(schedulable))
	if all > schedulable {
		reason += fmt.Sprintf(", of %d: the others are cordoned, not Ready, not Linux, or have a taint that the pods of the suite do not tolerate", all)
	}
	return reason
}

func nodesWord(n int) string {
	if n == 1 {
		return "node"
	}
	return "nodes"
}

// Client is how a pod of the clients stands when the wait for the two of them to run ended without it.
type Client struct {
	Name string
	// Node is the node that the scheduler put the pod on, and is empty while it has not.
	Node    string
	Running bool
	// Unschedulable is the message of the scheduler when it could not place the pod, and is empty otherwise.
	Unschedulable string
	// Waiting is why the container does not run yet, such as ContainerCreating, and Event the last event of the pod, in a line.
	Waiting, Event string
}

// ClientsFromJSON reads how the pods of the clients stand from what `kubectl get pods -o json` prints. A pod is running when its
// phase is Running and its container is ready. The events of the pods are not in it.
func ClientsFromJSON(data []byte) ([]Client, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase      string `json:"phase"`
				Conditions []struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					Ready bool `json:"ready"`
					State struct {
						Waiting struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("read the pods of the clients: %w", err)
	}
	clients := make([]Client, 0, len(list.Items))
	for _, item := range list.Items {
		client := Client{Name: item.Metadata.Name, Node: item.Spec.NodeName}
		for _, condition := range item.Status.Conditions {
			if condition.Type == "PodScheduled" && condition.Status == "False" && condition.Reason == "Unschedulable" {
				client.Unschedulable = condition.Message
			}
		}
		if statuses := item.Status.ContainerStatuses; len(statuses) > 0 {
			client.Running = item.Status.Phase == "Running" && statuses[0].Ready
			client.Waiting = statuses[0].State.Waiting.Reason
		}
		clients = append(clients, client)
	}
	return clients, nil
}

// Running says whether every one of the clients runs, and there are two of them.
func Running(clients []Client) bool {
	return len(clients) == 2 && clients[0].Running && clients[1].Running
}

// Placement is how the two clients stand once the wait for them is over.
type Placement string

const (
	// OnTwoNodes is two clients that run, each on a node of its own.
	OnTwoNodes Placement = "on two nodes"
	// NoSecondNode is a client that the scheduler could not place away from the other, for a reason that is the cluster's: the check
	// is skipped as needing two nodes.
	NoSecondNode Placement = "no second node"
	// NotPlaced is clients that do not run on two nodes for a reason that is the class's, or that the suite cannot tell: the check fails.
	NotPlaced Placement = "not placed"
)

// volumePlacements are what the scheduler says when the volume itself keeps a pod off a node (the plugins VolumeBinding and
// VolumeZone): its node affinity, or its zone. Other reasons that name volumes, as a node that attaches as many as it may, are the
// node's.
var volumePlacements = []string{"volume node affinity", "volume zone"}

// VolumeKeepsOff says whether the scheduler, in its message of a pod that it could not place, names the volume as the cause: the
// class keeps the volume to some nodes.
func VolumeKeepsOff(message string) bool {
	message = strings.ToLower(message)
	return slices.ContainsFunc(volumePlacements, func(reason string) bool { return strings.Contains(message, reason) })
}

// Place says how the clients stand, and why when they are not on two nodes. A client that the scheduler could not place is a
// cluster that has no node for it away from the other, and the check is skipped as needing two nodes, unless the scheduler says that
// the volume, by its node affinity or zone, keeps it off the other nodes (VolumeKeepsOff): that is the class. A client that was
// placed and does not run, which is how a claim that two nodes cannot mount shows (Multi-Attach, FailedMount), fails the check, and
// so do two clients on one node, which their anti-affinity forbids, and a number of clients that is not two.
func Place(clients []Client, schedulable int) (Placement, string) {
	for _, client := range clients {
		if client.Unschedulable == "" {
			continue
		}
		if VolumeKeepsOff(client.Unschedulable) {
			return NotPlaced, fmt.Sprintf("the scheduler cannot put %s on a node of its own because of the volume: %s", client.Name,
				client.Unschedulable)
		}
		return NoSecondNode, fmt.Sprintf("%s: the cluster has %d %s that a pod can be scheduled on, and the scheduler placed %s on none "+
			"of them away from the other client: %s", NeedsTwoNodes, schedulable, nodesWord(schedulable), client.Name, client.Unschedulable)
	}
	for _, client := range clients {
		if client.Running {
			continue
		}
		state := "has not been placed on a node"
		if client.Node != "" {
			state = "was placed on a node and does not run"
			if client.Waiting != "" {
				state += " (" + client.Waiting + ")"
			}
		}
		if client.Event != "" {
			state += "; " + client.Event
		}
		return NotPlaced, fmt.Sprintf("%s %s", client.Name, state)
	}
	switch {
	case len(clients) != 2:
		return NotPlaced, fmt.Sprintf("there are %d pods of the clients, and the suite made two", len(clients))
	case clients[0].Node == clients[1].Node:
		return NotPlaced, fmt.Sprintf("%s and %s run on one node, which their anti-affinity forbids", clients[0].Name, clients[1].Name)
	}
	return OnTwoNodes, ""
}

// Creates is what a client of the race of exclusive creates said: the names that its exclusive create made, and for the others what
// the shell said.
type Creates struct {
	Won  []string
	Lost map[string]string
}

// ParseCreates reads the output of a client of the race: a line `won <name>` for each name that it created, `lost <name> <what the
// shell said>` for each that it did not, and `done` at the end. Output that did not get to the end is an error.
func ParseCreates(lines []string) (Creates, error) {
	creates := Creates{Lost: map[string]string{}}
	for _, line := range lines {
		word, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch word {
		case "won":
			creates.Won = append(creates.Won, rest)
		case "lost":
			name, said, _ := strings.Cut(rest, " ")
			creates.Lost[name] = said
		case "done":
			return creates, nil
		}
	}
	return Creates{}, fmt.Errorf("the client did not get to the end of the race; it said last: %q", lastLine(lines))
}

func lastLine(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

// ParseRaceNames reads what grep with an empty pattern and -H prints in the directory of the race, `<name>:<line>` for each line of
// each file, as the content of each name. A file of several lines has them joined with a newline, and an empty file has no line.
// What grep says of its own, such as a file that it cannot read, is not a file.
func ParseRaceNames(lines []string) map[string]string {
	contents := map[string]string{}
	for _, line := range lines {
		name, content, found := strings.Cut(line, ":")
		if !found || name == "grep" {
			continue
		}
		if before, again := contents[name]; again {
			content = before + "\n" + content
		}
		contents[name] = content
	}
	return contents
}

// RaceClient is a client of the race of exclusive creates: what it writes in a file that it creates, what it said it created, and what
// each name held when it read the names after the race.
type RaceClient struct {
	ID      string
	Creates Creates
	Read    map[string]string
}

// ExclusiveRace decides the race of exclusive creates of the names by the clients, which is empty when it holds: every name was
// created by exactly one client, none by both and none by neither, and every client reads in it what the one that created it wrote.
// Otherwise it says what did not hold, naming the names. A race of no names, or of fewer than two clients, proves nothing and fails.
func ExclusiveRace(names []string, clients []RaceClient) string {
	if len(names) == 0 || len(clients) < 2 {
		return fmt.Sprintf("the race had %d names and %d clients, and needs names and two clients", len(names), len(clients))
	}
	winners := map[string][]string{}
	var problems []string
	for _, client := range clients {
		var strange []string
		for _, name := range client.Creates.Won {
			if !slices.Contains(names, name) {
				strange = append(strange, name)
			}
			winners[name] = append(winners[name], client.ID)
		}
		if len(strange) > 0 {
			problems = append(problems, fmt.Sprintf("%s says it created %s, which the race did not ask for", client.ID, someOf(strange)))
		}
	}
	var both, neither, wrong []string
	firstWrong, firstNeither := "", ""
	for _, name := range names {
		switch won := winners[name]; len(won) {
		case 0:
			neither = append(neither, name)
			if firstNeither == "" {
				firstNeither = lostAs(name, clients)
			}
		case 1:
			for _, client := range clients {
				if content, ok := client.Read[name]; !ok || content != won[0] {
					wrong = append(wrong, name)
					if firstWrong == "" {
						firstWrong = fmt.Sprintf("%s holds %s as %s reads it, and %s created it", name, contentWords(content, ok), client.ID, won[0])
					}
					break
				}
			}
		default:
			both = append(both, name)
		}
	}
	if len(both) > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d names were created by both clients, each of which was told that it made the "+
			"file: %s", len(both), len(names), someOf(both)))
	}
	if len(neither) > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d names were created by neither client: %s (%s)", len(neither), len(names),
			someOf(neither), firstNeither))
	}
	if len(wrong) > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d names do not hold what the client that created them wrote: %s (%s)", len(wrong),
			len(names), someOf(wrong), firstWrong))
	}
	return strings.Join(problems, "; ")
}

// NotContested begins the reason of a race of exclusive creates that is skipped because the clients did not race.
const NotContested = "not contested"

// RaceSplit is how many of the names each client created, in the order of the clients: "234 and 266 of 500 names".
func RaceSplit(names int, clients []RaceClient) string {
	counts := make([]string, 0, len(clients))
	for _, client := range clients {
		counts = append(counts, strconv.Itoa(len(client.Creates.Won)))
	}
	return fmt.Sprintf("%s of %d names", strings.Join(counts, " and "), names)
}

// Uncontested says whether the clients raced, which is empty when each of them created at least minimum of the names. A client that
// created fewer found the names made by the other, which began before it, and did not race it for them: a race that passes then
// shows nothing of two exclusive creates of one name at once. It says how many each created.
func Uncontested(names int, clients []RaceClient, minimum int) string {
	thin := false
	created := make([]string, 0, len(clients))
	for _, client := range clients {
		thin = thin || len(client.Creates.Won) < minimum
		created = append(created, fmt.Sprintf("%s created %d", client.ID, len(client.Creates.Won)))
	}
	if !thin {
		return ""
	}
	return fmt.Sprintf("%s of the %d names, and each has to create at least %d for the two to have raced", strings.Join(created, " and "),
		names, minimum)
}

// RaceAgain says whether a race that was not contested is run again, with fresh names: while fewer than most races have been run, and
// the time left is more than twice what the last race took, so that the next one ends before the check is out of time.
func RaceAgain(races, most int, took, left time.Duration) bool {
	return races < most && left > 2*took
}

// NotContestedReason is the reason of the skip of a check whose races were none of them contested: how many were run, and how the
// last one was not.
func NotContestedReason(races int, last string) string {
	if races == 1 {
		return fmt.Sprintf("%s: the two clients did not overlap in the race: %s. Run the suite again", NotContested, last)
	}
	return fmt.Sprintf("%s: the two clients did not overlap in %d races, with fresh names each time; in the last, %s. Run the suite again",
		NotContested, races, last)
}

// lostAs says what the clients were told when they did not create the name.
func lostAs(name string, clients []RaceClient) string {
	said := make([]string, 0, len(clients))
	for _, client := range clients {
		if text, ok := client.Creates.Lost[name]; ok {
			said = append(said, fmt.Sprintf("%s was told %q", client.ID, text))
		} else {
			said = append(said, client.ID+" said nothing of it")
		}
	}
	return "for " + name + ", " + strings.Join(said, " and ")
}

func contentWords(content string, ok bool) string {
	switch {
	case !ok:
		return "nothing"
	case content == "":
		return "an empty line"
	}
	return strconv.Quote(content)
}

// someOf names the first five of the names, and how many more there are.
func someOf(names []string) string {
	const shown = 5
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
}

// The file that one client renames versions over, and the other reads: version i is VersionLines lines of VersionLine(i), 128 KiB,
// so that writing it takes many writes, and a read that is not whole says how.
const VersionLines = 2048

// versionPad fills a line of a version to 64 bytes with its newline.
var versionPad = strings.Repeat("x", 57)

// VersionLine is the line that version i of the file is made of.
func VersionLine(i int) string { return fmt.Sprintf("v%04d %s", i, versionPad) }

// Run is a run of equal lines of a read, as `uniq -c` counts it.
type Run struct {
	Count int
	Line  string
}

// Read is one read of the file: its runs of equal lines, or what the reader was told when it could not read it.
type Read struct {
	Runs  []Run
	Error string
}

// ParseReads reads what the reader said: for each read a line `read`, then what `uniq -c` printed of the file, a line for each run
// of equal lines with how many there are, or what it said when it could not read the file. It ends at a line `end`, or at the end.
func ParseReads(lines []string) []Read {
	var reads []Read
	for _, line := range lines {
		switch {
		case line == "end":
			return reads
		case line == "read":
			reads = append(reads, Read{})
		case len(reads) == 0:
		default:
			read := &reads[len(reads)-1]
			count, text, found := strings.Cut(strings.TrimLeft(line, " "), " ")
			if n, err := strconv.Atoi(count); found && err == nil && n > 0 {
				read.Runs = append(read.Runs, Run{Count: n, Line: text})
			} else {
				read.Error = strings.TrimSpace(strings.TrimSpace(read.Error + " " + line))
			}
		}
	}
	return reads
}

// version is the number of the version that a line is of, or -1 for a line that no version has.
func version(line string) int {
	number, rest, found := strings.Cut(strings.TrimPrefix(line, "v"), " ")
	n, err := strconv.Atoi(number)
	if !found || err != nil || len(number) != 4 || !strings.HasPrefix(line, "v") || rest != versionPad {
		return -1
	}
	return n
}

// readProblem says how a read of the file was not whole, a version from the first to the last, or is empty when it was.
func readProblem(read Read, last int) string {
	switch {
	case strings.Contains(read.Error, "No such file"):
		return "the file was missing: " + read.Error
	case read.Error != "":
		return "the file could not be read: " + read.Error
	case len(read.Runs) == 0:
		return "the file was empty"
	}
	described := make([]string, 0, len(read.Runs))
	for _, run := range read.Runs {
		if v := version(run.Line); v < 0 || v > last {
			described = append(described, fmt.Sprintf("%d lines that no version has", run.Count))
		} else {
			described = append(described, fmt.Sprintf("%d lines of v%04d", run.Count, v))
		}
	}
	run := read.Runs[0]
	switch {
	case len(read.Runs) > 1:
		return "a mix: " + strings.Join(described, ", then ")
	case version(run.Line) < 0 || version(run.Line) > last:
		return "not a version: " + described[0]
	case run.Count != VersionLines:
		return fmt.Sprintf("torn: %s, of the %d that a version has", described[0], VersionLines)
	}
	return ""
}

// WholeReads decides the reads of a file that the other client renamed versions over, from version 0, which was there before, to
// the last. It is empty when it holds: every read was a whole version, all of one and none of two, not empty and not missing, and
// the last read was the last version. Otherwise it says what did not hold, with the first read that was not whole.
func WholeReads(reads []Read, last int) string {
	if len(reads) == 0 {
		return "the reader read nothing"
	}
	var problems []string
	bad, first := 0, ""
	for i, read := range reads {
		if problem := readProblem(read, last); problem != "" {
			bad++
			if first == "" {
				first = fmt.Sprintf("read %d: %s", i+1, problem)
			}
		}
	}
	if bad > 0 {
		problems = append(problems, fmt.Sprintf("%d of %d reads were not a whole version; the first, %s", bad, len(reads), first))
	}
	end := reads[len(reads)-1]
	if readProblem(end, last) == "" && version(end.Runs[0].Line) != last {
		problems = append(problems, fmt.Sprintf("in the end the reader read v%04d, and the last version, which the writer renamed over "+
			"it, is v%04d", version(end.Runs[0].Line), last))
	}
	return strings.Join(problems, "; ")
}

// Versions is how many of the versions the reads saw, which the log of the check says.
func Versions(reads []Read) int {
	seen := map[int]bool{}
	for _, read := range reads {
		if len(read.Runs) == 1 {
			seen[version(read.Runs[0].Line)] = true
		}
	}
	delete(seen, -1)
	return len(seen)
}

// ListingDelay is the value of the measure clients.listing-delay: how long each new file that one client made took to be in a listing
// of the directory on the other node, in order, measured by the suite, which is good to about a tenth of a second. unseen is the
// limit that a file was not seen within, and is zero when every file was seen.
func ListingDelay(delays []time.Duration, unseen time.Duration) string {
	shown := make([]string, 0, len(delays))
	longest := time.Duration(0)
	for _, delay := range delays {
		shown = append(shown, tenths(delay))
		longest = max(longest, delay)
	}
	if unseen > 0 {
		value := fmt.Sprintf("more than %s: file %d, which one node made, was not in a listing on the other after %s", unseen, len(delays)+1,
			unseen)
		if len(delays) > 0 {
			value += fmt.Sprintf("; the files before it took %s", strings.Join(shown, ", "))
		}
		return value
	}
	if len(delays) == 0 {
		return "not measured"
	}
	return fmt.Sprintf("%s, the longest of %d files (%s), from the end of the create on one node to the first listing on the other that had it",
		tenths(longest), len(delays), strings.Join(shown, ", "))
}

// tenths is a delay to a tenth of a second, which is as good as the suite measures it.
func tenths(d time.Duration) string {
	if d < 100*time.Millisecond {
		return "under 0.1s"
	}
	return d.Round(100 * time.Millisecond).String()
}

// The values of the measure clients.file-events begin with one of these.
const (
	EventsArrive        = "arrives"
	EventsDoNotArrive   = "does not arrive"
	EventsCannotBeTried = "could not be tested"
)

// FileEvents is the value of the measure clients.file-events from what the watcher on one node said once the other node had made a
// file: `arrived`, `not-arrived`, or `untestable <why>`, which it says before that when it cannot watch, or sees no event of a file
// that it makes itself. tested is false when it could not be tested.
func FileEvents(said string, wait time.Duration) (value string, tested bool) {
	word, why, _ := strings.Cut(strings.TrimSpace(said), " ")
	switch word {
	case "arrived":
		return EventsArrive + ": a watch on one node had an event of the file that the other node made", true
	case "not-arrived":
		return fmt.Sprintf("%s: a watch on one node had no event in %s of the file that the other node made, and has one of a file that "+
			"its own node makes", EventsDoNotArrive, wait), true
	case "untestable":
		return EventsCannotBeTried + ": " + why, false
	}
	return fmt.Sprintf("%s: the watcher said %q", EventsCannotBeTried, said), false
}
