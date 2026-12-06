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
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// root is the root of the module, from the directory of this package, where go test runs it.
var root = filepath.Join("..", "..")

// runs is how many times each measurement is made: FOOTPRINT_RUNS, 3 unless set.
func runs(t *testing.T) int {
	return setting(t, "FOOTPRINT_RUNS", 3, strconv.Atoi)
}

// idle is how long a phase without changes lasts: FOOTPRINT_IDLE, 5 minutes unless set.
func idle(t *testing.T) time.Duration {
	return setting(t, "FOOTPRINT_IDLE", 5*time.Minute, time.ParseDuration)
}

func setting[T any](t *testing.T, name string, fallback T, parse func(string) (T, error)) T {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := parse(raw)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, raw, err)
	}
	return value
}

// command runs a command and returns what it printed, and fails the test when it fails.
func command(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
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
}

// startContainer starts a container with the restrictions of the sync pod and the operator's pod: a read-only root filesystem,
// no capabilities, no privilege escalation, and a memory limit without swap. It is removed when the test ends.
func startContainer(t *testing.T, name, image, memory string, options []string, args ...string) container {
	t.Helper()
	run := []string{"run", "-d", "--name", name, "--network", "host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--memory", memory, "--memory-swap", memory}
	command(t, "", nil, "docker", slices.Concat(run, options, []string{image}, args)...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	pid, err := strconv.Atoi(command(t, "", nil, "docker", "inspect", "-f", "{{.State.Pid}}", name))
	if err != nil {
		t.Fatal(err)
	}
	// The cgroup of a process is one line, 0::<path>, on cgroup v2.
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatal(err)
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "0::")
	if !ok {
		t.Fatalf("the container is not in a cgroup of cgroup v2, which the measurement reads: %s", data)
	}
	return container{name: name, pid: pid, cgroup: filepath.Join("/sys/fs/cgroup", path)}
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
