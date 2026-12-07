//go:build footprint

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

package footprint

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// root is the root of the module, from the directory of this package, where go test runs it.
var root = filepath.Join("..", "..")

// The settings of the measurement (docs/development.md), which TestMain reads from the environment and checks.
var (
	// runs is how many times each measurement is made, idle how long a phase without changes lasts, and files how many files the
	// pull and the local change each change.
	runs  = 3
	idle  = 5 * time.Minute
	files = 100
	// The memory limits of the containers, which are those of the sync container and of the chart.
	agentMemory, operatorMemory = "128m", "128m"
)

// TestMain checks the settings before anything is measured, so that a run that cannot finish within the timeout of go test fails
// at once and not when the timeout kills it, which leaves its containers behind (docs/development.md).
func TestMain(m *testing.M) {
	flag.Parse()
	if err := readSettings(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	timeout, _ := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	if need := need(); timeout > 0 && need > timeout {
		_, _ = fmt.Fprintf(os.Stderr, "with FOOTPRINT_RUNS=%d and FOOTPRINT_IDLE=%s the tests can take up to about %s, more than the "+
			"timeout of %s: give make footprint a larger FOOTPRINT_TIMEOUT, or go test a larger -timeout\n", runs, idle, need, timeout)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func readSettings() error {
	agentMemory = cmp.Or(os.Getenv("FOOTPRINT_AGENT_MEMORY"), agentMemory)
	operatorMemory = cmp.Or(os.Getenv("FOOTPRINT_OPERATOR_MEMORY"), operatorMemory)
	for name, value := range map[string]*int{"FOOTPRINT_RUNS": &runs, "FOOTPRINT_FILES": &files} {
		if raw := os.Getenv(name); raw != "" {
			var err error
			if *value, err = strconv.Atoi(raw); err != nil {
				return fmt.Errorf("%s=%q is not a number", name, raw)
			}
		}
	}
	if raw := os.Getenv("FOOTPRINT_IDLE"); raw != "" {
		var err error
		if idle, err = time.ParseDuration(raw); err != nil {
			return fmt.Errorf("FOOTPRINT_IDLE=%q is not a duration, such as 30s or 5m", raw)
		}
	}
	smallest := slices.MinFunc(repositories, func(a, b repository) int { return a.files - b.files })
	switch {
	case runs < 1:
		return fmt.Errorf("FOOTPRINT_RUNS=%d: each measurement needs at least one run", runs)
	case idle <= 0:
		return fmt.Errorf("FOOTPRINT_IDLE=%s: a phase without changes needs a length", idle)
	case files < 1 || files > smallest.files:
		return fmt.Errorf("FOOTPRINT_FILES=%d: the pull edits that many files of every repository, so it must be from 1 to %d, "+
			"the files of the %s one", files, smallest.files, smallest.name)
	}
	return nil
}

// need is about the most that the tests that -run selects take with the settings, -count times: the phases without changes, a
// few minutes for the rest of each run, which took less than one in the runs of docs/footprint.md, the generation of each
// repository, and the builds of the binaries.
func need() time.Duration {
	repos, operator := selected(flag.Lookup("test.run").Value.String())
	total := 5*time.Minute + time.Duration(repos)*(2*time.Minute+time.Duration(runs)*(idle+3*time.Minute))
	if operator {
		total += time.Duration(len(treebindCounts)*runs) * (idle + time.Minute)
	}
	count, _ := strconv.Atoi(flag.Lookup("test.count").Value.String())
	return time.Duration(max(count, 1)) * total
}

// selected is how many repositories of TestAgent and whether TestOperator a -run pattern selects. As go test does, it splits the
// pattern into alternatives at each |, and an alternative into the names of a test and of its subtests at each /. A part that is
// not a valid expression counts as one that selects.
func selected(pattern string) (repos int, operator bool) {
	matches := func(expression, name string) bool {
		matched, err := regexp.MatchString(expression, name)
		return matched || err != nil
	}
	names := map[string]bool{}
	for _, alternative := range split(pattern, '|') {
		parts := split(alternative, '/')
		operator = operator || matches(parts[0], "TestOperator")
		for _, repo := range repositories {
			if matches(parts[0], "TestAgent") && (len(parts) == 1 || matches(parts[1], repo.name)) {
				names[repo.name] = true
			}
		}
	}
	return len(names), operator
}

// split splits a pattern at each separator that is outside brackets and parentheses, as go test splits -run.
func split(pattern string, separator byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			i++
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == separator && depth == 0:
			parts, start = append(parts, pattern[start:i]), i+1
		}
	}
	return append(parts, pattern[start:])
}

// command runs a command and returns what it printed, and fails the test when it fails.
func command(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env, cmd.SysProcAttr = dir, env, dieWithTheTest()
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			stderr = exit.Stderr
		}
		t.Fatalf("%s %s: %v: %s", name, strings.Join(args, " "), err, stderr)
	}
	return strings.TrimSpace(string(out))
}

