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

package diskspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// put writes a file of n bytes under the Git directory of a test, with the directories on the way.
func put(t *testing.T, gitDir, name string, n int) {
	t.Helper()
	path := filepath.Join(gitDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", n)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTheObjectsOfAGitDirectoryAreTheLooseOnesAndThePacks(t *testing.T) {
	gitDir := t.TempDir()
	put(t, gitDir, "objects/ab/cdef0123", 100)
	put(t, gitDir, "objects/ab/0123cdef", 50)
	put(t, gitDir, "objects/09/ffff", 7)
	put(t, gitDir, "objects/pack/pack-1.pack", 1000)
	put(t, gitDir, "objects/pack/pack-1.idx", 200)
	// What is not an object: the info directory, a stray file, a directory that is not two hexadecimal digits, and the rest of
	// the Git directory.
	put(t, gitDir, "objects/info/packs", 30)
	put(t, gitDir, "objects/stray", 30)
	put(t, gitDir, "objects/xyz/file", 30)
	put(t, gitDir, "objects/ab/nested/deeper", 30)
	put(t, gitDir, "config", 30)
	put(t, gitDir, "logs/HEAD", 30)

	got, err := ObjectBytes(gitDir)

	if err != nil || got != 100+50+7+1000+200 {
		t.Errorf("ObjectBytes = %d, %v, want %d: the loose objects and the pack files only", got, err, 100+50+7+1000+200)
	}
}

func TestAGitDirectoryWithNoObjectsHasNone(t *testing.T) {
	gitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitDir, "objects", "pack"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got, err := ObjectBytes(gitDir); err != nil || got != 0 {
		t.Errorf("ObjectBytes = %d, %v, want 0", got, err)
	}
}

func TestAGitDirectoryThatIsNotThereIsAnError(t *testing.T) {
	if got, err := ObjectBytes(filepath.Join(t.TempDir(), "nowhere")); err == nil {
		t.Errorf("ObjectBytes = %d, want an error for a directory that is not there", got)
	}
}

// The Git directory is on a volume that the application can write: a link in it is not followed out of it, and a file that
// is a link is no object.
func TestTheObjectsAreReadWithoutFollowingALinkOutOfTheGitDirectory(t *testing.T) {
	gitDir, outside := t.TempDir(), t.TempDir()
	put(t, outside, "ff/huge", 5000)
	put(t, outside, "pack-9.pack", 5000)
	put(t, gitDir, "objects/ab/real", 10)
	if err := os.Symlink(filepath.Join(outside, "ff"), filepath.Join(gitDir, "objects", "ff")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(gitDir, "objects", "pack")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "pack-9.pack"), filepath.Join(gitDir, "objects", "ab", "linked")); err != nil {
		t.Fatal(err)
	}

	got, err := ObjectBytes(gitDir)

	if err != nil || got != 10 {
		t.Errorf("ObjectBytes = %d, %v, want 10: nothing that a link leads out to, and no link", got, err)
	}
}

func TestAnObjectsDirectoryThatIsALinkOutIsNotRead(t *testing.T) {
	gitDir, outside := t.TempDir(), t.TempDir()
	put(t, outside, "ab/huge", 5000)
	if err := os.Symlink(outside, filepath.Join(gitDir, "objects")); err != nil {
		t.Fatal(err)
	}

	if got, err := ObjectBytes(gitDir); err == nil && got != 0 {
		t.Errorf("ObjectBytes = %d, %v, want nothing read from a directory that a link leads out to", got, err)
	}
}
