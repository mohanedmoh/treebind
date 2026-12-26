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

package cushion

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const testLimit = 4 << 20

// world is a container with a limit of 4 MiB and a volume, which is a directory of the test on a disk.
type world struct {
	t           *testing.T
	dir, cgroup string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), cgroup: t.TempDir()}
	w.limit(strconv.Itoa(testLimit))
	w.holds(0)
	return w
}

func (w *world) put(name, value string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.cgroup, name), []byte(value+"\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) limit(value string) { w.t.Helper(); w.put("memory.max", value) }
func (w *world) holds(bytes int)    { w.t.Helper(); w.put("memory.current", strconv.Itoa(bytes)) }

// on makes the volume one of the type for the test.
func (w *world) on(magic int64) {
	was := typeOf
	typeOf = func(string) int64 { return magic }
	w.t.Cleanup(func() { typeOf = was })
}

// cushion is a Cushion on the volume, which is of ext4.
func (w *world) cushion() *Cushion {
	w.t.Helper()
	if typeOf(w.dir) == unix.TMPFS_MAGIC {
		w.t.Skip("the directory of the test is in memory, where the pages of a file cannot be dropped")
	}
	w.on(unix.EXT4_SUPER_MAGIC)
	c := New(w.dir, w.cgroup)
	if c == nil {
		w.t.Fatal("New = nil, want a cushion on ext4 in a container with a limit")
	}
	if c.make(); c.file == nil {
		w.t.Fatal("the cushion has no file")
	}
	w.t.Cleanup(func() { _, _ = unix.Munmap(c.pages), c.file.Close() })
	return c
}

// there is how many of its bytes are in memory.
func (c *Cushion) there(t *testing.T) int {
	t.Helper()
	bytes, in := 0, make([]byte, len(c.in))
	if !c.resident(in) {
		t.Fatal("the kernel does not say which pages are in memory")
	}
	for _, page := range in {
		if page&1 != 0 {
			bytes += os.Getpagesize()
		}
	}
	return bytes
}

// taken drops the pages, as the kernel does for a request that finds no others.
func (c *Cushion) taken(t *testing.T) { t.Helper(); c.takenAt(t, 0, len(c.in)) }

// takenAt drops n of them.
func (c *Cushion) takenAt(t *testing.T, page, n int) {
	t.Helper()
	size := int64(os.Getpagesize())
	if err := unix.Fadvise(int(c.file.Fd()), int64(page)*size, int64(n)*size, unix.FADV_DONTNEED); err != nil {
		t.Fatal(err)
	}
}

// within waits for at most a second until it is so.
func within(t *testing.T, what string, so func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if so() {
			return
		}
	}
	t.Errorf("%s: not within a second", what)
}

func TestOnlyExt4InAContainerWithALimitNeedsACushion(t *testing.T) {
	for name, c := range map[string]struct {
		magic int64
		limit string
		want  bool
	}{
		"ext4 and a limit":           {unix.EXT4_SUPER_MAGIC, "134217728", true},
		"ext4 without a limit":       {unix.EXT4_SUPER_MAGIC, "max", false},
		"xfs":                        {unix.XFS_SUPER_MAGIC, "134217728", false},
		"nfs":                        {unix.NFS_SUPER_MAGIC, "134217728", false},
		"a volume that does not say": {0, "134217728", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.on(c.magic)
			w.limit(c.limit)
			if got := New(w.dir, w.cgroup) != nil; got != c.want {
				t.Errorf("a cushion: %t, want %t", got, c.want)
			}
		})
	}
}

func TestTheCushionIsAQuarterOfTheLimitAnd16MiBAtMost(t *testing.T) {
	for limit, want := range map[int]int{4 << 20: 1 << 20, 50 << 20: 50 << 18, 64 << 20: 16 << 20, 1 << 30: 16 << 20, 5<<20 + 4097: 5 << 18} {
		if got := sizeFor(int64(limit)); got != want {
			t.Errorf("for a limit of %d bytes the cushion has %d, want %d", limit, got, want)
		}
	}
}

