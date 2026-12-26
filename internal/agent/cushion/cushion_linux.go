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
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/treebind/treebind/internal/agent/git"
)

const (
	// part is the part of the memory limit that the container holds when the cushion begins, and the part that the cushion is, of
	// largest at most. A limit of the pod can be reached before that of the container: what the kernel held of the files for a
	// container that ended stays counted for its pod, 65 MiB of 128 were seen, so half of the limit would be a late begin.
	part    = 4
	largest = 16 << 20
	// most is how much is read in at once at most, and around how far from a page that is read in the kernel maps others.
	most   = 256 << 10
	around = 64 << 10
	// interval is the time between two looks at which pages the kernel has taken.
	interval = 5 * time.Millisecond
)

// adviceRead has the kernel read pages in as if a program had read the mapping (Linux 5.14). A test replaces it.
var adviceRead = unix.MADV_POPULATE_READ

// usageFiles say how much memory the container holds, relative to the directory of its cgroup: that of cgroup v2, and that of v1.
var usageFiles = []string{"memory.current", "memory/memory.usage_in_bytes"}

// typeOf is the magic number of the file system that the directory is on, or zero when it does not say. A test replaces it.
var typeOf = func(dir string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Type) //nolint:unconvert // it has another width on other processors
}

// Cushion is the pages. Its methods may be called on nil, which is none.
type Cushion struct {
	limit int64
	// dir is the directory whose volume the file is on.
	dir string
	// usage is the file that says how much memory the container holds.
	usage *os.File
	// file has no name and no content, and pages is a mapping of it. file is nil until it can be made.
	file  *os.File
	pages []byte
	// in, buf and text are what a look works with, which takes no memory: garbage of 200 looks in a second would have the agent
	// collect it all the time.
	in, buf []byte
	text    [32]byte

	mu    sync.Mutex
	users int
	stop  func()
}

// New makes the cushion for a Git that looks at the files of the volume that dir is on, in the container whose cgroup is mounted
// at cgroup. It returns nil when none is needed: the container has no memory limit, or the volume is not one of ext4.
func New(dir, cgroup string) *Cushion {
	limit := git.MemoryLimit(cgroup)
	if limit == 0 || typeOf(dir) != unix.EXT4_SUPER_MAGIC {
		return nil
	}
	c := &Cushion{limit: limit, dir: dir}
	for _, name := range usageFiles {
		if usage, err := os.Open(filepath.Join(cgroup, name)); err == nil {
			c.usage = usage
			break
		}
	}
	return c
}

// make makes the file and maps it. A volume that has no file left for it gets none, and is asked again at the next step.
func (c *Cushion) make() {
	fd, err := unix.Open(c.dir, unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return
	}
	file, size := os.NewFile(uintptr(fd), "cushion"), sizeFor(c.limit)
	if err := file.Truncate(int64(size)); err == nil {
		c.pages, err = unix.Mmap(fd, 0, size, unix.PROT_READ, unix.MAP_SHARED)
		if err == nil {
			// The kernel reads no other pages in than the ones that are asked for.
			_ = unix.Madvise(c.pages, unix.MADV_RANDOM)
			c.file, c.in, c.buf = file, make([]byte, size/os.Getpagesize()), make([]byte, most)
			return
		}
	}
	_ = file.Close()
}

// sizeFor is the size of the cushion for a memory limit, in whole pages.
func sizeFor(limit int64) int {
	size := os.Getpagesize()
	return int(min(limit/part, largest)) / size * size
}

// Begin keeps the pages in memory until the function that it returns is called, when the container holds more than a quarter of its
// limit. It is for the time that a step looks at the files. Of two that overlap the pages stay until both have ended.
func (c *Cushion) Begin() (end func()) {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		if c.make(); c.file == nil {
			return func() {}
		}
	}
	if c.users++; c.users == 1 {
		ended, done := make(chan struct{}), make(chan struct{})
		c.stop = func() { close(ended); <-done }
		go func() {
			defer close(done)
			c.keep(ended)
		}()
	}
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.users--; c.users == 0 {
			c.stop()
		}
	})
}

// keep looks at the pages until ended is closed.
func (c *Cushion) keep(ended <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		c.look()
		select {
		case <-ended:
			return
		case <-ticker.C:
		}
	}
}

// look reads in what the kernel has taken of the pages, when the container holds more than its part of the limit.
func (c *Cushion) look() {
	if c.held() > c.limit/part {
		c.fill()
	}
}

// held is how much memory the container holds, or zero when the kernel does not say.
func (c *Cushion) held() (held int64) {
	n, _ := c.usage.ReadAt(c.text[:], 0)
	for _, digit := range c.text[:n] {
		if digit < '0' || digit > '9' {
			break
		}
		held = 10*held + int64(digit-'0')
	}
	return held
}

// fill reads in the pages that are gone. What cannot be read in stays out, as it was.
func (c *Cushion) fill() { c.each(c.read) }

// each calls do for the pages that are gone, n of them that are side by side.
func (c *Cushion) each(do func(page, n int)) {
	if !c.resident(c.in) {
		return
	}
	for page := 0; page < len(c.in); page++ {
		n := 0
		for n < most/os.Getpagesize() && page+n < len(c.in) && c.in[page+n]&1 == 0 {
			n++
		}
		if n > 0 {
			do(page, n)
			page += n - 1
		}
	}
}

// read reads n pages in, by faults on the mapping. The kernel takes back what it holds of files for the request of a fault, and not for
// every request of a read, which is what a kernel gets that does not know the advice.
func (c *Cushion) read(page, n int) {
	from, to := page*os.Getpagesize(), (page+n)*os.Getpagesize()
	if unix.Madvise(c.pages[from:to], adviceRead) != nil {
		_, _ = c.file.ReadAt(c.buf[:to-from], int64(from))
	}
	// What is used or mapped is what the kernel takes last, and the cushion is what it is to take first.
	mapped := c.pages[max(from-around, 0):min(to+around, len(c.pages))]
	_ = unix.Madvise(mapped, unix.MADV_COLD)
	_ = unix.Madvise(mapped, unix.MADV_DONTNEED)
}

// resident writes for each page whether it is in memory, in the lowest bit, and returns false when the kernel does not say.
func (c *Cushion) resident(in []byte) bool {
	_, _, errno := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&c.pages[0])), uintptr(len(c.pages)), uintptr(unsafe.Pointer(&in[0])))
	return errno == 0
}
