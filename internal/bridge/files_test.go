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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/config"
)

func TestAFileThatIsNoObjectIsNotImportedAndNotWrittenOver(t *testing.T) {
	for name, make := range map[string]func(w *world) error{
		"no JSON": func(w *world) error { return os.WriteFile(w.path("a"), []byte(noObject), 0o644) },
		"empty":   func(w *world) error { return os.WriteFile(w.path("a"), nil, 0o644) },
		"too large": func(w *world) error {
			return os.WriteFile(w.path("a"), []byte(body(strings.Repeat("x", maxObject))), 0o644)
		},
		"too large, though not in its canonical form": func(w *world) error {
			return os.WriteFile(w.path("a"), []byte(body("git")+strings.Repeat(" ", maxObject)), 0o644)
		},
		"directory": func(w *world) error { return os.Mkdir(w.path("a"), 0o755) },
		"pipe":      func(w *world) error { return syscall.Mkfifo(w.path("a"), 0o644) },
		"link inside": func(w *world) error {
			w.pull("b", body("b"))
			return os.Symlink("b.json", w.path("a"))
		},
		"link to nowhere": func(w *world) error { return os.Symlink("nowhere", w.path("a")) },
		"link outside": func(w *world) error {
			secret := filepath.Join(w.t.TempDir(), "secret")
			if err := os.WriteFile(secret, []byte(body("secret")), 0o644); err != nil {
				return err
			}
			return os.Symlink(secret, w.path("a"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.app.objects["b"] = body("b")
			w.pull("b", body("b"))
			w.called()
			w.must(make(w))
			r := w.called()
			w.want(r, "import a: error")
			w.answered(r, "a: ")
			if got, there := w.app.objects["a"]; there {
				t.Errorf("the application got %q", got)
			}
			before, err := os.Lstat(w.path("a"))
			w.must(err)
			w.app.objects["a"] = body("app")
			w.want(w.called(), "conflict a")
			if after, err := os.Lstat(w.path("a")); err != nil || !os.SameFile(before, after) {
				t.Error("the file was written over")
			}
		})
	}
}

func TestAnObjectThatCannotBeWrittenAsAFileIsReportedAndNotTakenForRemoved(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects["a"] = noObject
	w.app.objects["../../etc/x"] = body("bad")
	for range 2 {
		r := w.called()
		w.want(r, "export ../../etc/x: not a name", "export a: error")
		w.answered(r)
	}
	if w.file("a") != body("one") {
		t.Errorf("the file is %q, want it as it was", w.file("a"))
	}
	w.app.objects["a"] = body("two")
	w.want(w.called(), "export ../../etc/x: not a name", "export a")
}

func TestTheApplicationWinsOverAFileThatIsNoObject(t *testing.T) {
	w := newWorld(t, Options{OnConflict: AppWins})
	w.inStep("a", "b")
	w.pull("a", noObject)
	w.app.objects["a"] = body("app")
	w.want(w.called(), "export a: "+string(BothChanged))
	w.same("a", body("app"))
}

// Two sides that cannot be used are not the same.
func TestTwoSidesThatCannotBeUsedDoNotAgree(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"] = noObject
	w.pull("a", noObject)
	w.want(w.called(), "conflict a")
}

// The bridge must not write what it does not read, nor read what it could not write.
func TestTheLargestObjectIsTheSameOnBothSides(t *testing.T) {
	w := newWorld(t, Options{})
	w.bridge.s.Canonical = asLine
	limit := maxObject - len(body(""))
	w.app.objects["a"], w.app.objects["b"] = body(strings.Repeat("x", limit)), body(strings.Repeat("x", limit+1))
	w.pull("c", body(strings.Repeat("x", limit)))
	w.pull("d", body(strings.Repeat("x", limit+1)))
	// The canonical form ends with a line, which this one does not have.
	w.pull("e", strings.TrimSpace(body(strings.Repeat("x", limit+1))))
	r := w.called()
	w.want(r, "export a", "export b: larger than 5 MiB", "import c", "import d: larger than 5 MiB", "import e: larger than 5 MiB")
	w.answered(r, "d: it is larger", "e: it is larger")
	if err := r.Answer(); strings.Contains(err.Error(), "b: ") {
		t.Errorf("the hook is answered %v, and an export is not its business", err)
	}
	if w.file("b") != "" {
		t.Error("the bridge wrote a file that it does not read")
	}
}

func TestOtherFilesOfTheDirectoryAreLeftAlone(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	names := []string{"README.md", "read me.md", ".hidden.json", ".json", "a.json.bak", ".treebind-local-note.json"}
	for _, name := range names {
		w.must(os.WriteFile(filepath.Join(w.root, syncedDir, name), []byte("x"), 0o644))
	}
	w.must(os.Mkdir(filepath.Join(w.root, syncedDir, "folder"), 0o755))
	w.app.objects["a"] = body("one")
	w.want(w.called(), "export a")
	w.want(w.called())
	entries, err := os.ReadDir(filepath.Join(w.root, syncedDir))
	w.must(err)
	if len(entries) != len(names)+2 {
		t.Errorf("the directory has %d entries, want the %d of before and the export", len(entries), len(names)+1)
	}
}

// A workflow that was downloaded from n8n is called after its title. Somebody who puts it into Git waits for it to appear.
func TestAFileThatIsCalledAfterSomethingElseIsReported(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.pull("My workflow", body("one"))
	w.pull("_draft", body("one"))
	r := w.called()
	if len(r.Outcomes) != 2 {
		t.Fatalf("the pass did %+v, want one line for each of the two", r.Outcomes)
	}
	w.answered(r, "2 not as in Git", `"My workflow.json": the name of the file`, `"_draft.json"`)
	if len(w.app.calls) != 0 {
		t.Errorf("the application was asked %q", w.app.calls)
	}
}

func TestADirectoryThatIsNotThereStopsThePass(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true, MaxRemovals: 100})
	w.inStep("a", "b")
	w.must(os.RemoveAll(filepath.Join(w.root, syncedDir)))
	if _, err := w.bridge.Pass(t.Context(), yes); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pass gives %v, want that the directory is not there", err)
	}
	if len(w.app.calls) != 0 {
		t.Errorf("the application was asked %q", w.app.calls)
	}
}

