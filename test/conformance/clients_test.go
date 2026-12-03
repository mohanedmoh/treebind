//go:build conformance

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

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/checks"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
	"github.com/mohanedmoh/treebind/test/utils"
)

// Group 4, several clients: two pods of the suite on two nodes, which mount the claim of the run at once, as only a claim of
// ReadWriteMany can be mounted. They use the claim of the run, and not one of their own: a second claim would be a second volume of
// the class, made and removed for the group, and a class is tested on the volume that the Treebind was given. They mount a directory
// of the claim of their own, `clients`, beside the directory that the Treebind syncs and its state directory `.treebind`: the agent
// watches and scans only the directory that it syncs, so nothing of its sync and nothing of theirs meet. They run last, with the
// Treebind that the checks of failure made again still syncing.
const (
	clientOne    = "conformance-client-1"
	clientTwo    = "conformance-client-2"
	clientsLabel = "conformance-clients"
	// clientsSubPath is the directory of the claim that the clients mount, at clientsMount.
	clientsSubPath = "clients"
	clientsMount   = "/clients"
)

// clientsManifest is the two pods of the clients: busybox, not privileged, on nodes of Linux, each with the claim of the run, and
// kept on two nodes by a required anti-affinity between them on the name of the node, which names no node. On a cluster that has no second node for the
// second pod, the scheduler leaves it Pending as unschedulable.
func clientsManifest() string {
	var manifest strings.Builder
	for _, name := range []string{clientOne, clientTwo} {
		fmt.Fprintf(&manifest, `---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
  namespace: %[2]s
  labels:
    app.kubernetes.io/name: %[3]s
spec:
  # sleep does not end at SIGTERM, and a pod that waits out the default grace period holds up the removal of the namespace.
  terminationGracePeriodSeconds: 1
  # busybox is an image of Linux, and facts.Schedulable counts only the nodes of Linux.
  nodeSelector: {kubernetes.io/os: linux}
  affinity:
    podAntiAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
      - labelSelector:
          matchLabels:
            app.kubernetes.io/name: %[3]s
        topologyKey: kubernetes.io/hostname
  containers:
  - name: client
    image: %[4]s
    command: ["sleep", "3600"]
    volumeMounts:
    - {name: data, mountPath: %[5]s, subPath: %[6]s}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: %[7]s
`, name, run.namespace, clientsLabel, appImage, clientsMount, clientsSubPath, claimName)
	}
	return manifest.String()
}

// clientsStand reads how the pods of the clients stand.
func clientsStand(ctx context.Context) ([]facts.Client, error) {
	output, err := kubectl(ctx, "-n", run.namespace, "get", "pods", "-l", "app.kubernetes.io/name="+clientsLabel, "-o", "json")
	if err != nil {
		return nil, err
	}
	return facts.ClientsFromJSON([]byte(output))
}

// clientsMountTheClaim counts the nodes that a pod can be scheduled on, and skips the group on a cluster with fewer than two. It
// makes the two clients, and waits for them to run on two nodes. A client that the scheduler cannot place away from the other is a
// cluster without the second node, unless the scheduler names the volume; a client that is placed and does not start is a claim that
// two nodes cannot mount (facts.Unplaced).
func clientsMountTheClaim(ctx context.Context) error {
	output, err := kubectlUntilItAnswers(ctx, "the nodes to be read", "get", "nodes", "-o", "json")
	if err != nil {
		return err
	}
	nodes, err := facts.NodesFromJSON([]byte(output))
	if err != nil {
		return err
	}
	schedulable := facts.Schedulable(nodes)
	if schedulable < 2 {
		return report.Skip(facts.TooFewNodes(schedulable, len(nodes)))
	}

	if _, err := kubectlStdin(ctx, clientsManifest(), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("make the pods of the clients: %w", err)
	}
	var clients []facts.Client
	err = waitFor(ctx, "the two clients to run", 5*time.Minute, func(ctx context.Context) (bool, string, error) {
		stand, err := clientsStand(ctx)
		if err != nil {
			return false, err.Error(), nil
		}
		clients = stand
		return facts.Running(stand), describeClients(stand), nil
	})
	var failure *checkFailure
	switch {
	case errors.As(err, &failure):
		// The wait is over: the last event of each client that does not run is read once.
		late, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for i := range clients {
			if !clients[i].Running {
				clients[i].Event = lastEvent(late, "Pod", clients[i].Name)
			}
		}
	case err != nil:
		return err
	}
	switch placement, reason := facts.Place(clients, schedulable); placement {
	case facts.OnTwoNodes:
		return err
	case facts.NoSecondNode:
		return report.Skip(reason)
	default:
		if err != nil {
			reason += "; " + err.Error()
		}
		return fail("%s", reason)
	}
}

