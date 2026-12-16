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

package app

import (
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/diskspace"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// objectsEvery is how often at most the objects of the Git directory are read, which only grow, so that a minute is a measure of
// them that is not behind by anything that matters, and a repository whose pulls come every few seconds is not read at every one.
const objectsEvery = time.Minute

// lookAtRoom puts in the progress what the agent measured of the claim: the size of its file system and what is free of it at
// every call, which is every try of the pull loop and so every direction, and the objects of the Git directory at most once a
// minute (docs/adr/0074). A file system that cannot be asked, or that says no size, leaves the report without a volume, which the
// operator reads as not said. A measure of the objects that fails keeps the last value and is not tried before the minute is up.
// The progress is given a new value and the old one is never changed in place: a report that was published holds it.
func (a *agent) lookAtRoom(p *progress, gitDir string) {
	probe := a.Free
	if probe == nil {
		probe = diskspace.Of
	}
	free, err := probe(a.Config.MountPath)
	if err != nil || free.Size <= 0 {
		p.room = nil
		return
	}
	if now := a.Now(); a.objectsAt.IsZero() || now.Sub(a.objectsAt) >= objectsEvery {
		measure := a.GitDirBytes
		if measure == nil {
			measure = diskspace.ObjectBytes
		}
		if bytes, err := measure(gitDir); err == nil {
			a.objectBytes = bytes
		}
		// After a measure that failed too, so that it is not tried at every pull.
		a.objectsAt = now
	}
	p.room = &status.Volume{SizeBytes: free.Size, FreeBytes: free.Bytes, GitDirBytes: a.objectBytes}
	a.sayRoom(p.room)
}

// sayRoom says the numbers in the log when the share of the claim that is free has changed by a whole percent, and at most once a
// minute, so that a claim that is steady says it once and one that fills says it as it does, and not at every pull. It is where
// the numbers of VolumeRoomLow are for whoever has no metrics (docs/adr/0074).
func (a *agent) sayRoom(volume *status.Volume) {
	percent := volume.FreeBytes * 100 / volume.SizeBytes
	now := a.Now()
	if a.saidRoomAt.IsZero() || percent != a.saidRoomPercent && now.Sub(a.saidRoomAt) >= objectsEvery {
		a.saidRoomAt, a.saidRoomPercent = now, percent
		a.Logger.Info("claim has room", "sizeBytes", volume.SizeBytes, "freeBytes", volume.FreeBytes,
			"freePercent", percent, "gitDirBytes", volume.GitDirBytes)
	}
}
