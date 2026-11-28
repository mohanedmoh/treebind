//go:build linux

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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/git"
)

// stateFiles are the files of a state directory as the agent and Git leave them, relative to the claim, with their modes: the
// umask of the agent is 0002, Git writes its objects read-only, and the agent writes its own files 0600.
var stateFiles = map[string]fs.FileMode{
	".treebind/git/HEAD":              0o664,
	".treebind/git/index":             0o664,
	".treebind/git/FETCH_HEAD":        0o664,
	".treebind/git/refs/heads/main":   0o664,
	".treebind/git/logs/HEAD":         0o664,
	".treebind/git/objects/ab/cdef01": 0o444,
	".treebind/git/objects/pack/p.pk": 0o444,
	".treebind/lock/1":                0o644,
	// A branch whose name ends as the copies of the take-back once did, and one whose name is as long as a name can be.
	".treebind/git/refs/heads/release.taking-back":      0o664,
	".treebind/git/logs/refs/heads/release.taking-back": 0o664,
	".treebind/git/refs/heads/" + longName:              0o664,
	".treebind/updating":                                0o600,
	".treebind/maintaining":                             0o600,
}

// stateDirs are the directories inside the Git directory that Git makes, with the umask of the agent.
var stateDirs = []string{
	".treebind/git/refs/heads", ".treebind/git/logs", ".treebind/git/logs/refs/heads", ".treebind/git/objects/ab", ".treebind/git/objects/pack",
	".treebind/git/hooks", ".treebind/git/info",
}

// Paths of the fixture, relative to the claim, and what the refusal of a hard link says.
const (
	gitDirRel     = stateName + "/git"
	plantedRefRel = gitDirRel + "/refs/heads/planted"
	anotherName   = "another name"
)

// stepMarked is the step of a take-back after it made its marker.
const stepMarked = "marked"

// longName is a name of 255 bytes, the most that a name can have.
var longName = strings.Repeat("n", 255)