// describeClients says how the clients stand, in a line, for a wait that goes on.
func describeClients(clients []facts.Client) string {
	if len(clients) == 0 {
		return "there are no pods of the clients"
	}
	parts := make([]string, 0, len(clients))
	for _, client := range clients {
		state := "runs"
		switch {
		case client.Unschedulable != "":
			state = "cannot be scheduled: " + client.Unschedulable
		case client.Node == "":
			state = "is not scheduled yet"
		case !client.Running:
			state = "is placed and does not run yet"
			if client.Waiting != "" {
				state += " (" + client.Waiting + ")"
			}
		}
		parts = append(parts, client.Name+" "+state)
	}
	return strings.Join(parts, "; ")
}

// readyLine is what a script of a client says when it is ready.
const readyLine = "ready"

// session is a script that runs in a pod of the run and talks with the suite while it runs, through kubectl exec -i: it says lines,
// which the suite waits for and takes the time of, and reads the lines that the suite sends it. That is how the suite starts the two
// clients at one moment, and times what one sees of the other, without asking the clocks of two nodes to agree.
type session struct {
	pod    string
	cancel context.CancelFunc
	stdin  io.WriteCloser
	// stderr is what kubectl said, which is read once the command has ended.
	stderr bytes.Buffer

	mu     sync.Mutex
	lines  []string
	times  []time.Time
	cursor int
	err    error
	// more has a value when a line came or the command ended, and ended is closed when it has ended.
	more, ended chan struct{}
}

// startSession runs the script with sh in the pod. The session ends with the context, and with stop.
func startSession(ctx context.Context, pod, script string) (*session, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &session{pod: pod, cancel: cancel, more: make(chan struct{}, 1), ended: make(chan struct{})}
	cmd := exec.CommandContext(ctx, "kubectl", "-n", run.namespace, "exec", "-i", pod, "--", "sh", "-c", script)
	// A kubectl that the end of the context killed can leave a child that holds its pipes, and the wait for them has no end.
	cmd.WaitDelay = 5 * time.Second
	cmd.Stderr = &s.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start a script in %s: %w", pod, err)
	}
	s.stdin = stdin
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			s.mu.Lock()
			s.lines = append(s.lines, scanner.Text())
			s.times = append(s.times, time.Now())
			s.mu.Unlock()
			s.signal()
		}
		err := cmd.Wait()
		s.mu.Lock()
		s.err = err
		s.mu.Unlock()
		close(s.ended)
		s.signal()
	}()
	return s, nil
}

func (s *session) signal() {
	select {
	case s.more <- struct{}{}:
	default:
	}
}

// await waits for the next line that begins with one of the words, and returns it and when the suite read it. A script that ends
// first, or the limit (as scaled), is a failure of the check that says what the script said last and what kubectl said.
func (s *session) await(ctx context.Context, what string, limit time.Duration, words ...string) (string, time.Time, error) {
	deadline := time.After(scaled(limit))
	for {
		s.mu.Lock()
		for ; s.cursor < len(s.lines); s.cursor++ {
			for _, word := range words {
				if line := s.lines[s.cursor]; line == word || strings.HasPrefix(line, word+" ") {
					at := s.times[s.cursor]
					s.cursor++
					s.mu.Unlock()
					return line, at, nil
				}
			}
		}
		s.mu.Unlock()
		select {
		case <-s.more:
		case <-s.ended:
			// The end of the context kills kubectl, and the script ends with it: that is the end of the context, and not of the script.
			if ctx.Err() != nil {
				return "", time.Time{}, ctx.Err()
			}
			// What came before the end has been read above, once more after the signal of the end.
			s.mu.Lock()
			caught := s.cursor < len(s.lines)
			s.mu.Unlock()
			if !caught {
				return "", time.Time{}, fail("the script in %s ended before %s; %s", s.pod, what, s.said())
			}
		case <-deadline:
			return "", time.Time{}, fail("timed out after %s waiting for %s in %s; %s", scaled(limit).Round(time.Second), what, s.pod,
				s.said())
		case <-ctx.Done():
			return "", time.Time{}, ctx.Err()
		}
	}
}

