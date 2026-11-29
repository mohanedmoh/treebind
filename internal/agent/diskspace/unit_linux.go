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