// What is staged is on the disk before the last look at the file, because that can take long.
func TestTheLastLookIsAfterTheStaging(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["a"] = body("app")
	staged := 0
	w.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
		clear(w.bridge.known)
		found, err := os.ReadFile(filepath.Join(w.root, stateDir, w.bridge.staged))
		if err == nil && string(found) == body("app") {
			staged++
		}
		return canonical(id, raw)
	}
	w.want(w.called(), "export a")
	if staged != 1 {
		t.Errorf("%d looks at the file after the staging, want 1", staged)
	}
}

// A pull that writes the file while the last look reads it is seen, although the look read the version of before.
func TestAPullDuringTheLastLookIsNotWrittenOver(t *testing.T) {
	for name, meanwhile := range map[string]func(w *world){
		"another version": func(w *world) { w.pull("a", body("from Git")) },
		"another version in the same file, of the same size": func(w *world) {
			w.pull("a", body("two"))
			w.must(os.Chtimes(w.path("a"), time.Time{}, time.Now().Add(time.Second)))
		},
		// As Git writes a file, by a new one in the place of the old, here with the same size and the same time.
		"another file": func(w *world) {
			info, err := os.Stat(w.path("a"))
			w.must(err)
			w.must(os.WriteFile(w.path("new"), []byte(body("two")), 0o644))
			w.must(os.Chtimes(w.path("new"), info.ModTime(), info.ModTime()))
			w.must(os.Rename(w.path("new"), w.path("a")))
		},
		"no file": func(w *world) { w.unlink("a") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a")
			w.app.objects["a"] = body("app")
			var after string
			looks := 0
			w.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
				// The object, the file, the object once more to write it, and the last look at the file, when none is remembered.
				clear(w.bridge.known)
				if looks++; looks == 4 {
					meanwhile(w)
					after = w.file("a")
				}
				return canonical(id, raw)
			}
			w.want(w.called(), "wait a")
			if looks != 4 || w.file("a") != after {
				t.Errorf("after %d looks the file is %q, want %q as the pull left it", looks, w.file("a"), after)
			}
		})
	}
}