// mtime is the time of the files of the fixture, so that a test can tell whether a file kept it.
var mtime = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// startedClaim returns the layout of a claim on which the agent has started: the state directory, the Git directory and the
// directory of the lock, private, with what the agent and Git keep in them.
func startedClaim(t *testing.T) (string, Layout) {
	t.Helper()
	root, l := claim(t, "")
	if err := l.Prepare(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range stateDirs {
		mustMkdir(t, filepath.Join(root, dir), 0o775)
	}
	for name, mode := range stateFiles {
		mustWriteFile(t, filepath.Join(root, name), "content of "+name+"\n", mode)
	}
	// A Git that was killed between linking an object to its name and removing the temporary name leaves both.
	mustLink(t, filepath.Join(root, ".treebind/git/objects/ab/cdef01"), filepath.Join(root, ".treebind/git/objects/ab/tmp_obj_xyz"))
	config := fmt.Sprintf("[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\tworktree = %s\n", root)
	mustWriteFile(t, filepath.Join(l.GitDir, "config"), config, 0o664)
	if err := git.VerifyGitDir(l.GitDir, l.WorkTree); err != nil {
		t.Fatalf("the fixture is not a Git directory that the agent makes: %v", err)
	}
	return root, l
}

func mustWriteFile(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// snapshot is the mode, the content and the inode of every file and directory under the state directory, by its path relative
// to the claim.
type entryState struct {
	mode    fs.FileMode
	content string
	inode   uint64
	mtime   time.Time
}

func snapshot(t *testing.T, root string) map[string]entryState {
	t.Helper()
	found := map[string]entryState{}
	err := filepath.WalkDir(filepath.Join(root, ".treebind"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		state := entryState{mode: info.Mode(), inode: info.Sys().(*syscall.Stat_t).Ino, mtime: info.ModTime()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			state.content = string(data)
		}
		found[rel] = state
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// takenBack is the mode that a file or directory of the state directory has after a walk and the take-back: the walk adds group
// and owner read and write, and to a directory search and setgid as well, and the take-back removes what the group got and setgid,
// as chmod g-rwxs does. What the walk added for the owner stays.
func takenBack(mode fs.FileMode) fs.FileMode {
	walked := mode | kubeletRWMask
	if mode.IsDir() {
		walked |= kubeletExecMask | fs.ModeSetgid
	}
	return walked &^ (0o070 | fs.ModeSetgid)
}

// mustClose runs the first half of a take-back, which closes the state directory and leaves the copies of its files for later.
func mustClose(t *testing.T, l Layout) *TakenBack {
	t.Helper()
	taken, err := l.TakeBack(context.Background())
	if err != nil || taken == nil || !taken.Pending {
		t.Fatalf("TakeBack() = %+v, %v, want the state directory closed and its files still to copy", taken, err)
	}
	return taken
}

// mustFinish runs the second half, which the agent runs under the writer lock.
func mustFinish(t *testing.T, l Layout) *TakenBack {
	t.Helper()
	taken, err := l.FinishTakeBack(context.Background(), nil)
	if err != nil || taken == nil || taken.Pending {
		t.Fatalf("FinishTakeBack() = %+v, %v, want the take-back finished", taken, err)
	}
	if _, err := os.Lstat(filepath.Join(l.StateDir, TakeBackMarkerName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the marker is there after the take-back was finished: %v", err)
	}
	return taken
}

// mustTakeBack runs both halves.
func mustTakeBack(t *testing.T, l Layout) {
	t.Helper()
	mustClose(t, l)
	mustFinish(t, l)
}

// A walk of the kubelet opens every file and directory of the state directory to the group. The agent takes it back: every
// directory and file has the mode it had before the walk, the files outside the object store are new files with the same
// content and time, and the state directory is one that Prepare and the content check accept.
func TestTakeBackClosesWhatTheWalkOfTheKubeletOpened(t *testing.T) {
	root, l := startedClaim(t)
	before := snapshot(t, root)
	kubeletFSGroup(t, root, false)
	if err := l.Prepare(); err == nil {
		t.Fatal("Prepare() after the walk = nil, want the state directory refused, or the test does not test the take-back")
	}

	closed := mustClose(t, l)
	half := snapshot(t, root)
	for rel, was := range before {
		if now := half[rel]; now.mode != takenBack(was.mode) || now.inode != was.inode {
			t.Errorf("%s is %v (inode %d) after the first half, want %v and the same file (inode %d)",
				rel, now.mode, now.inode, takenBack(was.mode), was.inode)
		}
	}
	if err := l.Prepare(); err != nil {
		t.Errorf("Prepare() after the first half = %v, want nil", err)
	}
	if again := mustClose(t, l); again.Directories != 0 {
		t.Errorf("TakeBack() after the first half = %+v, want nothing closed again", *again)
	}

	taken := mustFinish(t, l)
	after := snapshot(t, root)
	for rel, was := range before {
		now, ok := after[rel]
		if !ok {
			t.Errorf("%s is gone after the take-back", rel)
			continue
		}
		if now.mode != takenBack(was.mode) {
			t.Errorf("%s has mode %v after the take-back, want %v", rel, now.mode, takenBack(was.mode))
		}
		if now.content != was.content {
			t.Errorf("%s has %q after the take-back, want %q", rel, now.content, was.content)
		}
		if was.mode.IsRegular() && !now.mtime.Equal(was.mtime) {
			t.Errorf("%s has the time %v after the take-back, want %v: the index compares it with the times of the files",
				rel, now.mtime, was.mtime)
		}
		renewed := was.mode.IsRegular() && !strings.HasPrefix(rel, ".treebind/git/objects/")
		if renewed == (now.inode == was.inode) {
			t.Errorf("%s is a new file = %v, want %v", rel, now.inode != was.inode, renewed)
		}
	}
	for rel := range after {
		if _, ok := before[rel]; !ok {
			t.Errorf("%s is there after the take-back, and was not before", rel)
		}
	}

	if err := l.Prepare(); err != nil {
		t.Errorf("Prepare() after the take-back = %v, want nil", err)
	}
	if err := git.VerifyGitDir(l.GitDir, l.WorkTree); err != nil {
		t.Errorf("VerifyGitDir() after the take-back = %v, want nil", err)
	}
	if closed.Group != os.Getgid() || closed.Directories == 0 || taken.Renewed == 0 {
		t.Errorf("TakeBack() = %+v and FinishTakeBack() = %+v, want the group of the walk and what was closed and renewed",
			*closed, *taken)
	}
	for _, text := range []string{closed.String(), taken.String()} {
		if !strings.Contains(text, fmt.Sprint(os.Getgid())) {
			t.Errorf("TakenBack.String() = %q, want the group named", text)
		}
	}
	if again, err := l.TakeBack(context.Background()); again != nil || err != nil {
		t.Errorf("TakeBack() of a private state directory = %+v, %v, want nothing done", again, err)
	}
	if again, err := l.FinishTakeBack(context.Background(), nil); again != nil || err != nil {
		t.Errorf("FinishTakeBack() with nothing to finish = %+v, %v, want nothing done", again, err)
	}
}

// A file that a member of the group opened for writing while the walk had opened it keeps the handle after a change of the mode.
// The take-back puts a new file in its place, so what is written through the handle afterwards goes to a file that is no longer
// in the state directory. The objects are not copied, and keep their files.
func TestTakeBackLeavesAHandleThatWasOpenedForWritingWithNothingToWriteTo(t *testing.T) {
	root, l := startedClaim(t)
	kubeletFSGroup(t, root, false)
	config := filepath.Join(l.GitDir, "config")
	want, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(config, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()

	mustTakeBack(t, l)
	if _, err := held.WriteAt([]byte("[core]\n\tsshCommand = evil\n"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the config is %q after a write through a handle that was opened before the take-back, want %q", got, want)
	}
}

// What a walk does not make is refused, and the take-back follows no link, changes the mode of nothing outside the state
// directory, and keeps refusing until a person puts it right. The application's file stays as the walk left it.
func TestTakeBackRefusesWhatTheWalkOfTheKubeletDoesNotMake(t *testing.T) {
	for _, tc := range []struct {
		name     string
		plant    func(t *testing.T, root string, l Layout, app string)
		path     string
		problem  string
		mentions string
	}{
		{
			name: "a link in the Git directory to a file of the application",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustSymlink(t, app, filepath.Join(l.GitDir, "refs/heads/planted"))
			},
			path: plantedRefRel, problem: "is a link",
		},
		{
			name: "a link in the state directory to the SSH key",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustSymlink(t, "/etc/treebind/ssh/ssh-privatekey", filepath.Join(l.StateDir, "updating.tmp"))
			},
			path: ".treebind/updating.tmp", problem: "is a link",
		},
		{
			name: "a file of the application linked into the Git directory",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustLink(t, app, filepath.Join(l.GitDir, "refs/heads/planted"))
			},
			path: plantedRefRel, problem: anotherName, mentions: "-inum",
		},
		{
			name: "a file of the Git directory linked out of the state directory",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustLink(t, filepath.Join(l.GitDir, "config"), filepath.Join(root, "app", "config"))
			},
			path: ".treebind/git/config", problem: anotherName,
		},
		{
			name: "an object linked out of the state directory",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustLink(t, filepath.Join(l.GitDir, "objects/ab/cdef01"), filepath.Join(root, "app", "object"))
			},
			path: ".treebind/git/objects/ab/cdef01", problem: "outside", mentions: "-inum",
		},
		{
			name: "two names for one file outside the objects",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustLink(t, filepath.Join(l.GitDir, "config"), filepath.Join(l.GitDir, "logs/planted"))
			},
			path: gitDirRel + "/", problem: anotherName, mentions: "also ",
		},
		{
			name: "an object with a second name outside the object store",
			plant: func(t *testing.T, root string, l Layout, app string) {
				mustLink(t, filepath.Join(l.GitDir, "objects/ab/cdef01"), filepath.Join(l.GitDir, "refs/heads/planted"))
			},
			path: gitDirRel + "/", problem: anotherName, mentions: "also ",
		},
		{
			name: "a named pipe in the Git directory",
			plant: func(t *testing.T, root string, l Layout, app string) {
				if err := syscall.Mkfifo(filepath.Join(l.GitDir, "refs/heads/planted"), 0o660); err != nil {
					t.Fatal(err)
				}
			},
			path: plantedRefRel, problem: "not a file or a directory",
		},
		{
			name: "a file of another user",
			plant: func(t *testing.T, root string, l Layout, app string) {
				planted := filepath.Join(l.GitDir, "refs/heads/planted")
				mustWriteFile(t, planted, "0123\n", 0o664)
				ownerOfEntry = func(path string, uid uint32) uint32 {
					if path == planted {
						return uid + 1
					}
					return uid
				}
				t.Cleanup(func() { ownerOfEntry = func(_ string, uid uint32) uint32 { return uid } })
			},
			path: plantedRefRel, problem: "belongs to another user",
		},
		{
			name: "a directory of another user",
			plant: func(t *testing.T, root string, l Layout, app string) {
				planted := filepath.Join(l.GitDir, "refs/planted")
				mustMkdir(t, planted, 0o775)
				ownerOfEntry = func(path string, uid uint32) uint32 {
					if path == planted {
						return uid + 1
					}
					return uid
				}
				t.Cleanup(func() { ownerOfEntry = func(_ string, uid uint32) uint32 { return uid } })
			},
			path: ".treebind/git/refs/planted", problem: "belongs to another user",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, l := startedClaim(t)
			mustMkdir(t, filepath.Join(root, "app"), 0o775)
			app := filepath.Join(root, "app", "settings.conf")
			mustWriteFile(t, app, "the application's\n", 0o664)
			kubeletFSGroup(t, root, false)
			tc.plant(t, root, l, app)
			appBefore := modeOf(t, app)

			for attempt := range 2 {
				taken, err := l.TakeBack(context.Background())
				var unsafe *UnsafeError
				if taken != nil || !errors.As(err, &unsafe) {
					t.Fatalf("TakeBack() #%d = %+v, %v, want an *UnsafeError", attempt+1, taken, err)
				}
				if !strings.Contains(unsafe.Path, filepath.Join(root, tc.path)) || !strings.Contains(unsafe.Problem, tc.problem) {
					t.Errorf("TakeBack() #%d = %v, want %s refused as %q", attempt+1, err, tc.path, tc.problem)
				}
				if !unsafe.Inside {
					t.Errorf("TakeBack() #%d = %+v, want it said to be inside the state directory", attempt+1, *unsafe)
				}
				if !strings.Contains(unsafe.Problem, tc.mentions) {
					t.Errorf("TakeBack() #%d = %v, want it to say %q", attempt+1, err, tc.mentions)
				}
			}
			if got := modeOf(t, app); got != appBefore {
				t.Errorf("the application's file has mode %v after the take-back, want %v as the walk left it", got, appBefore)
			}
			if err := l.Prepare(); err == nil {
				// The state directory itself is closed, but the take-back is not done: the marker says so, and the check of
				// the Git directory refuses until it is.
				if _, err := os.Lstat(filepath.Join(l.StateDir, TakeBackMarkerName)); err != nil {
					t.Errorf("Prepare() = nil and the marker is gone (%v), want the take-back to be still unfinished", err)
				}
			}
		})
	}
}

func mustLink(t *testing.T, existing, link string) {
	t.Helper()
	if err := os.Link(existing, link); err != nil {
		t.Fatal(err)
	}
}

// Git makes an object as a temporary file and links it to its name before it removes the temporary name, so a Git that was
// killed in between leaves two names for one file in the object store. Both are in the state directory, and the take-back
// accepts them.
func TestTakeBackAcceptsTheTwoNamesOfAnObjectThatAKilledGitLeaves(t *testing.T) {
	root, l := startedClaim(t)
	object := filepath.Join(l.GitDir, "objects/ab/cdef01")
	kubeletFSGroup(t, root, false)

	mustTakeBack(t, l)
	for _, name := range []string{object, filepath.Join(l.GitDir, "objects/ab/tmp_obj_xyz")} {
		if got := modeOf(t, name); got != takenBack(0o444) {
			t.Errorf("%s has mode %v after the take-back, want %v", name, got, takenBack(0o444))
		}
	}
}

// A state directory that is open to the group but not the way a walk opens it is not taken back: Prepare refuses it as before,
// and nothing is changed.
func TestTakeBackLeavesAStateDirectoryThatIsOpenForAnotherReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  string
		mode fs.FileMode
		walk bool
	}{
		{"group read, write and search without setgid", stateName, 0o770, false},
		{"group read and search with setgid", stateName, fs.ModeSetgid | 0o750, false},
		{"group read and search", stateName, 0o750, false},
		{"open to others as well", stateName, fs.ModeSetgid | 0o775, false},
		{"open to everyone", stateName, fs.ModeSetgid | 0o777, false},
		{"sticky as well", stateName, fs.ModeSetgid | fs.ModeSticky | 0o770, false},
		{"the Git directory open without setgid", gitDirRel, 0o770, false},
		{"the directory of the lock open to others", ".treebind/lock", 0o707, false},
		{"walked, and the Git directory open to others as well", gitDirRel, fs.ModeSetgid | 0o777, true},
		{"walked, and the directory of the lock open without setgid", ".treebind/lock", 0o770, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, l := startedClaim(t)
			if tc.walk {
				kubeletFSGroup(t, root, false)
			}
			dir := filepath.Join(root, tc.dir)
			if err := os.Chmod(dir, tc.mode); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, root)

			if taken, err := l.TakeBack(context.Background()); taken != nil || err != nil {
				t.Errorf("TakeBack() = %+v, %v, want nothing done", taken, err)
			}
			after := snapshot(t, root)
			for rel, was := range before {
				if after[rel] != was {
					t.Errorf("%s changed from %+v to %+v", rel, was, after[rel])
				}
			}
			refused := tc.dir
			if tc.walk {
				// The state directory has the mode of the walk, and is the first that Prepare looks at.
				refused = ".treebind"
			}
			wantUnsafe(t, l.Prepare(), refused, "open to group or others")
		})
	}

	t.Run("a state directory of another user", func(t *testing.T) {
		root, l := startedClaim(t)
		kubeletFSGroup(t, root, false)
		uid := effectiveUID
		effectiveUID = func() int { return uid() + 1 }
		t.Cleanup(func() { effectiveUID = uid })

		if taken, err := l.TakeBack(context.Background()); taken != nil || err != nil {
			t.Errorf("TakeBack() = %+v, %v, want nothing done", taken, err)
		}
		wantUnsafe(t, l.Prepare(), ".treebind", "belongs to another user")
	})

	t.Run("a state directory that is a link to one that a walk opened", func(t *testing.T) {
		root, l := startedClaim(t)
		kubeletFSGroup(t, root, false)
		if err := os.Rename(l.StateDir, filepath.Join(root, "elsewhere")); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, "elsewhere", l.StateDir)

		if taken, err := l.TakeBack(context.Background()); taken != nil || err != nil {
			t.Errorf("TakeBack() = %+v, %v, want nothing done", taken, err)
		}
		if got := modeOf(t, filepath.Join(root, "elsewhere")); got&0o070 == 0 {
			t.Errorf("the directory the link points to has mode %v, want it left open as it was", got)
		}
	})

	t.Run("a claim without a state directory", func(t *testing.T) {
		_, l := claim(t, "")
		if taken, err := l.TakeBack(context.Background()); taken != nil || err != nil {
			t.Errorf("TakeBack() = %+v, %v, want nothing done", taken, err)
		}
	})
}

