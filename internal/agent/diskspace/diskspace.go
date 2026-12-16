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

// Package diskspace says whether the volume has the room for what the agent is about to write, so that a step that would
// fill it is not begun and the Treebind says why (docs/adr/0051). A fetch, an update or a commit that is cut off by a full
// volume leaves a half-written checkout, which is what the check before it is there against (R-30).
package diskspace

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"syscall"
)

const (
	// ReasonInsufficientSpace is the reason of a step that was not run, or that the volume refused, because it has too little
	// room: bytes, files or quota. It is API in the sense of docs/adr/0004.
	ReasonInsufficientSpace = "InsufficientSpace"

	// Reserve is the room that stays free on the volume beside what a step writes. It is for what a step writes that cannot be
	// counted beforehand: what a fetch brings, the index, which is written beside the one it replaces, trees, commits, refs and
	// reflogs, the journal and the slots of the writer lock.
	Reserve = 4 << 20

	// ReserveFiles is how many more files the volume has to be able to hold beside what a step writes. A fetch of fewer than
	// 100 objects leaves each in a file of its own, in a directory that may be new.
	ReserveFiles = 256

	// NothingWritten says that a step was refused before it wrote anything, which is not true of a step that comes after a fetch.
	NothingWritten = ". Nothing was written"

	// Remedy ends the message of a step that was not run for want of room.
	Remedy = ". Make the claim larger or free room on it, and the step is tried again by itself"

	// block is what the smallest file takes on a volume.
	block = 4096
)

// Blocks is what a file of the size takes on a volume, in whole blocks of 4 KiB.
func Blocks(size int64) int64 {
	if size > math.MaxInt64-block {
		return size
	}
	return (size + block - 1) / block * block
}

// Freed is the room that the removal of a file gives back: the blocks that the system says it has, and at least the whole blocks
// of 4 KiB of its size, which is what a file that is replaced by one of its size or smaller gives back for it. sole is false for a
// file that has another name, which keeps its blocks, and the room is then nothing.
func Freed(info fs.FileInfo) (room int64, sole bool) {
	room = Blocks(info.Size())
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return room, true
	}
	if uint64(st.Nlink) > 1 { //nolint:unconvert // narrower on some systems
		return 0, false
	}
	if st.Blocks > 0 {
		room = max(room, product(uint64(st.Blocks), 512)) //nolint:gosec // it is positive
	}
	return room, true
}

// Free is what the file system of a directory has free for a user who is not root.
type Free struct {
	// Bytes is the room, and Files how many more files can be made.
	Bytes, Files int64
	// Size is the size of the file system in bytes, in the unit that Bytes is counted in, and is zero for a file system that does
	// not say it (docs/adr/0074).
	Size int64
	// CountsFiles is false for a file system that does not say how many files it holds, as some network file systems do not,
	// and Files then says nothing.
	CountsFiles bool
	// Uncompressed is true for a file system that keeps a file in no less room than its size: ext4, XFS and tmpfs. Another may keep
	// it in less, as ZFS and Btrfs do when they compress, and a network file system does not say what its server does, so the bytes
	// that a step writes there are not asked for, and the reserve is (docs/adr/0051).
	Uncompressed bool
}

// Probe says what the volume of a directory has free. Of is the one of the agent, and a test has its own.
type Probe func(dir string) (Free, error)

// Need is what a step writes, as far as it can be counted beforehand.
type Need struct {
	Bytes, Files int64
}

// Shortfall is a volume that has less free than a step needs.
type Shortfall struct {
	// Free is what the volume has, and Need what the step writes and the reserve.
	Free Free
	Need Need
}

// Error says what is free and what is needed, of whichever of the two is short.
func (s *Shortfall) Error() string {
	if s.Free.Bytes < s.Need.Bytes {
		// What is free is rounded down and what is needed up, so that the two never read as the same.
		return fmt.Sprintf("the volume has %.1f MiB free, and %.1f MiB are needed, of which %.1f MiB stay free",
			math.Floor(tenths(s.Free.Bytes))/10, math.Ceil(tenths(s.Need.Bytes))/10, math.Floor(tenths(Reserve))/10)
	}
	return fmt.Sprintf("the volume can hold %d more files, and room for %d is needed", s.Free.Files, s.Need.Files)
}

// tenths is a size in tenths of a MiB.
func tenths(n int64) float64 { return float64(n) * 10 / (1 << 20) }

// Check returns a *Shortfall when the volume of dir has less free than the step writes and the reserve, and nil otherwise. A
// nil probe is Of. A volume that cannot be asked is not refused: the step runs, and says what the volume refuses.
func Check(probe Probe, dir string, writes Need) error {
	room, ok := RoomOf(probe, dir)
	if !ok || room.Fits(writes) {
		return nil
	}
	return room.Shortfall(writes)
}

// Room is what a step may write on a volume beside the reserve.
type Room struct {
	// Free is what the volume has.
	Free Free
	// Bytes and Files are the most that a step may write, and are below zero when the volume has less than the reserve. Files is
	// as large as can be for a file system that does not count them.
	Bytes, Files int64
}

// RoomOf is the room that the volume of dir has, and false when it cannot be asked, as for Check. A nil probe is Of.
func RoomOf(probe Probe, dir string) (Room, bool) {
	if probe == nil {
		probe = Of
	}
	free, err := probe(dir)
	if err != nil {
		return Room{}, false
	}
	room := Room{Free: free, Bytes: free.Bytes - Reserve, Files: math.MaxInt64}
	if free.CountsFiles {
		room.Files = free.Files - ReserveFiles
	}
	return room, true
}

// Fits says whether a step that writes this much leaves the reserve free. The bytes count only on a file system that does not
// compress: on another, a step that fits would be refused for the size of its files.
func (r Room) Fits(writes Need) bool { return r.counted(writes) <= r.Bytes && writes.Files <= r.Files }

// Shortfall is the error of a step that writes this much and does not fit.
func (r Room) Shortfall(writes Need) *Shortfall {
	return &Shortfall{Free: r.Free, Need: Need{Bytes: sum(r.counted(writes), Reserve), Files: sum(writes.Files, ReserveFiles)}}
}

// counted is the bytes of what a step writes that the volume is asked for.
func (r Room) counted(writes Need) int64 {
	if !r.Free.Uncompressed {
		return 0
	}
	return max(writes.Bytes, 0)
}

// sum adds two counts that are not negative, and stops at the largest.
func sum(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// Of is what statfs says of the volume of a directory.
func Of(dir string) (Free, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return Free{}, fmt.Errorf("the free room of the volume of %s cannot be read: %w", dir, err)
	}
	return freeOf(&st), nil
}

// freeOf is what a statfs says is free. The fields are narrower or signed integers on some systems, so they are converted.
func freeOf(st *syscall.Statfs_t) Free {
	return Free{
		Bytes:        product(uint64(st.Bavail), unitOf(st)), //nolint:unconvert // Bavail is narrower or signed on some systems
		Size:         product(uint64(st.Blocks), unitOf(st)), //nolint:unconvert // see above
		Files:        product(uint64(st.Ffree), 1),           //nolint:unconvert // see above
		CountsFiles:  st.Files > 0,
		Uncompressed: uncompressed(st),
	}
}

// product multiplies two counts of the file system, and stops at the largest int64: a network file system can report a
// size that does not fit in one, which must not turn into a negative one.
func product(a, b uint64) int64 {
	if b != 0 && a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return int64(a * b) //nolint:gosec // it fits, checked above
}

// Exhausted reports whether err says that the volume has no room: it is full, or over its quota. A read-only volume is not
// one, since no room that is made puts it right.
func Exhausted(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}
