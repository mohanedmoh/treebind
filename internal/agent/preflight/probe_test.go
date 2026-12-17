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

import "testing"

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