// dieWithTheTest has the kernel kill a process that the test starts when the test ends, also when it is killed or times out and
// runs no cleanup. The containers, which Docker runs, and the API server and etcd, which envtest starts, are not its processes.
// The kernel ties the signal to the thread that started the process, not to the test's process; the Go runtime ends a thread only
// when a goroutine locked to it ends, which the test does not do, so the signal comes when the test ends.
func dieWithTheTest() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

// build builds a command of the module as ko builds it for the images, and returns the path of the binary.
func build(t *testing.T, dir, pkg string) string {
	t.Helper()
	binary := filepath.Join(dir, filepath.Base(pkg))
	command(t, root, append(os.Environ(), "CGO_ENABLED=0"), "go", "build", "-trimpath", "-ldflags=-s -w", "-o", binary, pkg)
	return binary
}

// uncache takes the pages of a file out of the page cache, so that the container that runs it next reads them and is charged
// for the ones that it uses, as a container is when its image is not in the page cache of the node. Without it they stay charged
// to whatever read or wrote them first, such as the build, and the container's working set leaves them out.
func uncache(t *testing.T, path string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED); err != nil {
		t.Fatal(err)
	}
}

// baseImage is the base image that .ko.yaml gives the images, pinned by digest: the agent's, with its Git and OpenSSH, or the
// operator's.
func baseImage(t *testing.T, agent bool) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".ko.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	pattern := `(?m)^defaultBaseImage: (\S+)$`
	if agent {
		pattern = `(?m)^  github.com/mohanedmoh/treebind/cmd/agent: (\S+)$`
	}
	match := regexp.MustCompile(pattern).FindSubmatch(data)
	if match == nil {
		t.Fatalf(".ko.yaml has no line that matches %s", pattern)
	}
	return string(match[1])
}

// freePort is a port of the loopback that nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port
}

// waitUntil waits for a condition, and fails the test when it does not hold within the timeout.
func waitUntil(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !condition(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, timeout)
		}
	}
}

// container is a container that runs one of the binaries as the user of the test, in the network of the machine, so that it
// reaches the ssh server and the API server on the loopback.
type container struct {
	name   string
	pid    int
	cgroup string
	// started is when Docker started it (State.StartedAt), with a reading of the monotonic clock.
	started time.Time
}

// startContainer starts a container with the restrictions of the sync pod and the operator's pod: a read-only root filesystem,
// no capabilities, no privilege escalation, and a memory limit without swap. It is removed when the test ends, also when it was
// made but did not start.
func startContainer(t *testing.T, name, image, memory string, options []string, args ...string) container {
	t.Helper()
	run := []string{"run", "-d", "--name", name, "--network", "host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--memory", memory, "--memory-swap", memory}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	command(t, "", nil, "docker", slices.Concat(run, options, []string{image}, args)...)
	state := strings.Fields(command(t, "", nil, "docker", "inspect", "-f", "{{.State.Pid}} {{.State.StartedAt}}", name))
	pid, err := strconv.Atoi(state[0])
	if err != nil {
		t.Fatal(err)
	}
	startedAt, err := time.Parse(time.RFC3339Nano, state[1])
	if err != nil {
		t.Fatal(err)
	}
	// The time of Docker has no reading of the monotonic clock, on which the test takes the length of a phase, so the start is
	// placed on it as now less the time that has passed since, which a step of the wall clock cannot then change.
	started := time.Now().Add(-time.Since(startedAt))
	// The cgroup of a process is one line, 0::<path>, on cgroup v2.
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatal(err)
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "0::")
	if !ok {
		t.Fatalf("the container is not in a cgroup of cgroup v2, which the measurement reads: %s", data)
	}
	return container{name: name, pid: pid, cgroup: filepath.Join("/sys/fs/cgroup", path), started: started}
}

// stop stops the container as the kubelet stops a pod, and fails the test when the main process did not end well or the kernel
// killed a process of the container for memory, which would make the figures those of another run.
func (c container) stop(t *testing.T) {
	t.Helper()
	if killed := keyed(filepath.Join(c.cgroup, "memory.events"))["oom_kill"]; killed > 0 {
		t.Errorf("the kernel killed %d processes of %s for memory", killed, c.name)
	}
	command(t, "", nil, "docker", "stop", "-t", "30", c.name)
	if code := command(t, "", nil, "docker", "inspect", "-f", "{{.State.ExitCode}}", c.name); code != "0" {
		t.Errorf("%s ended with %s: %s", c.name, code, c.logs(t))
	}
	command(t, "", nil, "docker", "rm", c.name)
}

func (c container) logs(t *testing.T) string {
	t.Helper()
	out, _ := exec.Command("docker", "logs", c.name).CombinedOutput()
	return string(out)
}
