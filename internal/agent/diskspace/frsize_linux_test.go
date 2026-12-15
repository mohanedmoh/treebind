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

package diskspace

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// Linux counts the free blocks in units of the fragment size, which is not the block size on every file system.
func TestFreeBlocksAreCountedInFragmentsWhereThereAreSome(t *testing.T) {
	for name, tc := range map[string]struct {
		st   syscall.Statfs_t
		want int64
	}{
		"a fragment size that is smaller": {syscall.Statfs_t{Bavail: 10, Bsize: 4096, Frsize: 512, Files: 9, Ffree: 3}, 5120},
		"a fragment size that is larger":  {syscall.Statfs_t{Bavail: 10, Bsize: 4096, Frsize: 8192, Files: 9, Ffree: 3}, 81920},
		"a file system with none":         {syscall.Statfs_t{Bavail: 10, Bsize: 4096, Files: 9, Ffree: 3}, 40960},
	} {
		t.Run(name, func(t *testing.T) {
			got := freeOf(&tc.st)

			if got.Bytes != tc.want || got.Files != 3 || !got.CountsFiles {
				t.Errorf("freeOf = %+v, want %d bytes and 3 files", got, tc.want)
			}
		})
	}
}

// The bytes are asked for only on a file system that is known to keep a file in no less room than its size.
func TestOnlyAFileSystemThatDoesNotCompressIsAskedForBytes(t *testing.T) {
	for name, tc := range map[string]struct {
		magic int64
		want  bool
	}{
		"ext4": {0xef53, true}, "XFS": {0x58465342, true}, "tmpfs": {0x01021994, true},
		"ZFS": {0x2fc12fc1, false}, "Btrfs": {0x9123683e, false}, "NFS": {0x6969, false},
	} {
		t.Run(name, func(t *testing.T) {
			st := syscall.Statfs_t{Bavail: 10, Bsize: 4096}
			// The field is narrower on some systems, and a number of 32 bits that is too large for it is kept as a negative one.
			reflect.ValueOf(&st).Elem().FieldByName("Type").SetInt(tc.magic)

			if got := freeOf(&st); got.Uncompressed != tc.want {
				t.Errorf("Uncompressed = %t, want %t", got.Uncompressed, tc.want)
			}
		})
	}
}

// A file that has more blocks than its size, as one that space was set aside for, gives them all back when it is removed, and one
// that has another name gives nothing back.
func TestAFileTakesTheBlocksThatItHas(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "kept"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	const keepSize = 1
	if err := syscall.Fallocate(int(file.Fd()), keepSize, 0, 1<<20); err != nil {
		t.Skipf("the file system does not set room aside: %v", err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}

	if got, sole := Freed(info); info.Size() != 0 || got < 1<<20 || !sole {
		t.Errorf("Freed = %d, %t of a file of %d bytes with 1 MiB set aside", got, sole, info.Size())
	}
	if err := os.Link(file.Name(), file.Name()+".other"); err != nil {
		t.Fatal(err)
	}
	if info, err = os.Lstat(file.Name()); err != nil {
		t.Fatal(err)
	}
	if got, sole := Freed(info); got != 0 || sole {
		t.Errorf("Freed = %d, %t of a file that has another name", got, sole)
	}
	if got := Blocks(1); got != 4096 {
		t.Errorf("Blocks(1) = %d", got)
	}
}

// The size of the file system is counted in the same units as what is free, and a file system that says none has none.
func TestTheSizeOfTheFileSystemIsCountedInTheUnitOfTheFreeBlocks(t *testing.T) {
	for name, tc := range map[string]struct {
		st   syscall.Statfs_t
		want int64
	}{
		"a fragment size":         {syscall.Statfs_t{Blocks: 100, Bavail: 10, Bsize: 4096, Frsize: 512}, 51200},
		"no fragment size":        {syscall.Statfs_t{Blocks: 100, Bavail: 10, Bsize: 4096}, 409600},
		"a file system with none": {syscall.Statfs_t{Bavail: 10, Bsize: 4096}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := freeOf(&tc.st); got.Size != tc.want {
				t.Errorf("Size = %d, want %d", got.Size, tc.want)
			}
		})
	}
}

func TestTheSizeOfAFileSystemThatDoesNotFitIsTheMostThatTheCountHolds(t *testing.T) {
	st := syscall.Statfs_t{Blocks: ^uint64(0) >> 1, Bavail: 1, Bsize: 4096}
	if got := freeOf(&st); got.Size != math.MaxInt64 {
		t.Errorf("Size = %d, want the largest int64, not a negative number", got.Size)
	}
}
