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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Until the agent has asked, its first checkout may be to come. It looks once whether the directory is empty, fetches, and then writes over what
// is there, so that an export of this time would come back as an older version from Git.
func TestNothingIsDoneBeforeTheAgentAskedOnce(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"], w.app.objects["b"] = body("newer"), body("one")
	w.app.listing = errors.New("it is not up yet")
	for range 3 {
		if r := w.timed(); !r.NotStarted || len(r.Outcomes) > 0 {
			t.Errorf("a pass before the first call gives %+v", r)
		}
	}
	w.app.listing = nil
	if entries, err := os.ReadDir(filepath.Join(w.root, syncedDir)); err != nil || len(entries) > 0 {
		t.Errorf("the directory has %v (%v), want nothing", entries, err)
	}

	// The checkout, and the call after it.
	w.pull("a", body("from Git"))
	w.pull("b", body("one"))
	r := w.called()
	w.want(r, "conflict a: "+string(BothChanged), "agree b")
	if r.NotStarted || !r.NewLedger || w.object("a") != body("newer") {
		t.Errorf("the first call gives %+v, and the application has %q", r, w.object("a"))
	}

	// From then on it goes on by itself, also in another process.
	w.app.objects["b"] = body("two")
	w.open(Options{})
	w.want(w.timed(), "wait a", "export b")
}

func TestTheFirstCallCountsAlsoWhenItsPassFailed(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"] = body("one")
	w.app.listing = errors.New("it is not up yet")
	if _, err := w.bridge.Pass(t.Context(), yes); err == nil {
		t.Fatal("a pass with no list gives no error")
	}
	w.app.listing = nil
	r := w.timed()
	w.want(r, "export a")
	if !r.NewLedger {
		t.Error("the result does not say that there was no ledger")
	}
}

func TestTheFirstPassWritesALedgerAlsoWhenThereIsNothing(t *testing.T) {
	w := newWorld(t, Options{})
	if r := w.called(); !r.NewLedger {
		t.Error("the first pass does not say that there was no ledger")
	}
	w.open(Options{})
	if r := w.timed(); r.NewLedger || r.NotStarted {
		t.Error("the second pass found no ledger")
	}
}

// A process that is killed right after it renamed the ledger leaves one that the next process reads, and that a loss of power still takes back.
func TestTheLastLedgerIsOnTheDiskBeforeTheNextBridgeGoesOnFromIt(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.must(w.bridge.Close())
	var waited []string
	b, err := openWith(w.bridge.s, func(f *os.File) error {
		waited = append(waited, filepath.Base(filepath.Clean(f.Name())))
		return toDisk(f)
	})
	w.must(err)
	w.must(b.Close())
	if !slices.Equal(waited, []string{stateDir}) {
		t.Errorf("the bridge waited for %q before its first pass, want its directory", waited)
	}

	if _, err := openWith(w.bridge.s, func(*os.File) error { return errFull }); !errors.Is(err, errFull) {
		t.Errorf("a bridge whose ledger is not on the disk opens with %v, want %v", err, errFull)
	}
}