// said is what the script said last, and what kubectl said once it has ended, for a failure.
func (s *session) said() string {
	s.mu.Lock()
	last := "it said nothing"
	if len(s.lines) > 0 {
		last = fmt.Sprintf("it said last %q", s.lines[len(s.lines)-1])
	}
	s.mu.Unlock()
	select {
	case <-s.ended:
		if text := strings.TrimSpace(s.stderr.String()); text != "" {
			last += "; kubectl said " + oneLine(text, nil)
		}
	default:
	}
	return last
}

// send gives the script a line on its input. A script that ended with the context of the check cannot take it, which is the end of
// the check (an interrupt, or its time) and not a problem of the run.
func (s *session) send(ctx context.Context, line string) error {
	if _, err := io.WriteString(s.stdin, line+"\n"); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("send %q to the script in %s: %w", line, s.pod, ctx.Err())
		}
		return fmt.Errorf("send %q to the script in %s: %w; %s", line, s.pod, err, s.said())
	}
	return nil
}

// finish waits for the script to end, and returns all that it said. A script that does not end in the limit (as scaled) is a failure
// of the check.
func (s *session) finish(ctx context.Context, what string, limit time.Duration) ([]string, error) {
	_ = s.stdin.Close()
	select {
	case <-s.ended:
	case <-time.After(scaled(limit)):
		return nil, fail("timed out after %s waiting for %s in %s; %s", scaled(limit).Round(time.Second), what, s.pod, s.said())
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// A script that kubectl ended because the context did is the end of the context.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.mu.Lock()
	err, lines := s.err, append([]string(nil), s.lines...)
	s.mu.Unlock()
	if err != nil {
		return nil, fail("the script in %s ended with an error before %s: %v; %s", s.pod, what, err, s.said())
	}
	return lines, nil
}

// stop ends the session, whatever it does, and waits for kubectl to end.
func (s *session) stop() {
	_ = s.stdin.Close()
	s.cancel()
	select {
	case <-s.ended:
	case <-time.After(10 * time.Second):
	}
}

// seconds is a wait as the scripts take it: scaled, in whole seconds, at least one.
func seconds(limit time.Duration) string {
	return strconv.Itoa(max(1, int(scaled(limit).Seconds())))
}

// raceNames are the names that the clients race to create.
func raceNames() []string {
	names := make([]string, 0, checks.RaceNames)
	for i := 1; i <= checks.RaceNames; i++ {
		names = append(names, fmt.Sprintf("race-%04d", i))
	}
	return names
}

// raceDir is the directory of the races of exclusive creates. Each race has a directory of its own in it, so that a race that is run
// again has fresh names.
const raceDir = clientsMount + "/exclusive"

// raceScript is the script of a client of a race in the directory. It says `ready` when it is ready and waits for `go`, then creates
// each name exclusively, in the order that both clients have, and says `won` or `lost` with what the shell said. `set -C` makes the
// shell create the file of a `>` with O_CREAT|O_EXCL, as Git creates a lock file and the agent a slot of the writer lock; a `>|` is
// not exclusive, and is what the file of the message uses.
func raceScript(client, dir string, names []string) string {
	return `set -C
mkdir -p ` + dir + ` 2>&1 && cd ` + dir + ` || { echo "error: the directory ` + dir + ` cannot be used"; exit 1; }
echo ready
read -r go
for n in ` + strings.Join(names, " ") + `; do
  if { echo ` + client + ` > "$n"; } 2>|/tmp/race-said; then
    echo "won $n"
  else
    read -r said < /tmp/race-said
    echo "lost $n $said"
  fi
done
echo done
`
}

// exclusiveCreate has the two clients race to create the same names exclusively, and decides the race by facts.ExclusiveRace: a
// name created by both, by neither, or that holds what the other wrote fails the check, whatever the race was. A race in which a
// client created fewer than checks.RaceMinimum of the names was not contested, and showed nothing of two creates of one name at
// once: it is run again, with fresh names, up to checks.RaceTries races while the time of the check allows, and then the check is
// skipped. How many names each client created in each race is the measure checks.RaceSplitMeasure.
func exclusiveCreate(ctx context.Context) error {
	names := raceNames()
	var splits []string
	for races := 1; ; races++ {
		started := time.Now()
		clients, err := raceOnce(ctx, fmt.Sprintf("%s/%d", raceDir, races), names)
		if err != nil {
			return err
		}
		split := facts.RaceSplit(len(names), clients)
		splits = append(splits, split)
		run.measure(checks.RaceSplitMeasure, strings.Join(splits, ", then "))
		if verdict := facts.ExclusiveRace(names, clients); verdict != "" {
			if races > 1 {
				verdict = fmt.Sprintf("in race %d, as the ones before were not contested: %s", races, verdict)
			}
			return fail("%s", verdict)
		}
		thin := facts.Uncontested(len(names), clients, checks.RaceMinimum)
		if thin == "" {
			progress("     %s and %s created %s", clients[0].ID, clients[1].ID, split)
			return nil
		}
		left := time.Hour
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		if !facts.RaceAgain(races, checks.RaceTries, time.Since(started), left) {
			return report.Skip(facts.NotContestedReason(races, thin))
		}
		progress("     race %d was not contested: %s; it is run again with fresh names", races, thin)
	}
}

// raceOnce starts the two clients at one moment, and they race to create the same names exclusively in the directory. The moment is
// the line `go` that the suite writes to the two of them, one after the other, once both have said that they are ready: the lines
// reach the two pods some milliseconds apart, through the API server and the kubelets, and the clients try the names in the same
// order, so the one that is behind finds the names that the other made until it has caught up, and then the two race for the same
// names. Then each reads what every name holds.
func raceOnce(ctx context.Context, dir string, names []string) ([]facts.RaceClient, error) {
	var sessions []*session
	defer func() {
		for _, s := range sessions {
			s.stop()
		}
	}()
	for _, pod := range []string{clientOne, clientTwo} {
		s, err := startSession(ctx, pod, raceScript(pod, dir, names))
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, s)
	}
	for _, s := range sessions {
		if _, _, err := s.await(ctx, "the client to be ready to race", time.Minute, readyLine); err != nil {
			return nil, err
		}
	}
	for _, s := range sessions {
		if err := s.send(ctx, "go"); err != nil {
			return nil, err
		}
	}

	clients := make([]facts.RaceClient, 0, len(sessions))
	for _, s := range sessions {
		lines, err := s.finish(ctx, "the end of the race", 2*time.Minute)
		if err != nil {
			return nil, err
		}
		creates, err := facts.ParseCreates(lines)
		if err != nil {
			return nil, fail("%s: %v", s.pod, err)
		}
		clients = append(clients, facts.RaceClient{ID: s.pod, Creates: creates})
	}
	// Each client reads the names once both have ended, so that each reads what the other wrote, and none a file that the other has
	// created and not written yet.
	for i := range clients {
		contents, err := kubectlUntilItAnswers(ctx, "the names of the race to be read in "+clients[i].ID, "-n", run.namespace, "exec",
			clients[i].ID, "--", "sh", "-c", "cd "+dir+" && grep -H '' race-* 2>&1; exit 0")
		if err != nil {
			return nil, err
		}
		clients[i].Read = facts.ParseRaceNames(utils.GetNonEmptyLines(contents))
	}
	return clients, nil
}

