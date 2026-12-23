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

package bridge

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

const (
	// ledgerName is the file of the state directory that holds the ledger.
	ledgerName = "ledger.json"
	// ledgerVersion is the format of the file. One of another format is not understood, and counts as lost, so a release that raises it
	// has to read the one before as well.
	ledgerVersion = 1
	// maxLedger is the largest ledger, 64 MiB, which is more than that of a hundred thousand objects. A larger one is neither read nor written.
	maxLedger = 64 << 20
)

// hashForm is what HashOf gives. A ledger with anything else in it was not written by a bridge.
var hashForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ledgerFile struct {
	Version int    `json:"version"`
	Objects Ledger `json:"objects"`
}

// valid says whether a bridge can have written the entry. Both sides had the object, or neither, but for a removal in the application that is
// not finished.
func (e Entry) valid() bool {
	hashes := []Hash{e.App, e.File}
	for _, w := range []*Write{e.Wrote, e.Gave} {
		if w != nil {
			hashes = append(hashes, w.To)
		}
	}
	for _, h := range hashes {
		if h != "" && !hashForm.MatchString(string(h)) {
			return false
		}
	}
	return (e.App == "") == (e.File == "") || (e.File == "" && e.Left != "")
}

// readLedger gives the ledger, which is nil when there is none, and says whether there was one that is lost. One that is torn, as after a machine
// that lost its power, is as good as none: Plan cannot tell then which side is newer, and says so unless a person chose who wins. One that is
// there and cannot be read is an error, because it is there again when the volume is.
func (b *Bridge) readLedger() (ledger Ledger, lost bool, err error) {
	if b.unsaved != nil {
		return b.unsaved, false, nil
	}
	info, err := b.state.Lstat(ledgerName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("the ledger cannot be read: %w", err)
	case !info.Mode().IsRegular():
		return nil, false, fmt.Errorf("the ledger cannot be read: %s is not a file", ledgerName)
	case info.Size() > maxLedger:
		return Ledger{}, true, nil
	}
	data, err := b.state.ReadFile(ledgerName)
	if err != nil {
		return nil, false, fmt.Errorf("the ledger cannot be read: %w", err)
	}
	if ledger = parseLedger(data); ledger == nil {
		return Ledger{}, true, nil
	}
	return ledger, false, nil
}

// parseLedger gives nothing when a bridge cannot have written it.
func parseLedger(data []byte) Ledger {
	var read ledgerFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil || read.Version != ledgerVersion {
		return nil
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil
	}
	for id, e := range read.Objects {
		if !isID(id) || !e.valid() {
			return nil
		}
	}
	return read.Objects
}

func (b *Bridge) writeLedger(ledger Ledger) error {
	data, err := json.Marshal(ledgerFile{Version: ledgerVersion, Objects: ledger})
	if err == nil && len(data) >= maxLedger {
		err = fmt.Errorf("it is larger than %d MiB", maxLedger>>20)
	}
	if err == nil {
		err = b.stage(append(data, '\n'), stateMode)
	}
	if err == nil {
		err = b.state.Rename(b.staged, ledgerName)
	}
	if err == nil {
		err = b.toDisk(b.stateDir)
	}
	if err != nil {
		return fmt.Errorf("the ledger cannot be written: %w", err)
	}
	return nil
}

// stage writes the content to a file of the state directory, whole and on the disk, for a rename to its place.
func (b *Bridge) stage(content []byte, mode os.FileMode) error {
	// One that was not renamed is still there.
	if err := b.state.Remove(b.staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := b.state.OpenFile(b.staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err == nil {
		err = b.toDisk(file)
	}
	return errors.Join(err, file.Close())
}
