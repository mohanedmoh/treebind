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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestLstatWorkTreeLooksAtAFileOfTheSyncedDirectoryAndNotBeyondALinkOutOfIt(t *testing.T) {
	root, layout := claim(t, oneSubPath)
	dir := filepath.Join(root, oneSubPath)
	away := t.TempDir()
	mustMkdir(t, filepath.Join(dir, "sub"), 0o755)
	for _, file := range []string{filepath.Join(dir, "sub", "here.txt"), filepath.Join(away, "there.txt")} {
		if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(away, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/here.txt", filepath.Join(dir, "short")); err != nil {
		t.Fatal(err)
	}
	lstat, done := layout.LstatWorkTree()
	defer done()

	if info, err := lstat("sub/here.txt"); err != nil || !info.Mode().IsRegular() {
		t.Errorf("a file of the directory: %v, %v", info, err)
	}
	if _, err := lstat("sub/missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file that is not there: %v, want fs.ErrNotExist", err)
	}
	if info, err := lstat("short"); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("a link of the directory: %v, %v, want the link and not what it leads to", info, err)
	}
	// What is beyond the link is not looked at, whether the directory that it leads to has the file or has not: the answer is an
	// error that is not "not there", for the caller to take as a file that it cannot tell about.
	for _, name := range []string{"out/there.txt", "out/missing.txt"} {
		if info, err := lstat(name); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s behind a link out of the directory: %v, %v, want an error that is not fs.ErrNotExist", name, info, err)
		}
	}
}

func TestLstatWorkTreeOfADirectoryThatIsNotThereSaysThatNoFileIs(t *testing.T) {
	_, layout := claim(t, oneSubPath)
	lstat, done := layout.LstatWorkTree()
	defer done()

	if _, err := lstat("a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file of a directory that is not there: %v, want fs.ErrNotExist", err)
	}
}