// renameDir is the directory of the file that one client renames over and the other reads.
const renameDir = clientsMount + "/rename"

// The waits of the rename: for the first version to be whole on the node of the reader, and for the renames, after which the reader
// waits as long again for the last version.
const (
	firstVersionWithin = time.Minute
	lastVersionWithin  = 2 * time.Minute
)

// versionLines are the lines that the versions of the file are made of, quoted for the shell, from the first to the last.
func versionLines() []string {
	lines := make([]string, 0, checks.Versions+1)
	for i := 0; i <= checks.Versions; i++ {
		lines = append(lines, utils.ShellQuote(facts.VersionLine(i)))
	}
	return lines
}

// writerScript writes the first version of the file and says `ready`, and at `go` renames each later version over it: written in
// full to a file of its own in the same directory, with many writes, and renamed over the file, as Git replaces a ref or its index.
func writerScript() string {
	lines := versionLines()
	return `mkdir -p ` + renameDir + ` 2>&1 && cd ` + renameDir + ` || { echo "error: the directory ` + renameDir + ` cannot be used"; exit 1; }
i=0
version() { yes "$1" | head -n ` + strconv.Itoa(facts.VersionLines) + ` > "tmp-$i" && mv -f "tmp-$i" target; }
version ` + lines[0] + ` || { echo "error: the first version cannot be written"; exit 1; }
echo ready
read -r go
for line in ` + strings.Join(lines[1:], " ") + `; do
  i=$((i+1))
  version "$line" || { echo "error: version $i cannot be written"; exit 1; }
done
echo done
`
}

