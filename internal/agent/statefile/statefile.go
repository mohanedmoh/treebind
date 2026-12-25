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

// Package statefile reads and writes the small files that the agent keeps in the state directory of a volume to remember something
// across a restart. The caller holds the writer lock for a write.
package statefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// MaxSize is more than any such file holds: a few ids and the words around them.
const MaxSize = 1 << 10

// Read returns what the file of the name holds, and whether there is one. A file that is larger than the agent writes is there and
// holds nothing that is understood. What is there and is no file is not the agent's, and is an error.
func Read(stateDir, name string) (data []byte, there bool, err error) {
	root, err := os.OpenRoot(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = root.Close() }()
	info, there, err := look(root, name)
	if err != nil || !there || info.Size() > MaxSize {
		return nil, there, err
	}
	data, err = root.ReadFile(name)
	return data, err == nil, err
}

// look says whether the file is there.
func look(root *os.Root, name string) (info fs.FileInfo, there bool, err error) {
	info, err = root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case !info.Mode().IsRegular():
		return nil, false, fmt.Errorf("%s in the state directory is not a file", name)
	}
	return info, true, nil
}

// Remove removes the file, if there is one.
func Remove(stateDir, name string) error {
	root, err := os.OpenRoot(stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, there, err := look(root, name); err != nil || !there {
		return err
	}
	return root.Remove(name)
}

// Write puts the file in its place whole.
func Write(stateDir, name string, data []byte) error {
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	temporary := name + ".new"
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		// It is for a start that is not the end of this process, as after a machine that lost its power.
		err = file.Sync()
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = root.Rename(temporary, name)
	}
	if err != nil {
		_ = root.Remove(temporary)
	}
	return err
}
