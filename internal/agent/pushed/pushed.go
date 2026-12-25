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

// Package pushed keeps which commits the agent gave to the branch of its own that a pull request is made of (docs/adr/0107). A person
// who merges the pull request merges one of them, and a pull has to know what they brought as the agent's own work.
//
// It is one file in the state directory, and it is written before the push: a push that the repository took, and whose answer was lost, or
// that the end of the agent followed, is one that a person can merge as well. It is no ref, for the reason that package owed is none: Git
// refuses to fetch while a ref is torn, and this is only something to know.
package pushed

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/treebind/treebind/internal/agent/statefile"
)

// Name is the file of the state directory.
const Name = "own-branch"

// version is the format of the file. One of another format says nothing.
const version = 1

// objectID is the id of a commit, SHA-1 or SHA-256.
var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Commits are the commits that the own branch is at, as far as the agent knows.
type Commits struct {
	// Last is the commit of the last push, which the repository took if the agent knows no better. It is empty when nothing is known.
	Last string `json:"last,omitempty"`
	// Before is what the branch was at before the last push. A person can have merged that one while the push was on its way, so it is
	// kept until a pull has looked at the followed branch after a push that worked.
	Before string `json:"before,omitempty"`
}

// record is the file. The branch is in it because one that the spec names anew has none of these commits.
type record struct {
	Version int    `json:"version"`
	Branch  string `json:"branch"`
	Commits
}

// Read returns the commits of the branch, and none when the file is not there, is of another branch, or cannot be understood.
func Read(stateDir, branch string) (Commits, error) {
	data, there, err := statefile.Read(stateDir, Name)
	if err != nil || !there {
		return Commits{}, err
	}
	var read record
	if json.Unmarshal(data, &read) != nil || read.Version != version || read.Branch != branch || !isID(read.Last) || !isID(read.Before) {
		return Commits{}, nil
	}
	return read.Commits, nil
}

func isID(id string) bool { return id == "" || objectID.MatchString(id) }

// Write keeps the commits of the branch. The caller holds the writer lock.
func Write(stateDir, branch string, commits Commits) error {
	data, err := json.Marshal(record{Version: version, Branch: branch, Commits: commits})
	if err == nil {
		err = statefile.Write(stateDir, Name, append(data, '\n'))
	}
	if err != nil {
		return fmt.Errorf("%s cannot be kept: %w", Name, err)
	}
	return nil
}