// readerScript reads the file in a loop with uniq -c, which counts its runs of equal lines. It waits for the first version to be
// whole on its node and says `ready`, or `never-ready` with its last read. From then on it says `read` and what uniq said for each
// read, until a read has the last version or its time is up, and then `end`. For the time that the writer has for the renames the
// loop reads as often as the node lets it, to read while the renames happen, and for as long again it reads twice a second, as no
// rename is left to catch and only the last version is waited for: the loop ends at the last version, which comes seconds after
// the first on a volume that holds.
func readerScript() string {
	lines := versionLines()
	last := fmt.Sprintf("v%04d ", checks.Versions)
	return `f=` + renameDir + `/target
first=$(yes ` + lines[0] + ` | head -n ` + strconv.Itoa(facts.VersionLines) + ` | uniq -c)
end=$(( $(date +%s) + ` + seconds(firstVersionWithin) + ` ))
until [ "$(uniq -c "$f" 2>&1)" = "$first" ]; do
  if [ "$(date +%s)" -ge "$end" ]; then echo never-ready; echo read; uniq -c "$f" 2>&1; echo end; exit 0; fi
  sleep 0.05
done
echo ready
now=$(date +%s)
fast=$(( now + ` + seconds(lastVersionWithin) + ` ))
end=$(( now + ` + seconds(2*lastVersionWithin) + ` ))
n=0
slow=
while :; do
  r=$(uniq -c "$f" 2>&1)
  echo read
  echo "$r"
  case "$r" in *"` + last + `"*) break ;; esac
  n=$((n+1))
  if [ -n "$slow" ] || [ $((n % 25)) -eq 0 ]; then
    now=$(date +%s)
    if [ "$now" -ge "$end" ]; then break; fi
    if [ "$now" -ge "$fast" ]; then slow=1; fi
  fi
  if [ -n "$slow" ]; then sleep 0.5; fi
done
echo end
`
}

