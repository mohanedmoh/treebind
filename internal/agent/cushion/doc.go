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

// Package cushion keeps the kernel from killing the sync container for the memory that it holds of the files of a large
// directory (docs/adr/0106).
//
// The kernel keeps what it learns of each file that a program looks at, about 1.3 KiB for a file on ext4, and counts it for the
// container. When the container is at its memory limit, nearly every request for memory makes the kernel take that back. The one that
// ext4 makes for the next file does not (GFP_NOFS): it can only take the pages of files. When the container has none, the kernel
// kills. Git looks at every file of the directory in each scan, so a directory of 100,000 files was enough for that in 128 MiB.
//
// So the agent keeps such pages while Git runs, those of a file without content. The kernel takes them for the request of ext4, and
// the agent has them read in again, which is an ordinary request: it is the one that takes back what is held of the files.
package cushion