// A take-back that is cut off, by a kill of the agent or a lost node, in either half, is finished by the next one, from
// wherever it was cut off: the state directory is taken back whole, with no file of the take-back left in it.
func TestTakeBackFinishesOneThatWasCutOff(t *testing.T) {
	for _, tc := range []struct {
		finish bool
		step   string
	}{
		{false, "closed"},
		{false, stepMarked},
		{false, "directory .treebind/git"},
		{false, "directory .treebind/git/objects/pack"},
		{false, "closed .treebind/git/objects/pack/p.pk"},
		{false, "closed .treebind/git/config"},
		{false, "walked"},
		{true, stepMarked},
		{true, "aside .treebind/git/config"},
		{true, "renewed .treebind/git/config"},
		{true, "aside .treebind/updating"},
		{true, "walked"},
	} {
		half := map[bool]string{false: "the first half", true: "the second half"}[tc.finish]
		t.Run(half+" at "+tc.step, func(t *testing.T) {
			root, l := startedClaim(t)
			before := snapshot(t, root)
			kubeletFSGroup(t, root, false)
			if tc.finish {
				mustClose(t, l)
			}

			cutOff := errors.New("cut off")
			reached := false
			takeBackStep = func(s string) error {
				if s == tc.step {
					reached = true
					return cutOff
				}
				return nil
			}
			var taken *TakenBack
			var err error
			if tc.finish {
				taken, err = l.FinishTakeBack(context.Background(), nil)
			} else {
				taken, err = l.TakeBack(context.Background())
			}
			takeBackStep = nil
			if !reached || !errors.Is(err, cutOff) || taken != nil {
				t.Fatalf("cut off at %q = %+v, %v (reached %v), want the cut", tc.step, taken, err, reached)
			}

			mustTakeBack(t, l)
			after := snapshot(t, root)
			for rel, was := range before {
				if now := after[rel]; now.mode != takenBack(was.mode) || now.content != was.content {
					t.Errorf("%s is %v %q after the second take-back, want %v %q", rel, now.mode, now.content, takenBack(was.mode), was.content)
				}
			}
			for rel := range after {
				if _, ok := before[rel]; !ok {
					t.Errorf("%s is left after the second take-back", rel)
				}
			}
			if err := git.VerifyGitDir(l.GitDir, l.WorkTree); err != nil {
				t.Errorf("VerifyGitDir() after the second take-back = %v, want nil", err)
			}
			if err := l.Prepare(); err != nil {
				t.Errorf("Prepare() after the second take-back = %v, want nil", err)
			}
		})
	}
}