func TestALedgerThatIsLostLosesNothing(t *testing.T) {
	entry := func(e string) string { return `{"version":1,"objects":{"a":` + e + `}}` }
	hash := fmt.Sprintf("%q", HashOf([]byte(body("one"))))
	write := func(content string) func(string) error {
		return func(path string) error { return os.WriteFile(path, []byte(content), 0o600) }
	}
	for name, spoil := range map[string]func(string) error{
		"gone":                 os.Remove,
		"empty":                write(""),
		"torn":                 write(`{"version":1,"objects":{"a":{"app":"`),
		"another version":      write(`{"version":2,"objects":{}}`),
		"no objects":           write(`{"version":1}`),
		"more than it":         write(`{"version":1,"objects":{}} {}`),
		"another field":        write(`{"version":1,"objects":{},"new":1}`),
		"no name":              write(`{"version":1,"objects":{"../a":{"app":` + hash + `,"file":` + hash + `}}}`),
		"no hash":              write(entry(`{"app":"x","file":"x"}`)),
		"no hash of a file":    write(entry(`{"app":` + hash + `,"file":"x"}`)),
		"no hash of an object": write(entry(`{"app":"x","file":` + hash + `}`)),
		"no written hash":      write(entry(`{"app":` + hash + `,"file":` + hash + `,"wrote":{"to":"x"}}`)),
		"no given hash":        write(entry(`{"app":` + hash + `,"file":` + hash + `,"gave":{"to":"x"}}`)),
		"one side":             write(entry(`{"app":` + hash + `}`)),
		"the other side":       write(entry(`{"file":` + hash + `}`)),
		"no half import":       write(entry(`{"file":` + hash + `,"left":"r1"}`)),
		"too large": func(path string) error {
			data, err := os.ReadFile(path)
			return errors.Join(err, os.WriteFile(path, append(data, bytes.Repeat([]byte(" "), maxLedger)...), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b")
			w.must(spoil(w.ledger()))
			w.app.objects["b"] = body("app")

			r := w.called()
			w.want(r, "agree a", "conflict b")
			if !r.NewLedger {
				t.Error("the result does not say that there was no ledger")
			}
			if len(w.app.calls) != 0 {
				t.Errorf("the application was asked %q, want nothing", w.app.calls)
			}
			if r = w.called(); r.NewLedger {
				t.Error("there is no ledger after a pass that writes one")
			}
		})
	}
}

// Everything that a ledger can have is read again as it was written.
func TestEveryEntryIsReadAsItWasWritten(t *testing.T) {
	w := newWorld(t, Options{})
	one, two := HashOf([]byte("one")), HashOf([]byte("two"))
	want := Ledger{
		"same": both(one), "own": {App: one, File: two}, "held": {App: one, File: two, Held: NotListed},
		"about-to-be-written": wrote(both(one), two), "about-to-be-new": wrote(Entry{}, two), "about-to-be-removed": wrote(both(one), gone),
		"written": written(two), "removed": written(gone), "given": gave(both(one), two), "taken": gave(both(one), gone),
		"open": open(both(one)), "part": part(Entry{}), "unfinished": {App: one, File: two, Left: "r1"}, "half-removed": {App: one, Left: "r1"},
	}
	w.must(w.bridge.writeLedger(want))
	got, lost, err := w.bridge.readLedger()
	if err != nil || lost || len(got) != len(want) {
		t.Fatalf("the ledger is %v (lost %t, %v), want %v", got, lost, err, want)
	}
	same := func(a, b *Write) bool { return a == b || (a != nil && b != nil && *a == *b) }
	for id, e := range want {
		have := got[id]
		if !same(have.Wrote, e.Wrote) || !same(have.Gave, e.Gave) {
			t.Errorf("%s was written as %v and %v, want %v and %v", id, have.Wrote, have.Gave, e.Wrote, e.Gave)
		}
		have.Wrote, have.Gave, e.Wrote, e.Gave = nil, nil, nil, nil
		if have != e {
			t.Errorf("%s is %+v, want %+v", id, have, e)
		}
	}
}

// A ledger that is larger than what is read would be a lost one at the next pass.
func TestALedgerThatWouldNotBeReadIsNotWritten(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	large := Ledger{"a": {App: HashOf(nil), File: HashOf(nil), Left: strings.Repeat("r", maxLedger)}}
	if err := w.bridge.writeLedger(large); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a ledger that is too large gives %v, want an error", err)
	}
	if ledger, lost, err := w.bridge.readLedger(); err != nil || lost || len(ledger) != 1 {
		t.Errorf("the ledger from before is %v (lost %t, %v), want it as it was", ledger, lost, err)
	}
}

func TestATornLedgerDoesNotWaitForTheAgent(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.must(os.WriteFile(w.ledger(), nil, 0o600))
	w.app.objects["b"] = body("new")
	w.open(Options{})
	r := w.timed()
	w.want(r, "agree a", "export b")
	if !r.NewLedger {
		t.Error("the result does not say that the ledger was lost")
	}
}

func TestALedgerThatCannotBeReadStopsThePass(t *testing.T) {
	for name, spoil := range map[string]func(string) error{
		"a directory": func(path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o755)) },
		"no right":    func(path string) error { return os.Chmod(path, 0) },
		"a link": func(path string) error {
			return errors.Join(os.Rename(path, path+".old"), os.Symlink(ledgerName+".old", path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			if os.Geteuid() == 0 && name == "no right" {
				t.Skip("root reads everything")
			}
			w := newWorld(t, Options{})
			w.inStep("a")
			w.app.objects["a"] = body("two")
			w.must(spoil(w.ledger()))
			if _, err := w.bridge.Pass(t.Context(), yes); err == nil || !strings.Contains(err.Error(), "ledger") {
				t.Errorf("the pass gives %v, want that the ledger cannot be read", err)
			}
			if w.file("a") != body("one") {
				t.Error("a file was written")
			}
		})
	}
}

// The points at which a pass that writes one file and removes another waits for the disk.
const (
	_ = iota + 1 // the directory of the files, which nothing was written to yet
	theFirstLedger
	itsDirectory
	theFile
	theDirectoryOfTheFiles
	theSecondLedger
	itsDirectoryAgain
)

