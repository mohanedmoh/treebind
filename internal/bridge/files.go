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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	// extension is the end of the name of the file of an object. Every other file of the directory is left alone.
	extension = ".json"
	// maxObject is the largest object, 5 MiB, in the form that was read and in the canonical one. Both are made in memory.
	maxObject = 5 << 20
)

// A side that is there and cannot be used counts as changed and never as gone. The start of what its hash is made of is another one for each side, so
// that two that cannot be used never count as the same.
const (
	unusableFile   = "a file that cannot be used: "
	unusableObject = "an object that cannot be used: "
)

// unusable is the version of a side that cannot be used. Another content is another version, or what somebody made of it since would not be seen.
func unusable(side string, raw []byte) Hash { return HashOf(append([]byte(side), raw...)) }

// idForm is what the ID of an object may be: the name of a file on every file system, which leads to no other directory.
var idForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func isID(id string) bool { return idForm.MatchString(id) }

// errMoved says that a file is no longer what the plan was made from.
var errMoved = errors.New("the file changed since it was read")

var errTooLarge = fmt.Errorf("it is larger than %d MiB", maxObject>>20)

// HashOf gives the hash of an object in its canonical form.
func HashOf(canonical []byte) Hash {
	sum := sha256.Sum256(canonical)
	return Hash(hex.EncodeToString(sum[:]))
}

// canonical gives the form in which an object is compared and written. The limit is on that form too, or the bridge would write a file that it
// cannot read again.
func (s Settings) canonical(id string, raw []byte) ([]byte, error) {
	out, err := s.Canonical(id, raw)
	if err == nil && len(out) > maxObject {
		err = errTooLarge
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// text is what was read of an object: its ID, since the same bytes under another ID are another object, and the hash of the bytes.
type text struct {
	id  string
	sum [sha256.Size]byte
}

// known is the version that a text is of, and the last pass that read it.
type known struct {
	hash Hash
	pass int
}

// version gives the version of an object from a text of it. One that is no object is read again each time.
func (b *Bridge) version(id string, raw []byte) (Hash, error) {
	t := text{id: id, sum: sha256.Sum256(raw)}
	k, is := b.known[t]
	if !is {
		body, err := b.s.canonical(id, raw)
		if err != nil {
			return "", err
		}
		k.hash = HashOf(body)
	}
	k.pass = b.passes
	b.known[t] = k
	return k.hash, nil
}

// openDirectory opens a directory of the volume, and makes the parts of the way to it that are not there when it is to. A link in the way is
// refused. What is in the synced directory comes from the repository, and a link there could lead to the directory of the sync agent, or to the one
// of another application.
func openDirectory(volume *os.Root, name string, create bool) (*os.Root, error) {
	at := volume
	for part := range strings.SplitSeq(filepath.ToSlash(filepath.Clean(name)), "/") {
		next, err := openPart(at, part, create)
		if at != volume {
			err = errors.Join(err, at.Close())
		}
		if err != nil {
			return nil, fmt.Errorf("the directory %s cannot be opened: %w", name, err)
		}
		at = next
	}
	return at, nil
}

func openPart(in *os.Root, part string, create bool) (*os.Root, error) {
	if create {
		if err := in.Mkdir(part, 0o770); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	seen, err := in.Lstat(part)
	if err != nil {
		return nil, err
	}
	if !seen.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", part)
	}
	next, err := in.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	// OpenRoot follows a link that was put there since.
	if opened, err := next.Stat("."); err != nil || !os.SameFile(seen, opened) {
		return nil, errors.Join(fmt.Errorf("%s changed while it was opened", part), err, next.Close())
	}
	return next, nil
}

// directory is the synced directory, as one pass has it open. Its files are found from there and not from the root of the volume, so a pull
// that puts something else in its place leads the pass nowhere.
type directory struct {
	version func(id string, raw []byte) (Hash, error)
	names   *os.Root
	// self is the directory as a file, to list it, to rename into it and to wait until it is on the disk.
	self *os.File
}

func (b *Bridge) openSynced() (*directory, error) {
	names, err := openDirectory(b.volume, b.s.Synced, false)
	if err != nil {
		return nil, err
	}
	self, err := names.Open(".")
	if err != nil {
		return nil, errors.Join(err, names.Close())
	}
	return &directory{version: b.version, names: names, self: self}, nil
}

func (d *directory) close() error { return errors.Join(d.self.Close(), d.names.Close()) }

// list gives the version of each file that is one of an object, which is empty for one that is gone since, and the names of those that look like
// one and have no name that an object can have, such as a workflow that was downloaded and is called after its title. A name that begins with a
// dot belongs to some other tool.
func (d *directory) list() (files map[string]Hash, strangers []string, err error) {
	names, err := d.self.Readdirnames(-1)
	if err != nil {
		return nil, nil, fmt.Errorf("the directory of the files cannot be read: %w", err)
	}
	files = map[string]Hash{}
	for _, name := range names {
		id, isObject := strings.CutSuffix(name, extension)
		switch {
		case !isObject || strings.HasPrefix(name, "."):
		case !isID(id):
			strangers = append(strangers, name)
		default:
			files[id] = d.look(id).hash
		}
	}
	return files, strangers, nil
}

// look is what was found of the file of one object.
type look struct {
	// raw is what is in the file. The hash is empty when there is no file. err says why it is no object.
	raw  []byte
	hash Hash
	err  error
	info fs.FileInfo
}

func (d *directory) look(id string) look {
	raw, info, err := d.read(id + extension)
	if errors.Is(err, fs.ErrNotExist) {
		return look{}
	}
	var version Hash
	if err == nil {
		version, err = d.version(id, raw)
	}
	if err != nil {
		return look{hash: unusable(unusableFile, raw), err: err, info: info}
	}
	return look{raw: raw, hash: version, info: info}
}

// read reads a regular file and nothing else, and says what file it was before the first byte was read. What is in the directory comes from the
// repository, and Git keeps links: a link would bring another file of the volume into the application, and a pipe would hold up the bridge
// for ever.
func (d *directory) read(name string) ([]byte, fs.FileInfo, error) {
	seen, err := d.names.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !seen.Mode().IsRegular() {
		return nil, seen, errors.New("it is not a regular file")
	}
	file, err := d.names.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, seen, err
	}
	defer func() { _ = file.Close() }()
	if opened, err := file.Stat(); err != nil || !os.SameFile(seen, opened) {
		return nil, seen, errors.Join(errMoved, err)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxObject+1))
	if err == nil && len(data) > maxObject {
		err = errTooLarge
	}
	return data, seen, err
}

