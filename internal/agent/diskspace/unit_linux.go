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

import "syscall"

// unitOf is what the free blocks of a statfs are counted in. Linux counts them in fragments when the file system has a fragment
// size, which is not always its block size, and in blocks when it has none.
func unitOf(st *syscall.Statfs_t) uint64 {
	if st.Frsize > 0 {
		return uint64(st.Frsize) //nolint:gosec,unconvert // it is positive
	}
	return uint64(st.Bsize) //nolint:gosec,unconvert // a block size is not negative
}

// The magic numbers of statfs of the file systems that keep a file in no less room than its size.
const (
	ext4Magic  = 0xef53 // and ext2 and ext3
	xfsMagic   = 0x58465342
	tmpfsMagic = 0x01021994
)

// uncompressed says whether the file system keeps a file in no less room than its size. It is false for one that is not known
// not to compress.
func uncompressed(st *syscall.Statfs_t) bool {
	switch uint32(st.Type) { //nolint:gosec // a magic number of 32 bits, which some systems keep in a wider integer
	case ext4Magic, xfsMagic, tmpfsMagic:
		return true
	}
	return false
}