func TestAnExportThatFailsIsTriedAgain(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["a"] = body("two")
	w.bridge.toDisk = fullFor(body("two"))
	for range 2 {
		r := w.called()
		w.want(r, "export a: the disk is full")
		w.answered(r)
		w.app.objects["a"] = body("two")
	}
	if w.file("a") != body("one") {
		t.Errorf("the file is %q, want it as it was", w.file("a"))
	}
	w.bridge.toDisk = toDisk
	w.want(w.called(), "export a")
	w.same("a", body("two"))
	w.want(w.called())
}

func TestARemovalOfAFileThatFailsIsTriedAgain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes everything")
	}
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	delete(w.app.objects, "a")
	dir := filepath.Join(w.root, syncedDir)
	w.must(os.Chmod(dir, 0o555))
	r := w.called()
	w.must(os.Chmod(dir, 0o755))
	w.want(r, "remove the file a: permission denied")
	w.want(w.called(), "remove the file a")
	w.want(w.called())
}

// The kernel answers for these two as some network file systems do for a directory.
func TestOnlyADirectoryIsNotWaitedForWhereThatCannotBeDone(t *testing.T) {
	directory, err := os.Open("/proc/self")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = directory.Close() }()
	out, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = out.Close(), in.Close() }()
	if err := directory.Sync(); !errors.Is(err, syscall.EINVAL) {
		t.Skipf("the kernel answers %v", err)
	}
	if err := toDisk(directory); err != nil {
		t.Errorf("a directory gives %v, want nothing", err)
	}
	if err := toDisk(in); err == nil {
		t.Error("what is no directory counts as on the disk")
	}
}

// The repository can hold a link in the place of a directory. It could lead to the directory of the sync agent, or to that of another application.
func TestALinkOnTheWayToADirectoryIsRefused(t *testing.T) {
	const files, state, part, deep, elsewhere = "data", "state", "sub", "sub/data", "elsewhere"
	for name, c := range map[string]struct {
		synced, state string
		link, to      string
	}{
		"the files":                 {synced: files, state: state, link: files, to: elsewhere},
		"a part of the way":         {synced: deep, state: state, link: part, to: elsewhere},
		"the last part":             {synced: deep, state: state, link: deep, to: "../elsewhere"},
		"the state":                 {synced: files, state: state, link: state, to: files},
		"a part of the way to it":   {synced: files, state: "sub/state", link: part, to: files},
		"the state, out of the way": {synced: files, state: state, link: state, to: "/tmp"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"elsewhere/data", part, files} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(os.RemoveAll(filepath.Join(root, c.link)), os.Symlink(c.to, filepath.Join(root, c.link))); err != nil {
				t.Fatal(err)
			}
			app := newMemory()
			app.objects["a"] = body("one")
			b, err := Open(Settings{Volume: root, Synced: c.synced, State: c.state, App: app, Canonical: canonical})
			if err == nil {
				_, err = b.Pass(t.Context(), yes)
				defer func() { _ = b.Close() }()
			}
			if err == nil || !strings.Contains(err.Error(), "is not a directory") {
				t.Errorf("the bridge gives %v, want that it is not a directory", err)
			}
			for _, dir := range []string{elsewhere, "elsewhere/data", files} {
				if entries, err := os.ReadDir(filepath.Join(root, dir)); err == nil && len(entries) > 0 && entries[0].Name() != files {
					t.Errorf("%s has %v, want nothing", dir, entries)
				}
			}
		})
	}
}

// A pull can put a link in the place of the directory while a pass is under way.
func TestADirectoryThatIsReplacedDuringAPassLeadsNowhere(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["a"], w.app.objects["b"] = body("two"), body("two")
	elsewhere := filepath.Join(w.root, "elsewhere")
	w.must(os.Mkdir(elsewhere, 0o755))
	r := w.during(func() {
		w.must(os.Rename(filepath.Join(w.root, syncedDir), filepath.Join(w.root, "before")))
		w.must(os.Symlink("elsewhere", filepath.Join(w.root, syncedDir)))
	})
	w.want(r, "export a", "export b")
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) > 0 {
		t.Errorf("the other directory has %v (%v), want nothing", entries, err)
	}
	if _, err := w.bridge.Pass(t.Context(), yes); err == nil {
		t.Error("the next pass follows the link")
	}
}