func TestTheVolumeShowsNoFileOfTheCushion(t *testing.T) {
	w := newWorld(t)
	w.cushion()
	if entries, err := os.ReadDir(w.dir); err != nil || len(entries) != 0 {
		t.Errorf("the directory holds %v, %v, want nothing", entries, err)
	}
}

func TestPagesThatTheKernelTakesAreReadInAgainWhileACommandRuns(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	w.holds(testLimit/4 + 1)
	if got := c.there(t); got != 0 {
		t.Errorf("%d bytes are in memory with no command, want none", got)
	}

	end := c.Begin()
	for range 3 {
		within(t, "the whole cushion is in memory", func() bool { return c.there(t) == sizeFor(testLimit) })
		c.taken(t)
	}
	end()

	c.taken(t)
	time.Sleep(20 * interval)
	if got := c.there(t); got != 0 {
		t.Errorf("%d bytes are in memory after the end, want what was taken left to the kernel", got)
	}
}

func TestNothingIsReadInWhileTheContainerHoldsLessThanAQuarterOfItsLimit(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	w.holds(testLimit / 4)
	end := c.Begin()
	defer end()
	time.Sleep(20 * interval)
	if got := c.there(t); got != 0 {
		t.Errorf("%d bytes are in memory, want none", got)
	}

	w.holds(testLimit/4 + 1)
	within(t, "the cushion is in memory when the container holds more", func() bool { return c.there(t) == sizeFor(testLimit) })
}

func TestOnlyThePagesThatAreGoneAreReadIn(t *testing.T) {
	for name, populate := range map[string]int{"by faults": adviceRead, "by a read, on a kernel that does not know the advice": 1 << 20} {
		t.Run(name, func(t *testing.T) {
			was := adviceRead
			adviceRead = populate
			t.Cleanup(func() { adviceRead = was })
			w := newWorld(t)
			c := w.cushion()
			c.fill()
			if got := c.there(t); got != sizeFor(testLimit) {
				t.Fatalf("%d bytes are in memory after the first fill, want all of them, %d", got, sizeFor(testLimit))
			}

			// One by itself, more side by side than are read in at once, and the last. A kernel that holds some pages as one drops
			// them together or not at all, so what is gone is what it says.
			side := most / os.Getpagesize()
			for page, n := range map[int]int{1: 1, 7: side + 3, len(c.in) - 1: 1} {
				c.takenAt(t, page, n)
			}
			in := make([]byte, len(c.in))
			if !c.resident(in) {
				t.Fatal("the kernel does not say which pages are in memory")
			}
			var want, gone [][2]int
			for page := range in {
				last := len(want) - 1
				switch {
				case in[page]&1 != 0:
				case last >= 0 && want[last][0]+want[last][1] == page && want[last][1] < side:
					want[last][1]++
				default:
					want = append(want, [2]int{page, 1})
				}
			}
			c.each(func(page, n int) { gone = append(gone, [2]int{page, n}) })
			if len(want) == 0 || !slices.Equal(gone, want) {
				t.Errorf("read in are, with their numbers, %v, want %v", gone, want)
			}
			c.fill()
			if got := c.there(t); got != sizeFor(testLimit) {
				t.Errorf("%d bytes are in memory, want all of them, %d", got, sizeFor(testLimit))
			}
			c.each(func(page, n int) { t.Errorf("%d pages at %d are read in, want none, for none is gone", n, page) })

			if populate != 1<<20 && unix.Madvise(c.pages[:os.Getpagesize()], populate) == nil {
				// Nothing is read from the file where the kernel knows the advice: a read is not the request that this is for.
				c.taken(t)
				was := c.file
				c.file, _ = os.Open(os.DevNull)
				c.fill()
				_ = c.file.Close()
				c.file = was
				if got := c.there(t); got != sizeFor(testLimit) {
					t.Errorf("%d bytes came in by faults alone, want all of them, %d", got, sizeFor(testLimit))
				}
			}
		})
	}
}

// The kernel is slower to take a page that a program has mapped, and with a page that is read in it maps the ones around it too.
func TestNoPageOfTheCushionStaysMapped(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	c.fill()
	mapped(t, c, "the first fill")
	for _, page := range []int{0, 7, len(c.in) / 2, len(c.in) - 1} {
		c.takenAt(t, page, 1)
	}
	c.fill()
	mapped(t, c, "a fill of single pages")
	if got := c.there(t); got != sizeFor(testLimit) {
		t.Errorf("%d bytes are in memory, want all of them, %d", got, sizeFor(testLimit))
	}
}