// What is under the name of the marker, or in it, has to be what a take-back makes there. Anything else is refused as unsafe,
// with what puts it right, and not as a volume that cannot be written to.
func TestTakeBackRefusesWhatIsNotItsMarker(t *testing.T) {
	marker := func(l Layout) string { return filepath.Join(l.StateDir, TakeBackMarkerName) }
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, l Layout)
		path  func(l Layout) string
	}{
		{"a file", func(t *testing.T, l Layout) { mustWriteFile(t, marker(l), "", 0o664) }, marker},
		{"a link", func(t *testing.T, l Layout) { mustSymlink(t, l.GitDir, marker(l)) }, marker},
		{"a directory of another user", func(t *testing.T, l Layout) {
			mustMkdir(t, marker(l), 0o775)
			ownerOfMarker(t, marker(l))
		}, marker},
		{"a directory in the marker", func(t *testing.T, l Layout) {
			mustMkdir(t, filepath.Join(marker(l), "1"), 0o775)
		}, func(l Layout) string { return filepath.Join(marker(l), "1") }},
		{"a link in the marker", func(t *testing.T, l Layout) {
			mustMkdir(t, marker(l), 0o775)
			mustSymlink(t, "/etc/treebind/ssh/ssh-privatekey", filepath.Join(marker(l), "2"))
		}, func(l Layout) string { return filepath.Join(marker(l), "2") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, l := startedClaim(t)
			kubeletFSGroup(t, root, false)
			tc.plant(t, l)

			taken, err := l.TakeBack(context.Background())
			var unsafe *UnsafeError
			if taken != nil || !errors.As(err, &unsafe) || unsafe.Path != tc.path(l) || unsafe.Remedy == "" {
				t.Fatalf("TakeBack() = %+v, %v, want %s refused as unsafe, with a remedy", taken, err, tc.path(l))
			}
		})
	}
}