func TestAPassLeavesNothingOpen(t *testing.T) {
	open := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip(err)
		}
		return len(entries)
	}
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.pull("b", noObject)
	before := open()
	for i := range 5 {
		w.app.objects["a"] = body(fmt.Sprint("version ", i))
		w.want(w.called(), "export a", "import b: error")
	}
	if after := open(); after != before {
		t.Errorf("%d files are open after five passes, and %d before", after, before)
	}
}

// The agent, the application and the bridge can have another user each, and have the group of the volume.
func TestTheGroupCanWriteWhatTheBridgeWrites(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o002))
	w := newWorld(t, Options{})
	w.app.objects["a"] = body("one")
	w.want(w.called(), "export a")
	for path, want := range map[string]os.FileMode{
		w.path("a"): 0o664, w.ledger(): 0o660, filepath.Join(w.root, stateDir, "lock"): 0o660, filepath.Join(w.root, stateDir): 0o770 | os.ModeDir,
	} {
		info, err := os.Stat(path)
		w.must(err)
		if info.Mode() != want {
			t.Errorf("%s has the mode %v, want %v", path, info.Mode(), want)
		}
	}
}

func TestASecondBridgeOnTheDirectoryIsRefused(t *testing.T) {
	w := newWorld(t, Options{})
	if _, err := Open(w.bridge.s); !errors.Is(err, ErrInUse) {
		t.Errorf("a second bridge gives %v, want that the directory is in use", err)
	}
	w.must(w.bridge.Close())
	b, err := Open(w.bridge.s)
	w.must(err)
	w.must(b.Close())
}

// Where a lock does not hold, as on some network file systems, two bridges still do not write into each other's files.
func TestTwoBridgesStageUnderNamesOfTheirOwn(t *testing.T) {
	w := newWorld(t, Options{})
	left := filepath.Join(w.root, stateDir, stagedPrefix+"left")
	w.must(os.WriteFile(left, []byte("x"), 0o600))
	w.must(os.Remove(filepath.Join(w.root, stateDir, "lock")))
	second, err := Open(w.bridge.s)
	w.must(err)
	defer func() { w.must(second.Close()) }()
	if second.staged == w.bridge.staged {
		t.Errorf("both write to %s", second.staged)
	}
	if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("what a bridge left is still there: %v", err)
	}
}

func TestSettingsThatCannotWorkAreRefused(t *testing.T) {
	for name, change := range map[string]func(*Settings){
		"the state inside the files":     func(s *Settings) { s.State = syncedDir + "/state" },
		"the files inside the state":     func(s *Settings) { s.Synced = "state/files" },
		"the same directory":             func(s *Settings) { s.State = syncedDir },
		"the files are the whole volume": func(s *Settings) { s.Synced = "." },
		"the files outside":              func(s *Settings) { s.Synced = "../files" },
		"the state outside":              func(s *Settings) { s.State = "../state" },
		"the state is a full path":       func(s *Settings) { s.State = "/state" },
		"the state is of the sync agent": func(s *Settings) { s.State = ".treebind" },
		"the files are of the sync agent": func(s *Settings) {
			s.Synced = ".treebind/git"
		},
		"no state":               func(s *Settings) { s.State = "" },
		"no application":         func(s *Settings) { s.App = nil },
		"no canonical form":      func(s *Settings) { s.Canonical = nil },
		"a side that is not one": func(s *Settings) { s.Options.OnConflict = "both" },
		"no volume":              func(s *Settings) { s.Volume += "/not-there" },
	} {
		t.Run(name, func(t *testing.T) {
			s := Settings{Volume: t.TempDir(), Synced: syncedDir, State: stateDir, App: newMemory(), Canonical: canonical}
			change(&s)
			if b, err := Open(s); err == nil {
				_ = b.Close()
				t.Error("the settings are taken")
			}
		})
	}
	if agentDir != config.StateDirName {
		t.Errorf("the directory of the sync agent is %s, and the bridge keeps out of %s", config.StateDirName, agentDir)
	}
}
