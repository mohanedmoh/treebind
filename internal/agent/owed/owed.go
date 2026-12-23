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

// Package owed keeps, across a restart, that the hooks of AfterPull have not been told yet of what a pull or the first checkout
// brought (docs/adr/0093). It is one file in the state directory, which is there while a run is owed, and says where the run begins and
// whether it was tried. What the run is about is asked of Git at the time of the run.
//
// It is no ref. A machine that loses its power can leave the file of a ref empty, and Git then refuses to fetch and to pack until
// somebody removes it, so that what is owed to an application would stop the sync. Git never reads this file.
package owed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
)

// Name is the file of the state directory that is there while a run is owed.
const Name = "hooks-owed"

const (
	// version is the format of the file. One of another format is a run of which nothing is known.
	version = 1
	// maxFile is more than the file holds: two ids and the words around them.
	maxFile = 1 << 10
)

// objectID is the id of a commit, SHA-1 or SHA-256.
var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Run is a run that the hooks are owed.
type Run struct {
	// From is the commit that the checkout was at when the hooks were last up to date, and is empty when it had none, or when Every is
	// set and nothing says which it was.
	From string `json:"from"`
	// Every says that the files since From are not all that the run is about: every file may have changed since the application read it.
	Every bool `json:"every,omitempty"`
	// Tried is the commit that the hooks were last run for, and is empty when they were not since the run is owed. A hook that failed may
	// have made the application read the files of that commit all the same.
	Tried string `json:"tried,omitempty"`
}

// record is the file.
type record struct {
	Version int `json:"version"`
	Run
}

// Read says whether a run is owed, and which. A file that is there and cannot be understood, because it is torn or is of another release,
// is a run about every file: an application that reads its files once too often is better than one that keeps an old version.
func Read(stateDir string) (run Run, isOwed bool, err error) {
	root, err := os.OpenRoot(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, err
	}
	defer func() { _ = root.Close() }()
	info, there, err := look(root)
	if err != nil || !there {
		return Run{}, false, err
	}
	if info.Size() > maxFile {
		return Run{Every: true}, true, nil
	}
	data, err := root.ReadFile(Name)
	if err != nil {
		return Run{}, false, err
	}
	var read record
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil {
		return Run{Every: true}, true, nil
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) || read.Version != version || !isID(read.From) || !isID(read.Tried) {
		return Run{Every: true}, true, nil
	}
	return read.Run, true, nil
}

func isID(id string) bool { return id == "" || objectID.MatchString(id) }

// look says whether the file is there. What is there and is no file is not the agent's, and is an error.
func look(root *os.Root) (info fs.FileInfo, there bool, err error) {
	info, err = root.Lstat(Name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case !info.Mode().IsRegular():
		return nil, false, fmt.Errorf("%s in the state directory is not a file", Name)
	}
	return info, true, nil
}

// Set makes a run owed from the commit, or from nothing when from is empty, which is a checkout that has no commit, and says whether
// it is owed only from now on. A run that is owed already stays as it is: the hooks missed what came after its start, and not only what
// comes now. The caller holds the writer lock.
func Set(stateDir, from string) (began bool, err error) {
	_, isOwed, err := Read(stateDir)
	if err == nil && !isOwed {
		began, err = true, write(stateDir, Run{From: from})
	}
	if err != nil {
		return false, fmt.Errorf("%s cannot be kept: %w", Name, err)
	}
	return began, nil
}

// SetAll makes a run owed from nothing, for a first checkout, which writes every file. A run that is owed from a commit is one of a checkout
// that was there before and is gone, and only the commit that it was tried for still says something of what the application read. The
// caller holds the writer lock.
func SetAll(stateDir string) error {
	run, isOwed, err := Read(stateDir)
	if err == nil && (!isOwed || run.From != "") {
		run.From = ""
		err = write(stateDir, run)
	}
	if err != nil {
		return fmt.Errorf("%s cannot be kept: %w", Name, err)
	}
	return nil
}

// Try keeps that the hooks are about to be run for the commit. A run that was tried for another commit is about every file from now on: the
// application may have read the files of that commit, and what differs between them and those of now is not what differs since From. It
// is called before the first hook, so that a stop in the middle of a run does not lose it, and for an update that was cut off, whose files the
// application may have read by itself. The caller holds the writer lock.
func Try(stateDir, commit string) error {
	run, isOwed, err := Read(stateDir)
	if err == nil && isOwed && !run.Every && run.Tried != commit {
		run.Every, run.Tried = run.Tried != "", commit
		err = write(stateDir, run)
	}
	if err != nil {
		return fmt.Errorf("%s cannot be kept: %w", Name, err)
	}
	return nil
}

// Clear forgets the run, once the hooks have been told or there is nothing to tell them. The caller holds the writer lock.
func Clear(stateDir string) error {
	root, err := os.OpenRoot(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		defer func() { _ = root.Close() }()
		var there bool
		if _, there, err = look(root); err == nil && there {
			err = root.Remove(Name)
		}
	}
	if err != nil {
		return fmt.Errorf("%s cannot be removed: %w", Name, err)
	}
	return nil
}

// write puts the file in its place whole.
func write(stateDir string, run Run) error {
	data, err := json.Marshal(record{Version: version, Run: run})
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	const temporary = Name + ".new"
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	if err == nil {
		// It is for a start that is not the end of this process, as after a machine that lost its power.
		err = file.Sync()
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = root.Rename(temporary, Name)
	}
	if err != nil {
		_ = root.Remove(temporary)
	}
	return err
}