// ownerOfMarker makes the marker look as if another user owned it.
func ownerOfMarker(t *testing.T, path string) {
	t.Helper()
	ownerOfEntry = func(p string, owner uint32) uint32 {
		if p == path {
			return owner + 1
		}
		return owner
	}
	t.Cleanup(func() { ownerOfEntry = func(_ string, owner uint32) uint32 { return owner } })
}

// A take-back that began has to end before the state directory is used: with the marker there, a state directory that the
// take-back cannot go through is refused here, and not left to Prepare, which does not look at the marker.
func TestTakeBackRefusesWhileOneThatBeganCannotGoOn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, l Layout)
	}{
		{"the Git directory open to others", func(t *testing.T, l Layout) {
			if err := os.Chmod(l.GitDir, 0o705); err != nil {
				t.Fatal(err)
			}
		}},
		{"the directory of the lock a link", func(t *testing.T, l Layout) {
			if err := os.Rename(l.LockDir, l.LockDir+"-moved"); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, l.LockDir+"-moved", l.LockDir)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, l := startedClaim(t)
			kubeletFSGroup(t, root, false)
			cutOff := errors.New("cut off")
			takeBackStep = func(s string) error {
				if s == stepMarked {
					return cutOff
				}
				return nil
			}
			_, err := l.TakeBack(context.Background())
			takeBackStep = nil
			if !errors.Is(err, cutOff) {
				t.Fatalf("TakeBack() = %v, want the cut", err)
			}
			tc.spoil(t, l)

			taken, err := l.TakeBack(context.Background())
			var unsafe *UnsafeError
			if taken != nil || !errors.As(err, &unsafe) || !strings.Contains(unsafe.Problem, "has not ended") || unsafe.Remedy == "" {
				t.Errorf("TakeBack() = %+v, %v, want the unfinished take-back refused, with a remedy", taken, err)
			}
		})
	}
}

