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
	"io/fs"
	"os"
	"syscall"
	"testing"
)

func TestOtherClientsEventsFollowTheMountType(t *testing.T) {
	for want, types := range map[Coverage][]string{
		CoverageComplete: {"ext4", "xfs", "btrfs", "zfs", "f2fs", "tmpfs", "overlay"},
		CoverageThisNodeOnly: {
			"nfs", "nfs4", "ceph", "cifs", "smb3", "glusterfs", "lustre", "gpfs", "9p", "ocfs2", "gfs2", "fuse", "fuse.sshfs",
		},
		CoverageUnknown: {"", "somefs", "fuseblk"},
	} {
		for _, fsType := range types {
			if got := coverageOf(fsType); got != want {
				t.Errorf("coverageOf(%q) = %q, want %q", fsType, got, want)
			}
		}
	}
}

func TestUnknownProbeKeepsWhatTheMountTypeSays(t *testing.T) {
	got := unknownProbe("nfs4")

	want := Probe{
		Symlinks: Unknown, ExecutableBit: Unknown, Case: CaseUnknown, OwnEvents: Unknown, OtherClientsEvents: CoverageThisNodeOnly,
	}
	if got != want {
		t.Errorf("unknownProbe(nfs4) = %+v, want %+v", got, want)
	}
}

// openProbe is an empty directory of a real file system, opened as the directory of a probe is.
func openProbe(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestMeasureSymlinks(t *testing.T) {
	for name, test := range map[string]struct {
		symlink func(dir *os.Root, target, name string) error
		want    Answer
	}{
		"a volume that makes links": {nil, Yes},
		"a volume that does not permit a link": {
			func(*os.Root, string, string) error { return syscall.EPERM }, No,
		},
		"a volume that does not support a link": {
			func(*os.Root, string, string) error { return syscall.EOPNOTSUPP }, No,
		},
		"an I/O error is no answer": {
			func(*os.Root, string, string) error { return syscall.EIO }, Unknown,
		},
		"a volume that makes a file in the place of a link": {
			func(dir *os.Root, target, name string) error { return dir.WriteFile(name, []byte(target), 0o600) }, No,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.symlink != nil {
				replaceProbe(t, &symlinkIn, test.symlink)
			}
			if got := measureSymlinks(openProbe(t)); got != test.want {
				t.Errorf("measureSymlinks = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMeasureExecutableBit(t *testing.T) {
	setAlways := func(dir *os.Root, name string, _ fs.FileMode) error { return dir.Chmod(name, 0o755) }
	for name, test := range map[string]struct {
		chmod func(dir *os.Root, name string, mode fs.FileMode) error
		want  Answer
	}{
		"a volume that keeps the bit": {nil, Yes},
		"a volume that ignores a chmod": {
			func(*os.Root, string, fs.FileMode) error { return nil }, No,
		},
		"a volume that does not permit a chmod": {
			func(*os.Root, string, fs.FileMode) error { return syscall.EPERM }, No,
		},
		"a volume whose bit cannot be cleared": {setAlways, No},
		"an I/O error is no answer": {
			func(*os.Root, string, fs.FileMode) error { return syscall.EIO }, Unknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.chmod != nil {
				replaceProbe(t, &chmodIn, test.chmod)
			}
			if got := measureExecutableBit(openProbe(t)); got != test.want {
				t.Errorf("measureExecutableBit = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMeasureCase(t *testing.T) {
	for name, test := range map[string]struct {
		lookup func(dir *os.Root, name string) (fs.FileInfo, error)
		want   Case
	}{
		"a volume that keeps case": {nil, CaseKeeps},
		"a volume that finds the name in the other case": {
			func(dir *os.Root, _ string) (fs.FileInfo, error) { return dir.Lstat("Probe-Case") }, CaseFolds,
		},
		"an I/O error is no answer": {
			func(*os.Root, string) (fs.FileInfo, error) { return nil, syscall.EIO }, CaseUnknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if test.lookup != nil {
				replaceProbe(t, &lookupIn, test.lookup)
			}
			if got := measureCase(openProbe(t)); got != test.want {
				t.Errorf("measureCase = %q, want %q", got, test.want)
			}
		})
	}
}