// mapped fails the test when a page of the cushion is mapped.
func mapped(t *testing.T, c *Cushion, after string) {
	t.Helper()
	maps, err := os.ReadFile("/proc/self/smaps")
	if err != nil {
		t.Skipf("the kernel does not say what is mapped: %v", err)
	}
	_, mapping, found := strings.Cut(string(maps), fmt.Sprintf("\n%x-", uintptr(unsafe.Pointer(&c.pages[0]))))
	if !found {
		t.Fatal("the mapping of the cushion is not one of the process")
	}
	_, rss, _ := strings.Cut(mapping, "\nRss:")
	rss, _, _ = strings.Cut(rss, "\n")
	if got := strings.TrimSpace(rss); got != "0 kB" {
		t.Errorf("after %s %s of the cushion are mapped, want none", after, got)
	}
}

// Each look is one of 200 in a second, and garbage of them would have the agent collect it all the time.
func TestALookTakesNoMemory(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	w.holds(testLimit)
	c.fill()
	if got := testing.AllocsPerRun(100, c.look); got != 0 {
		t.Errorf("a look makes %v allocations, want none", got)
	}
}

func TestACushionIsKeptOnCgroupV1Too(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"memory.max", "memory.current"} {
		if err := os.Remove(filepath.Join(w.cgroup, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(w.cgroup, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.put("memory/memory.limit_in_bytes", strconv.Itoa(testLimit))
	w.put("memory/memory.usage_in_bytes", strconv.Itoa(testLimit))

	c := w.cushion()
	c.look()
	if got := c.there(t); got != sizeFor(testLimit) {
		t.Errorf("%d bytes are in memory, want all of them, %d", got, sizeFor(testLimit))
	}
}

func TestTheCushionReadsWhatTheContainerHolds(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	for text, want := range map[string]int64{"0": 0, "134217728": 134217728, "9000000000": 9000000000, "": 0, "nonsense": 0} {
		w.put("memory.current", text)
		if got := c.held(); got != want {
			t.Errorf("with %q the container holds %d, want %d", text, got, want)
		}
	}
}

func TestTheCushionStaysUntilTheLastOfTheCommandsHasEnded(t *testing.T) {
	w := newWorld(t)
	c := w.cushion()
	w.holds(testLimit)
	step := c.Begin()
	command := c.Begin()
	command()
	command() // which ends nothing more
	c.taken(t)
	within(t, "the step still has its cushion", func() bool { return c.there(t) == sizeFor(testLimit) })
	step()
	c.taken(t)
	time.Sleep(20 * interval)
	if got := c.there(t); got != 0 {
		t.Errorf("%d bytes are in memory after the end of both, want none", got)
	}

	// Commands that come one after the other, of which the race detector would see two that work at once.
	for range 100 {
		c.Begin()()
	}
	again := c.Begin()
	c.taken(t)
	within(t, "the next command has it too", func() bool { return c.there(t) == sizeFor(testLimit) })
	again()
}

func TestWithoutAFileOrANeedACommandRunsAsItIs(t *testing.T) {
	var none *Cushion
	none.Begin()()

	// A volume that has no file left makes none for the cushion, until it has one.
	w := newWorld(t)
	w.on(unix.EXT4_SUPER_MAGIC)
	later := filepath.Join(w.dir, "later")
	c := New(later, w.cgroup)
	if c == nil {
		t.Fatal("New = nil, want the caller told that the volume needs one")
	}
	w.holds(testLimit)
	c.Begin()()
	if err := os.Mkdir(later, 0o700); err != nil {
		t.Fatal(err)
	}
	end := c.Begin()
	defer end()
	if c.file == nil {
		t.Fatal("the volume has a file again, and the next step has no cushion")
	}
	t.Cleanup(func() { _, _ = unix.Munmap(c.pages), c.file.Close() })
	within(t, "the next step has its cushion", func() bool { return c.there(t) == sizeFor(testLimit) })
}
