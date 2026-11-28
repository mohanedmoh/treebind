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

package layout

import (
	"fmt"

	"github.com/mohanedmoh/treebind/internal/agent/config"
)

// TakeBackMarkerName is the directory in the state directory that says that a take-back began and has not ended, and that
// holds the copies of the files while they are made (docs/adr/0045). A take-back that finds it goes through the whole state
// directory again, whatever the modes say.
const TakeBackMarkerName = "taking-back"

// TakenBack says what a take-back did.
type TakenBack struct {
	// Group is the group that the state directory had, which is the fsGroup of the pod whose mount walked the claim.
	Group int
	// Directories and Files are how many were closed to the group, and Renewed how many of the files were copied into new
	// files, which a handle that was opened before cannot write to.
	Directories, Files, Renewed int
	// Pending is true when the state directory is closed and its files are still to be copied, which FinishTakeBack does once
	// the agent holds the writer lock.
	Pending bool
}

// String says what was done, for the message of a check.
func (t TakenBack) String() string {
	switch {
	case t.Pending && t.Directories == 0:
		return fmt.Sprintf("the agent took back %s before, which a walk for an fsGroup had opened to group %d, and copies "+
			"its files into new ones once it holds the writer lock", config.StateDirName, t.Group)
	case t.Pending:
		return fmt.Sprintf("the agent took back %s, which a walk for an fsGroup had opened to group %d: it closed %d "+
			"directories and %d files to the group again, and copies its files into new ones once it holds the writer lock",
			config.StateDirName, t.Group, t.Directories, t.Files)
	}
	return fmt.Sprintf("the agent finished taking back %s, which a walk for an fsGroup had opened to group %d: it copied "+
		"%d of its files into new ones", config.StateDirName, t.Group, t.Renewed)
}
