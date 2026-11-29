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