// The ledger says before the first file is written what is about to be, and after the last what was.
func TestAProcessThatIsKilledWhileItWritesFiles(t *testing.T) {
	for name, at := range map[string]int{
		"before anything":          theFirstLedger,
		"after the ledger":         itsDirectory,
		"before the files":         theFile,
		"after the files":          theDirectoryOfTheFiles,
		"before the second ledger": theSecondLedger,
		"after the second ledger":  itsDirectoryAgain,
	} {
		start := func(t *testing.T) *world {
			w := newWorld(t, Options{})
			w.inStep("a", "b", "c")
			w.app.objects["a"] = body("two")
			delete(w.app.objects, "b")
			w.dieAt(at)
			w.killed(Options{})
			return w
		}
		t.Run(name, func(t *testing.T) {
			w := start(t)
			for range 2 {
				for _, o := range w.called().Outcomes {
					if (o.Do != Export && o.Do != RemoveFile) || o.Err != nil || o.Why != "" {
						t.Errorf("the next pass did %+v", o)
					}
				}
			}
			w.same("a", body("two"))
			w.same("b", "")
			w.want(w.called())
		})
		if at < theDirectoryOfTheFiles {
			continue
		}
		t.Run(name+", and Git goes on", func(t *testing.T) {
			w := start(t)
			w.pull("a", body("three"))
			w.pull("b", body("three"))
			w.want(w.called(), "conflict a: "+string(BothChanged), "conflict b: "+string(RemovedInApp))
			if w.object("a") != body("two") || w.object("b") != "" {
				t.Errorf("the application has %q and %q, want what a person made there", w.object("a"), w.object("b"))
			}
		})
	}
}

// An object that cannot be used has no version that a ledger could have, and one that has something else is lost.
func TestAnObjectThatCannotBeUsedLeavesTheLedgerWhole(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects["a"], w.app.objects["b"] = noObject, body("two")
	w.dieAt(theFile)
	w.killed(Options{})
	r := w.called()
	w.want(r, "export a: error", "export b")
	if r.NewLedger {
		t.Error("the ledger is lost")
	}
}

// Somebody sees in Git what the bridge brought there, and takes it back. That is a change like any other, also when no pass was made in between.
func TestWhatGitTakesBackIsNotWrittenAgain(t *testing.T) {
	for _, restart := range []bool{false, true} {
		w := newWorld(t, Options{})
		w.inStep("a", "b", "c")
		w.app.objects["a"] = body("bad")
		delete(w.app.objects, "b")
		w.want(w.timed(), "export a", "remove the file b")
		w.pull("a", body("one"))
		w.pull("b", body("one"))
		if restart {
			w.open(Options{})
		}
		for range 2 {
			w.want(w.called(), "conflict a: "+string(BothChanged), "conflict b: "+string(RemovedInApp))
		}
		if w.file("a") != body("one") || w.file("b") != body("one") {
			t.Errorf("the files are %q and %q, want them as Git has them", w.file("a"), w.file("b"))
		}
		// The person takes it back in the application as well.
		w.app.objects["a"], w.app.objects["b"] = body("one"), body("one")
		w.want(w.called(), "agree a", "agree b")
		w.want(w.called())
	}
}

func TestNothingIsWrittenWhenTheLedgerCannotBe(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects["a"] = body("two")
	w.pull("b", body("two"))
	w.bridge.toDisk = func(*os.File) error { return errFull }
	r, err := w.bridge.Pass(t.Context(), yes)
	if !errors.Is(err, errFull) || len(r.Outcomes) != 0 {
		t.Errorf("the pass gives %+v and %v, want the error of the disk and nothing done", r, err)
	}
	if w.file("a") != body("one") || w.object("b") != body("one") {
		t.Errorf("the file is %q and the object %q, want both as they were", w.file("a"), w.object("b"))
	}
	w.bridge.toDisk = toDisk
	w.want(w.called(), "export a", "import b")
}

func TestNoCallIsMadeWhenTheLedgerCannotSayWhatItIsAbout(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b", "c")
	w.app.objects["a"] = body("two")
	w.pull("b", body("two"))
	w.unlink("c")
	w.bridge.toDisk = func(f *os.File) error {
		// The export takes two ledgers.
		if data, err := os.ReadFile(w.ledger()); err != nil || strings.Contains(string(data), string(HashOf([]byte(body("two"))))) && w.file("a") == body("two") {
			return errors.Join(errFull, err)
		}
		return toDisk(f)
	}
	r, err := w.bridge.Pass(t.Context(), yes)
	if !errors.Is(err, errFull) || len(w.app.calls) > 0 {
		t.Errorf("the pass gives %v, and the application was asked %q", err, w.app.calls)
	}
	w.want(r, "export a", "import b: full", "remove the object c: full")
	w.answered(r, "2 not as in Git")

	// A person changes the object. Nothing was given to the application, so nothing of it can be there.
	w.app.objects["b"] = body("three")
	w.pull("b", body("one"))
	w.bridge.toDisk = toDisk
	w.want(w.called(), "export b", "remove the object c")
	w.same("a", body("two"))
}

