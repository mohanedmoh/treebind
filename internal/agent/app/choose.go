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

import "github.com/mohanedmoh/treebind/internal/agent/preflight"

// choice is what the measurements of the volume change in what the agent does (docs/adr/0079). The measurements never trade
// safety for speed: an answer that is unknown is treated like the weaker one.
type choice struct {
	// foldsCase refuses a commit that has names that differ only in case, ignoreFileMode takes no executable bit from the
	// volume, and foldPatterns matches the patterns of the spec without regard to case.
	foldsCase, ignoreFileMode, foldPatterns bool
}

// choose is the choice for what was measured. With no measurement, which only a volume has whose checks could not look at
// it, nothing is chosen.
func choose(probe *preflight.Probe) choice {
	if probe == nil {
		return choice{}
	}
	return choice{
		foldsCase:      probe.Case != preflight.CaseKeeps,
		ignoreFileMode: probe.ExecutableBit != preflight.Yes,
		// A pattern is folded only where it is known that the volume folds: folding it elsewhere would change what is synced.
		foldPatterns: probe.Case == preflight.CaseFolds,
	}
}

// logChoice says what was chosen for the volume, in one line, and nothing when the agent does as it does on any volume.
func (a *agent) logChoice(volume []preflight.Result) {
	if c := choose(probeOf(volume)); c != (choice{}) {
		a.Logger.Info("volume settings", "foldsCase", c.foldsCase, "ignoreFileMode", c.ignoreFileMode, "foldPatterns", c.foldPatterns)
	}
}