// The second half writes only once the fence says that the agent holds the writer lock, and stops at the next file when it is
// told to stop: what it did not do is done by the next.
func TestFinishTakeBackWritesOnlyBehindTheFenceAndStopsWhenTold(t *testing.T) {
	t.Run("the fence", func(t *testing.T) {
		root, l := startedClaim(t)
		kubeletFSGroup(t, root, false)
		mustClose(t, l)
		before := snapshot(t, root)
		lost := errors.New("the writer lock is lost")

		taken, err := l.FinishTakeBack(context.Background(), func(context.Context) error { return lost })
		if taken != nil || !errors.Is(err, lost) {
			t.Fatalf("FinishTakeBack() = %+v, %v, want the fence's error", taken, err)
		}
		after := snapshot(t, root)
		for rel, was := range before {
			if after[rel] != was {
				t.Errorf("%s changed behind a fence that failed: %+v, then %+v", rel, was, after[rel])
			}
		}
		mustFinish(t, l)
	})
	t.Run("told to stop", func(t *testing.T) {
		root, l := startedClaim(t)
		kubeletFSGroup(t, root, false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if taken, err := l.TakeBack(ctx); taken != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("TakeBack() when told to stop = %+v, %v, want it stopped", taken, err)
		}
		mustTakeBack(t, l)
	})
}