// renameIsWhole has one client rename versions over a file while the other reads it, and decides the reads with facts.WholeReads.
// The reader reads from the moment the first version is whole on its node, through all the renames, which take seconds, until it
// reads the last version, for up to the two minutes that the writer has for the renames and two more: at least two minutes after the
// last rename, more than the minute for which a client of NFS keeps the attributes of a file by default, after which a reader that
// has not seen the last version will not. It does not show that a reader sees every version,
// what a reader that holds the file open across a rename sees, or anything of more than two clients.
func renameIsWhole(ctx context.Context) error {
	writer, err := startSession(ctx, clientOne, writerScript())
	if err != nil {
		return err
	}
	defer writer.stop()
	if _, _, err := writer.await(ctx, "the first version of the file to be written", time.Minute, readyLine); err != nil {
		return err
	}
	reader, err := startSession(ctx, clientTwo, readerScript())
	if err != nil {
		return err
	}
	defer reader.stop()
	line, _, err := reader.await(ctx, "the first version to be whole on the other node", firstVersionWithin+30*time.Second, readyLine,
		"never-ready")
	if err != nil {
		return err
	}
	if line == "never-ready" {
		lines, err := reader.finish(ctx, "the end of the reads", 30*time.Second)
		if err != nil {
			return err
		}
		return fail("the first version of the file, which %s wrote, was not whole in %s after %s; the last read was %s", clientOne,
			clientTwo, scaled(firstVersionWithin).Round(time.Second), describeRead(facts.ParseReads(lines)))
	}
	if err := writer.send(ctx, "go"); err != nil {
		return err
	}
	line, _, err = writer.await(ctx, "the renames", lastVersionWithin, "done", "error:")
	if err != nil {
		return err
	}
	if line != "done" {
		return fail("%s could not write the file: %s", clientOne, line)
	}
	lines, err := reader.finish(ctx, "the end of the reads", 2*lastVersionWithin+30*time.Second)
	if err != nil {
		return err
	}
	reads := facts.ParseReads(lines)
	if verdict := facts.WholeReads(reads, checks.Versions); verdict != "" {
		return fail("%s read the file that %s renamed versions over: %s", clientTwo, clientOne, verdict)
	}
	progress("     %s read the file %d times while %s renamed %d versions over it, and saw %d of them", clientTwo, len(reads), clientOne,
		checks.Versions, facts.Versions(reads))
	return nil
}

// describeRead says what the last of the reads was.
func describeRead(reads []facts.Read) string {
	if len(reads) == 0 {
		return "none"
	}
	read := reads[len(reads)-1]
	if read.Error != "" {
		return strconv.Quote(read.Error)
	}
	runs := make([]string, 0, len(read.Runs))
	for _, lines := range read.Runs {
		first, _, _ := strings.Cut(lines.Line, " ")
		runs = append(runs, fmt.Sprintf("%d lines of %q", lines.Count, first))
	}
	if len(runs) == 0 {
		return "an empty file"
	}
	return strings.Join(runs, ", then ")
}

// listingDir is the directory in which one client makes files and the other lists them.
const listingDir = clientsMount + "/listing"

// The files of the listing delay, and how long one may take to be seen before the measure says that it was not.
const (
	listedFiles  = 3
	listedWithin = 90 * time.Second
)

// listingDelay measures how long a new file that one client makes takes to be in a listing of the directory on the other node. The
// lister lists the directory in a loop. The suite asks the maker for a file, takes the time at which the maker said that it made it,
// and the time at which the lister said that it saw it: both lines come to the suite through kubectl, so the measure is good to about
// a tenth of a second, on the clock of the suite. It records the measure, which decides nothing, and fails only when a file cannot
// be made.
func listingDelay(ctx context.Context) error {
	names := make([]string, 0, listedFiles)
	for i := 1; i <= listedFiles; i++ {
		names = append(names, fmt.Sprintf("listed-%d", i))
	}
	maker, err := startSession(ctx, clientOne, `d=`+listingDir+`
mkdir -p "$d" 2>&1 && cd "$d" || { echo "error: the directory $d cannot be used"; exit 1; }
echo ready
while read -r name; do
  if : > "$name"; then echo "created $name"; else echo "error: $name cannot be made"; fi
done
`)
	if err != nil {
		return err
	}
	defer maker.stop()
	if _, _, err := maker.await(ctx, "the client that makes the files to be ready", time.Minute, readyLine); err != nil {
		return err
	}
	// The lister begins to wait for the first file once it is ready, so it starts after the maker is: the start of the maker does not
	// take from the time that it waits.
	lister, err := startSession(ctx, clientTwo, `d=`+listingDir+`
mkdir -p "$d" 2>&1 && ls -A "$d" > /dev/null || { echo "error: the directory $d cannot be listed"; exit 1; }
echo ready
for name in `+strings.Join(names, " ")+`; do
  end=$(( $(date +%s) + `+seconds(listedWithin+2*time.Second)+` ))
  n=0
  until ls -A "$d" | grep -qxF "$name"; do
    n=$((n+1))
    if [ $((n % 20)) -eq 0 ] && [ "$(date +%s)" -ge "$end" ]; then echo "unseen $name"; exit 0; fi
    sleep 0.05
  done
  echo "seen $name"
done
echo done
`)
	if err != nil {
		return err
	}
	defer lister.stop()
	if _, _, err := lister.await(ctx, "the client that lists the files to be ready", time.Minute, readyLine); err != nil {
		return err
	}

	var delays []time.Duration
	unseen := time.Duration(0)
	for _, name := range names {
		if err := maker.send(ctx, name); err != nil {
			return err
		}
		line, made, err := maker.await(ctx, "the file "+name+" to be made", 30*time.Second, "created", "error:")
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, "created") {
			return fail("%s could not make a file: %s", clientOne, line)
		}
		// The lister says when it has not seen the file for longer than listedWithin, which it began to wait for before the file was
		// made, so the suite waits for it a little longer.
		said, seen, err := lister.await(ctx, "the file "+name+" in a listing", listedWithin+30*time.Second, "seen "+name, "unseen "+name)
		if err != nil {
			return err
		}
		if strings.HasPrefix(said, "unseen") {
			unseen = scaled(listedWithin)
			break
		}
		delays = append(delays, seen.Sub(made))
	}
	run.measure(checks.ListingDelayMeasure, facts.ListingDelay(delays, unseen))
	return nil
}

