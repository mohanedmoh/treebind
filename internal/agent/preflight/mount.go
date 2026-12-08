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

package preflight

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// procMountInfo is the kernel's table of the mounts that the agent's process
// sees.
const procMountInfo = "/proc/self/mountinfo"

// mountEntry is the part of a mount table line that the check uses. It leaves
// out the source of the mount, which can name a storage server, and keeps only
// whether it names a known object store.
type mountEntry struct {
	point    string
	fsType   string
	readOnly bool
	// objectStore names the program that mounts an object store through FUSE, and
	// is empty for any other mount.
	objectStore string
}

// storageDocsURL is where a user finds what storage Treebind refuses, and why.
const storageDocsURL = "https://github.com/mohanedmoh/treebind/blob/main/docs/storage-support.md"

// The FUSE programs that mount an object store, which renames a file by a copy and a delete and not atomically, as the
// mount table shows them (docs/adr/0057 cites the source of each). A FUSE mount has the type fuse, or fuse.<subtype> when
// the program gives a subtype, and its source is the fsname that the program gives, or one that it was given. Some of these
// programs give a subtype, and the others a fixed fsname and no subtype. A program that gives neither, or that is given
// other names, such as gcsfuse as the Cloud Storage FUSE CSI driver of GKE mounts it, is not known by its mount: the probe
// of the POSIX check is what is left for it.
var (
	objectStoreTypes = map[string]string{
		"fuse.s3fs":    "s3fs",
		"fuse.gcsfuse": "gcsfuse",
		"fuse.goofys":  "goofys",
		"fuse.geesefs": "geesefs",
	}
	objectStoreSources = map[string]string{
		"blobfuse2":     "blobfuse2",
		"mountpoint-s3": "Mountpoint for Amazon S3",
	}
)

// objectStoreOf names the program of a mount with this type and source when it is one of an object store, and is empty
// otherwise. The source counts only for a FUSE mount, whose source the program names.
func objectStoreOf(fsType, source string) string {
	if name, ok := objectStoreTypes[fsType]; ok {
		return name
	}
	if fsType == "fuse" || strings.HasPrefix(fsType, "fuse.") {
		return objectStoreSources[source]
	}
	return ""
}

// checkMount checks that the path is a directory on a mounted volume, by the
// mount table in the file mountInfo. A path on the container's own filesystem
// means the claim is not mounted there: whatever the agent wrote would be lost
// with the container, and the application would not see it.
func checkMount(path, mountInfo string) Result {
	info, err := os.Stat(path)
	if err != nil {
		return Result{
			Check:   CheckMount,
			Outcome: Failed,
			Reason:  ReasonMountPathInvalid,
			Message: fmt.Sprintf("the mount path cannot be used: %v. Check that the claim is mounted at this path", err),
		}
	}
	if !info.IsDir() {
		return Result{
			Check:   CheckMount,
			Outcome: Failed,
			Reason:  ReasonMountPathInvalid,
			Message: path + " is not a directory",
		}
	}

	// The mount table lists canonical, absolute paths.
	resolved, err := filepath.Abs(path)
	if err != nil {
		resolved = filepath.Clean(path)
	}
	if canonical, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = canonical
	}
	table, err := os.ReadFile(mountInfo)
	if err != nil {
		return skipped(CheckMount, fmt.Sprintf(
			"the mount table cannot be read (%v), so it is not known whether %s is a mounted volume", err, path))
	}
	entry, ok := containingMount(string(table), resolved)
	if !ok {
		return skipped(CheckMount, fmt.Sprintf("the mount table has no entry that covers %s", path))
	}
	if entry.point == "/" {
		return Result{
			Check:   CheckMount,
			Outcome: Failed,
			Reason:  ReasonNotMounted,
			Message: fmt.Sprintf("%s is on the container's own filesystem, not on a mounted volume, so what the agent "+
				"wrote there would be lost with the container and the application would not see it. "+
				"Check that the claim is mounted at this path", path),
		}
	}

	if entry.objectStore != "" {
		return Result{
			Check:   CheckMount,
			Outcome: Failed,
			Reason:  ReasonObjectStoreVolume,
			FSType:  entry.fsType,
			Message: fmt.Sprintf("%s is on a volume that %s mounts, which is an object store mounted through FUSE. It "+
				"renames a file by a copy and a delete, which another process can see halfway, and Git and the writer lock "+
				"need a rename that is atomic, so nothing is written to it. Use a claim of block storage or of a network "+
				"file system; see %s", path, entry.objectStore, storageDocsURL),
		}
	}

	mode := "read-write"
	if entry.readOnly {
		mode = "read-only"
	}
	return Result{
		Check:   CheckMount,
		Outcome: Passed,
		Message: fmt.Sprintf("%s is on the volume mounted at %s (%s, %s)", path, entry.point, entry.fsType, mode),
		FSType:  entry.fsType,
	}
}

// containingMount returns the mount that holds the path: the one with the longest
// mount point that is the path or one of its parents. When several mounts share a
// mount point, the last one in the table is the one in effect.
func containingMount(table, path string) (mountEntry, bool) {
	var best mountEntry
	found := false
	for line := range strings.SplitSeq(table, "\n") {
		entry, ok := parseMountInfoLine(line)
		if !ok || !covers(entry.point, path) {
			continue
		}
		if !found || len(entry.point) >= len(best.point) {
			best, found = entry, true
		}
	}
	return best, found
}

// covers reports whether the path is the mount point or below it. A mount at
// /work does not cover /work2.
func covers(point, path string) bool {
	return point == "/" || path == point || strings.HasPrefix(path, point+"/")
}

// parseMountInfoLine reads one line of /proc/self/mountinfo:
//
//	id parent major:minor root mount-point options [optional fields] - type source super-options
func parseMountInfoLine(line string) (mountEntry, bool) {
	fields := strings.Fields(line)
	separator := slices.Index(fields, "-")
	if separator < 6 || len(fields) < separator+2 {
		return mountEntry{}, false
	}
	// The mount can be read-only by its own options, or because its filesystem is.
	readOnly := hasOption(fields[5], "ro")
	if len(fields) > separator+3 {
		readOnly = readOnly || hasOption(fields[separator+3], "ro")
	}
	var source string
	if len(fields) > separator+2 {
		source = unescapeMountPath(fields[separator+2])
	}
	return mountEntry{
		point:       unescapeMountPath(fields[4]),
		fsType:      fields[separator+1],
		readOnly:    readOnly,
		objectStore: objectStoreOf(fields[separator+1], source),
	}, true
}

// hasOption reports whether a comma separated list of mount options holds one.
func hasOption(options, option string) bool {
	return slices.Contains(strings.Split(options, ","), option)
}

// unescapeMountPath undoes the octal escapes the kernel uses for the characters
// that would break the fields apart: a space is \040, a tab \011, a newline \012
// and a backslash \134.
func unescapeMountPath(escaped string) string {
	if !strings.Contains(escaped, `\`) {
		return escaped
	}
	var path strings.Builder
	for i := 0; i < len(escaped); i++ {
		if escaped[i] == '\\' && i+3 < len(escaped) {
			if value, err := strconv.ParseUint(escaped[i+1:i+4], 8, 8); err == nil {
				path.WriteByte(byte(value))
				i += 3
				continue
			}
		}
		path.WriteByte(escaped[i])
	}
	return path.String()
}
