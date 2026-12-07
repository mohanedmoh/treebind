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

// Package footprint measures the CPU time and the memory of the sync agent and of the operator, idle and while they sync
// (docs/footprint.md, `make footprint`). Each runs in a container of its own, as in its pod, and what the processes of the
// container use is read from its cgroup and from /proc, so that the other work of the machine is not counted. It has the build
// tag footprint, so `make test` does not build it.
package footprint

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sampleEvery is how often the memory is read. A process that lives shorter than that, as a small Git command can, may be missed
// by every sample: the peaks are the most that a sample saw.
const sampleEvery = 5 * time.Millisecond

// clockTick is the unit of the CPU times of /proc/<pid>/stat, USER_HZ, which is 100 on the architectures that Kubernetes runs on.
// Go cannot ask sysconf for it without cgo.
const clockTick = 10 * time.Millisecond

const mib = 1 << 20

var pageSize = int64(os.Getpagesize())

// rss is the resident memory of a process, or 0 when it has ended.
func rss(pid int) int64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, _ := strconv.ParseInt(fields[1], 10, 64)
	return pages * pageSize
}

// peakRSS is the most resident memory that a process ever had (VmHWM), or 0 when it has ended.
func peakRSS(pid int) int64 {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kib, _ := strconv.ParseInt(strings.Fields(rest)[0], 10, 64)
			return kib << 10
		}
	}
	return 0
}

// cpuTime is the CPU time that a process used itself, without that of its children.
func cpuTime(pid int) time.Duration {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// The name of the command is in parentheses and may hold anything, so the fields are counted from after it: utime and stime
	// are the 14th and the 15th of the line, and the 12th and the 13th after the name.
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	user, _ := strconv.ParseInt(fields[11], 10, 64)
	system, _ := strconv.ParseInt(fields[12], 10, 64)
	return time.Duration(user+system) * clockTick
}

// keyed reads a file of lines of a key and a number, as memory.stat and cpu.stat are.
func keyed(path string) map[string]int64 {
	values := map[string]int64{}
	data, _ := os.ReadFile(path)
	for line := range strings.Lines(string(data)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			values[key], _ = strconv.ParseInt(value, 10, 64)
		}
	}
	return values
}

// usage is what the processes of a container used in one phase.
type usage struct {
	Wall time.Duration
	// CPU is the CPU time of every process of the container, the children that ended included, and Own that of the main process
	// alone, the agent or the operator.
	CPU, Own time.Duration
	// WorkingSet is the most memory of the container without its inactive page cache, which is what the kubelet and kubectl top
	// call the working set, and Anon the most of its anonymous memory.
	WorkingSet, Anon int64
	// Tree is the most that the resident memory of the processes added up to in one sample, Main the most of the main process,
	// and MeanMain the mean of the main process over the samples.
	Tree, Main, MeanMain int64
	// Processes is the most processes that a sample saw.
	Processes int
}

// sampler reads what the processes of a container use, every sampleEvery, while a phase runs.
type sampler struct {
	// pid is the main process, and cgroup the directory of the container's cgroup.
	pid    int
	cgroup string

	mu                 sync.Mutex
	current            *usage
	start              time.Time
	cpuStart, ownStart time.Duration
	sumMain, samples   int64
	stop, done         chan struct{}
}

// newSampler starts to sample a container that has just started, and begins its first phase at the start of the container, with
// the CPU time that its cgroup and its main process have used since they were made, which is all of it. Its memory is sampled
// only from now on, a little after the start, which the test logs.
func newSampler(t *testing.T, c container) *sampler {
	s := &sampler{pid: c.pid, cgroup: c.cgroup, stop: make(chan struct{}), done: make(chan struct{}), current: &usage{},
		start: c.started}
	t.Logf("the samples of %s begin %s after its start", c.name, time.Since(c.started).Round(time.Millisecond))
	s.sample()
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(sampleEvery)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return s
}

func (s *sampler) close() {
	close(s.stop)
	<-s.done
}

// sample holds the lock while it reads, so that what it reads goes to the phase in which it was read.
func (s *sampler) sample() {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.current
	if u == nil {
		return
	}
	data, _ := os.ReadFile(filepath.Join(s.cgroup, "cgroup.procs"))
	pids := strings.Fields(string(data))
	var tree, main int64
	for _, field := range pids {
		pid, _ := strconv.Atoi(field)
		resident := rss(pid)
		tree += resident
		if pid == s.pid {
			main = resident
		}
	}
	stat := keyed(filepath.Join(s.cgroup, "memory.stat"))
	current, _ := os.ReadFile(filepath.Join(s.cgroup, "memory.current"))
	charged, _ := strconv.ParseInt(strings.TrimSpace(string(current)), 10, 64)
	u.Tree, u.Main = max(u.Tree, tree), max(u.Main, main)
	u.WorkingSet, u.Anon = max(u.WorkingSet, charged-stat["inactive_file"]), max(u.Anon, stat["anon"])
	u.Processes = max(u.Processes, len(pids))
	s.sumMain += main
	s.samples++
}