// eventsDir is the directory that one client watches and the other makes a file in.
const eventsDir = clientsMount + "/events"

// eventsWithin is how long the watcher waits for the event of the file that the other node made: an event that a file system passes
// from one node to another comes at once or not at all, and the watcher has seen an event of a file of its own node before.
const eventsWithin = 30 * time.Second

// fileEvents measures whether a watch of a directory with inotify, through busybox inotifyd, on one node has an event of a file that
// the other node makes. The watcher first makes files itself until it sees an event of one, so that a watch that does not work is
// not told as an event that does not arrive. It records the measure, which decides nothing; when the watch cannot be made to work the
// check is skipped, and says why.
func fileEvents(ctx context.Context) error {
	waits := strconv.Itoa(max(1, int(scaled(eventsWithin)/(200*time.Millisecond))))
	watcher, err := startSession(ctx, clientTwo, `d=`+eventsDir+`
command -v inotifyd > /dev/null || { echo "untestable busybox in the image has no inotifyd"; exit 0; }
mkdir -p "$d" 2>&1 || { echo "untestable the directory $d cannot be made"; exit 0; }
inotifyd - "$d:nwy" > /tmp/events 2> /tmp/inotifyd-said &
pid=$!
i=0
until grep -q own-node /tmp/events; do
  if ! kill -0 $pid 2> /dev/null; then read -r said < /tmp/inotifyd-said; echo "untestable inotifyd ended: $said"; exit 0; fi
  if [ $i -ge 50 ]; then kill $pid; echo "untestable a watch had no event in 10s of a file that its own node made"; exit 0; fi
  : > "$d/own-node-$i"
  sleep 0.2
  i=$((i+1))
done
echo ready
read -r go
i=0
until grep -q other-node /tmp/events; do
  if [ $i -ge `+waits+` ]; then kill $pid; echo not-arrived; exit 0; fi
  sleep 0.2
  i=$((i+1))
done
kill $pid
echo arrived
`)
	if err != nil {
		return err
	}
	defer watcher.stop()
	line, _, err := watcher.await(ctx, "the watch to be ready", 30*time.Second, readyLine, "untestable")
	if err != nil {
		return err
	}
	if line == readyLine {
		// The maker makes the directory as well: the one that the watcher made may not be in a lookup on its node yet.
		if _, err := kubectlUntilItAnswers(ctx, "a file to be made in "+clientOne, "-n", run.namespace, "exec", clientOne, "--", "sh",
			"-c", "mkdir -p "+eventsDir+" && : > "+eventsDir+"/other-node"); err != nil {
			return err
		}
		if err := watcher.send(ctx, "go"); err != nil {
			return err
		}
		if line, _, err = watcher.await(ctx, "the event of the file of the other node", eventsWithin+15*time.Second, "arrived",
			"not-arrived"); err != nil {
			return err
		}
	}
	value, tested := facts.FileEvents(line, scaled(eventsWithin))
	run.measure(checks.FileEventsMeasure, value)
	if !tested {
		return report.Skip(value)
	}
	return nil
}