// What a pass was about to do and did not is nothing to remember, but what is held back is.
func TestALedgerThatCannotBeWrittenKeepsWhatIsHeldBack(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects = map[string]string{}
	w.bridge.toDisk = func(*os.File) error { return errFull }
	if _, err := w.bridge.Pass(t.Context(), yes); !errors.Is(err, errFull) {
		t.Errorf("the pass gives %v, want the error of the disk", err)
	}
	w.app.objects["a"], w.app.objects["new"] = body("one"), body("one")
	w.bridge.toDisk = toDisk
	w.want(w.called(), "hold back b: "+string(AppLost), "export new")
}

// What the application did is known for as long as the bridge runs. Nothing more is done before it is in the ledger.
func TestALedgerThatCannotBeWrittenAfterAnImportIsWrittenLater(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.bridge.s.Canonical = asLine
	w.inStep("a", "b", "c")
	w.app.form = own("x")
	big := body(strings.Repeat("x", maxCall/4))
	for i := range 4 {
		w.pull(fmt.Sprint("w", i), big)
	}
	w.unlink("a")
	w.bridge.toDisk = func(f *os.File) error {
		if len(w.app.calls) > 0 {
			return errFull
		}
		return toDisk(f)
	}
	r, err := w.bridge.Pass(t.Context(), yes)
	if !errors.Is(err, errFull) {
		t.Errorf("the pass gives %v, want the error of the disk", err)
	}
	w.want(r, "remove the object a: full", "import w0", "import w1", "import w2", "import w3: full")
	if len(w.app.calls) != 1 {
		t.Errorf("the application was asked %q, want one call", w.app.calls)
	}
	if _, err := w.bridge.Pass(t.Context(), yes); !errors.Is(err, errFull) {
		t.Errorf("the next pass gives %v, want the error of the disk", err)
	}

	// Without what the first call did, the form that the application gave the objects would be a change of a person.
	w.bridge.toDisk = toDisk
	w.want(w.called(), "remove the object a", "import w3")
	w.open(Options{})
	w.bridge.s.Canonical = asLine
	w.want(w.called())
}

// What the driver said is in the ledger before the next call is made ready, which takes a while when there is much to read.
func TestWhatACallDidIsInTheLedgerBeforeTheNextOne(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.form = own("x")
	big := body(strings.Repeat("x", maxCall/4))
	for i := range 5 {
		w.pull(fmt.Sprint("w", i), big)
	}
	w.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
		if id == "w4" && len(w.app.calls) > 0 {
			die()
		}
		return asLine(id, raw)
	}
	w.killed(Options{})
	w.bridge.s.Canonical = asLine
	w.want(w.called(), "import w3", "import w4")
}

// The ledger must not say that a file is there which a loss of power can still take away.
func TestAWrittenFileIsOnTheDiskBeforeTheLedgerSaysSo(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects["a"] = body("two")
	w.want(w.timed(), "export a")

	var order []string
	broken := errors.New("the disk is broken")
	fail := true
	w.bridge.toDisk = func(f *os.File) error {
		name := filepath.Base(f.Name())
		if f.Name() == w.bridge.stateDir.Name() {
			name = stateDir
		}
		order = append(order, strings.SplitAfter(name, ".")[0])
		if fail {
			return broken
		}
		return nil
	}
	before, err := os.ReadFile(w.ledger())
	w.must(err)
	if _, err := w.bridge.Pass(t.Context(), nil); !errors.Is(err, broken) {
		t.Errorf("the pass gives %v, want the error of the disk", err)
	}
	if after, err := os.ReadFile(w.ledger()); err != nil || !bytes.Equal(before, after) || len(order) != 1 {
		t.Errorf("the ledger is %s (%v) after the calls %q, want it as it was", after, err, order)
	}
	fail, order = false, nil
	w.want(w.timed())
	if len(order) != 3 || order[1] != stagedPrefix || order[2] != stateDir || order[0] == stateDir {
		t.Errorf("the order is %q, want the directory of the files, the staged ledger and its directory", order)
	}

	// With nothing to learn the disk is left alone.
	order = nil
	w.want(w.timed())
	if len(order) != 0 {
		t.Errorf("the disk was asked %q for nothing", order)
	}
}