// cpu is the CPU time of every process that the container ever had.
func (s *sampler) cpu() time.Duration {
	return time.Duration(keyed(filepath.Join(s.cgroup, "cpu.stat"))["usage_usec"]) * time.Microsecond
}

// begin starts a phase.
func (s *sampler) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current, s.sumMain, s.samples = &usage{}, 0, 0
	s.start, s.cpuStart, s.ownStart = time.Now(), s.cpu(), cpuTime(s.pid)
}

// end ends the phase and returns what it used.
func (s *sampler) end() usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := *s.current
	s.current = nil
	u.Wall, u.CPU, u.Own = time.Since(s.start), s.cpu()-s.cpuStart, cpuTime(s.pid)-s.ownStart
	if s.samples > 0 {
		u.MeanMain = s.sumMain / s.samples
	}
	return u
}

// column is one figure of a table, and digits the digits that it has after the point.
type column struct {
	header string
	value  func(usage) float64
	digits int
}

func mebibytes(n int64) float64 { return float64(n) / mib }

func millicores(u usage) float64 {
	if u.Wall == 0 {
		return 0
	}
	return 1000 * u.CPU.Seconds() / u.Wall.Seconds()
}

// The columns of a table. The CPU is in seconds and, divided by the time of the phase, in millicores, as a request of CPU is.
var (
	wallColumn       = column{"Time (s)", func(u usage) float64 { return u.Wall.Seconds() }, 1}
	cpuColumn        = column{"CPU (s)", func(u usage) float64 { return u.CPU.Seconds() }, 2}
	ownColumn        = column{"of it the agent (s)", func(u usage) float64 { return u.Own.Seconds() }, 2}
	millicoresColumn = column{"Mean CPU (m)", millicores, 1}
	workingSetColumn = column{"Peak working set (MiB)", func(u usage) float64 { return mebibytes(u.WorkingSet) }, 1}
	anonColumn       = column{"Peak anonymous (MiB)", func(u usage) float64 { return mebibytes(u.Anon) }, 1}
	treeColumn       = column{"Peak RSS, all processes (MiB)", func(u usage) float64 { return mebibytes(u.Tree) }, 1}
	mainColumn       = column{"Peak RSS, main process (MiB)", func(u usage) float64 { return mebibytes(u.Main) }, 1}
	meanMainColumn   = column{"Mean RSS, main process (MiB)", func(u usage) float64 { return mebibytes(u.MeanMain) }, 1}
	processesColumn  = column{"Most processes", func(u usage) float64 { return float64(u.Processes) }, 0}
)

// table holds the usage of each phase in each run.
type table struct {
	title   string
	columns []column
	phases  []string
	runs    map[string][]usage
}

func newTable(title string, columns ...column) *table {
	return &table{title: title, columns: columns, runs: map[string][]usage{}}
}

func (t *table) add(phase string, u usage) {
	if !slices.Contains(t.phases, phase) {
		t.phases = append(t.phases, phase)
	}
	t.runs[phase] = append(t.runs[phase], u)
}

// median is the middle of sorted values, or the mean of the two in the middle when there is an even number of them.
func median(values []float64) float64 {
	n := len(values)
	if n%2 == 0 {
		return (values[n/2-1] + values[n/2]) / 2
	}
	return values[n/2]
}

// print writes the table in Markdown: the median of the runs of each figure, each figure on its own, and the least and the most in
// parentheses when there was more than one run. A figure that is 0 in every run was not measured in that phase, and is a dash.
func (t *table) print(w io.Writer) {
	_, _ = fmt.Fprintf(w, "\n%s\n\n| Phase | Runs |", t.title)
	for _, c := range t.columns {
		_, _ = fmt.Fprintf(w, " %s |", c.header)
	}
	_, _ = fmt.Fprintf(w, "\n| :-- | --: |%s\n", strings.Repeat(" --: |", len(t.columns)))
	for _, phase := range t.phases {
		runs := t.runs[phase]
		_, _ = fmt.Fprintf(w, "| %s | %d |", phase, len(runs))
		for _, c := range t.columns {
			values := make([]float64, 0, len(runs))
			for _, u := range runs {
				values = append(values, c.value(u))
			}
			slices.Sort(values)
			switch {
			case values[len(values)-1] == 0:
				_, _ = fmt.Fprint(w, " – |")
			case len(values) == 1:
				_, _ = fmt.Fprintf(w, " %.*f |", c.digits, values[0])
			default:
				// The median of an even number of whole figures can be a half, which is printed as such and not rounded.
				middle, digits := median(values), c.digits
				if middle != math.Trunc(middle) {
					digits = max(digits, 1)
				}
				_, _ = fmt.Fprintf(w, " %.*f (%.*f–%.*f) |", digits, middle, c.digits, values[0], c.digits, values[len(values)-1])
			}
		}
		_, _ = fmt.Fprintln(w)
	}
}
