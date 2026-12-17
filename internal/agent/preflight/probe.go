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

import "strings"

// The probe measures what the volume does, once at each start, after the checks of the volume passed. It never refuses a volume:
// a measurement that cannot tell, for another reason than that the volume does not do the thing, is Unknown, and one that takes
// too long ends as Unknown (docs/adr/0078). What the agent does with the result is the business of what comes after it (#102).

// Answer is the answer of a measurement that a volume does a thing or does not.
type Answer string

// The answers.
const (
	// Yes means the volume does it.
	Yes Answer = "yes"
	// No means the volume says it does not do it, or does something else in its place.
	No Answer = "no"
	// Unknown means the measurement could not tell: an error that is no refusal, or a time that ran out.
	Unknown Answer = "unknown"
)

// Case is what the volume does with the case of a name.
type Case string

// The ways a volume handles case.
const (
	// CaseFolds means two names that differ only in case are one file on this volume.
	CaseFolds Case = "folds"
	// CaseKeeps means they are two files.
	CaseKeeps Case = "keeps"
	// CaseUnknown means the measurement could not tell.
	CaseUnknown Case = "unknown"
)

// Coverage says whether the events of the kernel (inotify) tell the agent of the writes of every client of the volume.
type Coverage string

// The coverages. One pod cannot measure another client's writes, so this is told from the type of the mount.
const (
	// CoverageComplete means every writer of the volume is on this node, so the events are the writes of all of them.
	CoverageComplete Coverage = "complete"
	// CoverageThisNodeOnly means another client of the volume, on another node, makes no event here.
	CoverageThisNodeOnly Coverage = "thisNodeOnly"
	// CoverageUnknown means the type of the mount is not known, which is the weaker answer: nothing is promised of it.
	CoverageUnknown Coverage = "unknown"
)

// Probe is what the agent measured of its volume.
type Probe struct {
	// Symlinks says whether the volume makes a link and gives it back as a link.
	Symlinks Answer
	// ExecutableBit says whether a mode with an execute bit sticks on a file, and one without it clears it.
	ExecutableBit Answer
	// Case says whether the volume folds the case of names.
	Case Case
	// OwnEvents says whether the volume delivers an event for a write of this agent, which says that inotify works on it.
	OwnEvents Answer
	// OtherClientsEvents says whether the events cover the writes of the other clients of the volume.
	OtherClientsEvents Coverage
}

// localTypes are the file systems of a block device or of memory of this node, which the writers of one node share.
var localTypes = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true, "f2fs": true, "jfs": true,
	"reiserfs": true, "bcachefs": true, "tmpfs": true, "ramfs": true, "overlay": true, "vfat": true, "exfat": true,
}

// networkTypes are the file systems that another node can write at the same time, and of which this node sees only
// its own writes as events.
var networkTypes = map[string]bool{
	"nfs": true, "nfs4": true, "ceph": true, "cifs": true, "smb3": true, "smbfs": true, "glusterfs": true, "lustre": true,
	"gpfs": true, "afs": true, "9p": true, "ocfs2": true, "gfs2": true, "beegfs": true, "fuse": true,
}

// coverageOf says what the events cover for a volume of this mount type, as the mount table gives it. A type that is not in
// either table, and an empty one, which the agent has when it could not read the mount table, is CoverageUnknown.
func coverageOf(fsType string) Coverage {
	switch {
	case localTypes[fsType]:
		return CoverageComplete
	case networkTypes[fsType], strings.HasPrefix(fsType, "fuse."):
		return CoverageThisNodeOnly
	}
	return CoverageUnknown
}

// unknownProbe is the probe of a volume that could not be measured: nothing is known, but what the type of the mount says.
func unknownProbe(fsType string) Probe {
	return Probe{Symlinks: Unknown, ExecutableBit: Unknown, Case: CaseUnknown, OwnEvents: Unknown, OtherClientsEvents: coverageOf(fsType)}
}