// still says whether the file is the one that the plan was made from. It looks twice. To read the file takes a time in which a pull can have
// written it, and the second look, at what file is there, takes none.
func (d *directory) still(a Action) error {
	found := d.look(a.ID)
	if found.hash != a.File {
		return errMoved
	}
	now, err := d.names.Lstat(a.ID + extension)
	switch {
	case found.info == nil && errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil || found.info == nil:
		return errMoved
	case !os.SameFile(found.info, now) || found.info.Size() != now.Size() || !found.info.ModTime().Equal(now.ModTime()):
		return errMoved
	}
	return nil
}

// export writes the object to its file, unless the file is no longer the one that the plan was made from.
//
// Between the last look and the rename a pull can still write the file, for the time of one system call. The version from Git is then in the
// history of the branch, and the commit of the agent shows that it was written over.
func (b *Bridge) export(d *directory, a Action, canonical []byte) error {
	if err := b.stage(canonical, 0o664); err != nil {
		return err
	}
	if err := d.still(a); err != nil {
		return err
	}
	if err := unix.Renameat(int(b.stateDir.Fd()), b.staged, int(d.self.Fd()), a.ID+extension); err != nil {
		return fmt.Errorf("the file cannot be written: %w", err)
	}
	return nil
}

// removeFile removes the file of an object, unless it is no longer the one that the plan was made from.
func (d *directory) removeFile(a Action) error {
	if err := d.still(a); err != nil {
		return err
	}
	return d.names.Remove(a.ID + extension)
}

// toDisk waits until what was written to the file, or renamed and removed in the directory, is on the disk. Some network file systems cannot do this
// for a directory, and their server decides what is kept.
func toDisk(file *os.File) error {
	err := file.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		if info, failed := file.Stat(); failed == nil && info.IsDir() {
			return nil
		}
	}
	return err
}
