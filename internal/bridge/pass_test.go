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
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	noCredential = `credential "Elsewhere" is not there`
	atOnce       = "removed together with more others"
	exportA      = "export a"
	importA      = "import a: "
)

func TestAnObjectGoesToItsFileAndAFileToTheApplication(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"] = `{"v": "one"}`
	w.pull("b", body("two"))

	w.want(w.called(), "export a", "import b")
	if got := w.file("a"); got != body("one") {
		t.Errorf("the file is %q, want the canonical form %q", got, body("one"))
	}
	w.same("b", body("two"))
	w.want(w.called())

	w.app.objects["a"] = body("three")
	w.pull("b", body("four"))
	w.want(w.called(), "export a", "import b")
	w.same("a", body("three"))
	w.same("b", body("four"))
	w.want(w.called())
}

func TestAFileInAnotherFormIsTheSameObject(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.pull("a", "{\n  \"v\":   \"one\"\n}")
	w.want(w.called())
	if len(w.app.calls) != 0 {
		t.Errorf("the application was asked %q, want nothing", w.app.calls)
	}
}

func TestAConflictWritesNothingAndTheHookFails(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["a"] = body("app")
	w.pull("a", body("git"))

	for range 2 {
		r := w.called()
		w.want(r, "conflict a: "+string(BothChanged))
		w.answered(r, "a: "+string(BothChanged))
	}
	if w.object("a") != body("app") || w.file("a") != body("git") {
		t.Errorf("the sides are %q and %q after a conflict", w.object("a"), w.file("a"))
	}

	// A person puts the version of the application into Git.
	w.pull("a", body("app"))
	r := w.called()
	w.want(r, "agree a")
	w.answered(r)
}

func TestASideThatWinsIsFollowedAndTheReasonIsKept(t *testing.T) {
	for wins, want := range map[Winner]string{GitWins: "import a", AppWins: exportA} {
		t.Run(string(wins), func(t *testing.T) {
			w := newWorld(t, Options{OnConflict: wins})
			w.inStep("a")
			w.app.objects["a"] = body("app")
			w.pull("a", body("git"))
			r := w.called()
			w.want(r, want+": "+string(BothChanged))
			w.answered(r)
			w.same("a", body(string(wins)))
			w.want(w.called())
		})
	}
}

// A pull that writes the file between the reading and the export is not written over.
func TestAPullBetweenTheReadingAndTheExportIsNotWrittenOver(t *testing.T) {
	for _, c := range []struct {
		name      string
		meanwhile func(w *world)
		file      string
	}{
		{name: "a new version", meanwhile: func(w *world) { w.pull("a", body("git")) }, file: body("git")},
		{name: "a removal", meanwhile: func(w *world) { w.unlink("a") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a")
			w.app.objects["a"] = body("app")
			w.want(w.during(func() { c.meanwhile(w) }), "wait a: "+string(FileMoving))
			if got := w.file("a"); got != c.file {
				t.Errorf("the file is %q, want %q", got, c.file)
			}
			w.want(w.called(), "conflict a")
		})
	}
}

func TestAFileThatAppearsBeforeTheExportOfANewObjectIsNotWrittenOver(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"] = body("app")
	w.want(w.during(func() { w.pull("a", body("git")) }), "wait a")
	if got := w.file("a"); got != body("git") {
		t.Errorf("the file is %q, want the one of the pull", got)
	}
}

func TestAFileThatChangesBeforeItsRemovalStays(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	delete(w.app.objects, "a")
	w.want(w.during(func() { w.pull("a", body("git")) }), "wait a")
	if got := w.file("a"); got != body("git") {
		t.Errorf("the file is %q, want the one of the pull", got)
	}
}

func TestAFileThatChangesBeforeItsImportWaits(t *testing.T) {
	w := newWorld(t, Options{})
	w.pull("a", body("one"))
	r := w.during(func() { w.pull("a", body("two")) })
	w.want(r, "wait a")
	w.answered(r, string(FileMoving))
	if len(w.app.objects) != 0 {
		t.Errorf("the application got %v, want nothing", w.app.objects)
	}
}

func TestAFileThatComesBackBeforeItsObjectIsRemovedKeepsIt(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b")
	w.unlink("a")
	w.want(w.during(func() { w.pull("a", body("git")) }), "wait a")
	if w.object("a") != body("one") {
		t.Error("the object is removed, and its file is there")
	}
}

// A pull that was under way when the bridge wrote a file can write over it: Git looks at the files before it writes the first of them. What the application
// has was never in a commit then, so it is a conflict and not an old version.
func TestAPullThatWritesOverAnExportIsAConflict(t *testing.T) {
	for _, c := range []struct {
		name   string
		edit   func(w *world)
		done   string
		pull   func(w *world)
		reason Why
		app    string
	}{
		{
			name: "a changed object", done: exportA, app: body("app"), reason: BothChanged,
			edit: func(w *world) { w.app.objects["a"] = body("app") },
			pull: func(w *world) { w.pull("a", body("git")) },
		},
		{
			name: "a changed object, and the pull removes its file", done: exportA, app: body("app"), reason: RemovedInGit,
			edit: func(w *world) { w.app.objects["a"] = body("app") },
			pull: func(w *world) { w.unlink("a") },
		},
		{
			name: "a new object", done: "export new", app: body("one"), reason: BothChanged,
			edit: func(w *world) { w.app.objects["new"] = body("app") },
			pull: func(w *world) { w.pull("new", body("git")) },
		},
		{
			name: "a removed object", done: "remove the file a", reason: RemovedInApp,
			edit: func(w *world) { delete(w.app.objects, "a") },
			pull: func(w *world) { w.pull("a", body("git")) },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, restart := range []bool{false, true} {
				w := newWorld(t, Options{RemoveObjects: true})
				w.inStep("a", "b")
				c.edit(w)
				w.want(w.timed(), c.done)
				c.pull(w)
				if restart {
					w.open(Options{RemoveObjects: true})
				}
				r := w.called()
				w.want(r, "conflict "+strings.Fields(c.done)[len(strings.Fields(c.done))-1]+": "+string(c.reason))
				w.answered(r, string(c.reason))
				if w.object("a") != c.app {
					t.Errorf("the application has %q, want %q", w.object("a"), c.app)
				}
			}
		})
	}
}

// notMade has passes that do not make the export of a.
var notMade = map[string]func(w *world){
	"the file changes meanwhile": func(w *world) {
		w.want(w.during(func() { w.pull("a", body("git again")) }), "wait a: "+string(FileMoving))
	},
	"the file cannot be written": func(w *world) {
		w.bridge.toDisk = fullFor(body("app"))
		w.want(w.called(), "export a: the disk is full")
	},
	"the ledger cannot be written": func(w *world) {
		w.bridge.toDisk = func(*os.File) error { return errFull }
		if _, err := w.bridge.Pass(w.t.Context(), yes); !errors.Is(err, errFull) {
			w.t.Errorf("the pass gives %v, want the error of the disk", err)
		}
	},
}

// Nothing of an export that was not made can be in the file, whatever is found there next.
func TestAnExportThatIsNotMadeLeavesNoConflict(t *testing.T) {
	for name, pass := range notMade {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b")
			w.app.objects["a"] = body("app")
			pass(w)
			w.bridge.toDisk = toDisk
			w.pull("a", body("git"))
			w.want(w.called(), "conflict a: "+string(BothChanged))
			w.pull("a", body("one"))
			w.want(w.called(), "export a")
			w.same("a", body("app"))
		})
	}
}

// Nor does it change what was known of the object: it was a conflict before, and is one after.
func TestAnExportThatIsNotMadeLeavesTheConflict(t *testing.T) {
	for name, pass := range notMade {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{OnConflict: AppWins, RemoveObjects: true})
			w.inStep("a", "b")
			w.app.objects["a"] = body("app")
			w.want(w.timed(), "export a")
			// A pull that was under way writes over it. The application wins, but not in this pass.
			w.pull("a", body("git"))
			pass(w)
			w.bridge.toDisk = toDisk
			w.unlink("a")
			w.want(w.called(), "export a: "+string(RemovedInGit))
			w.same("a", body("app"))
		})
	}
}

// What the bridge wrote is what both sides have once it was seen, and a change of either is one again.
func TestAfterAnExportEitherSideGoesOn(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["a"] = body("app")
	w.want(w.timed(), "export a")
	w.want(w.timed())
	w.pull("a", body("git"))
	w.want(w.called(), "import a")
	w.same("a", body("git"))

	// A person takes the change back before the bridge has seen its own file again.
	w.app.objects["a"] = body("app")
	w.want(w.timed(), "export a")
	w.app.objects["a"] = body("git")
	w.want(w.timed(), "export a")
	w.same("a", body("git"))
	w.want(w.timed())
}

// The file was made by the pass before, so nobody has seen it gone twice.
func TestAFileThatIsGoneForAMomentAfterItsExportWaits(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("b")
	w.app.objects["a"] = body("one")
	w.want(w.timed(), "export a")
	w.unlink("a")
	w.app.objects["a"] = body("two")
	delete(w.app.objects, "b")
	w.want(w.timed(), "wait a: "+string(FileMoving), "remove the file b")
}

func TestAnApplicationThatDoesNotAnswerRemovesNoFile(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects = map[string]string{"a": body("one")}
	w.app.listing = errors.New("connection refused")
	if _, err := w.bridge.Pass(t.Context(), yes); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("the pass gives %v, want the error of the application", err)
	}
	if w.file("a") == "" || w.file("b") == "" {
		t.Error("a file is gone")
	}
}

// A new database looks as if everything had been removed, also once there is an object in it again.
func TestAnApplicationThatLostEverythingRemovesNoFile(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.objects = map[string]string{}
	for range 2 {
		r := w.called()
		w.want(r, "hold back a: "+string(AppLost), "hold back b: "+string(AppLost))
		w.answered(r, "2 not as in Git", string(AppLost))
	}
	w.app.objects["new"] = body("new")
	w.want(w.called(), "hold back a", "hold back b", "export new")
	w.want(w.called(), "hold back a", "hold back b")
	w.open(Options{})
	w.want(w.timed(), "hold back a", "hold back b")
	if w.file("a") == "" || w.file("b") == "" {
		t.Error("a file is gone")
	}
}

func TestAnObjectThatIsRemovedInTheApplicationLosesItsFile(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	delete(w.app.objects, "a")
	w.want(w.timed(), "remove the file a")
	if w.file("a") != "" {
		t.Error("the file is still there")
	}
	w.want(w.timed())
}

func TestAnObjectThatIsGoneOnBothSidesIsForgotten(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	delete(w.app.objects, "a")
	w.unlink("a")
	w.want(w.called(), "forget a")
	if ledger, _, err := w.bridge.readLedger(); err != nil || len(ledger) != 1 {
		t.Errorf("the ledger is %v (%v), want b alone", ledger, err)
	}
	w.want(w.called())
}

// What the driver removed is known to be gone. Somebody who brings it back makes a new object.
func TestAnObjectThatIsBackAfterItsRemovalIsNew(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b")
	w.unlink("a")
	w.want(w.called(), "remove the object a")
	w.app.objects["a"] = body("back")
	w.want(w.called(), "export a")
	w.same("a", body("back"))
}

func TestAFileThatIsRemovedInGitLeavesTheObjectUnlessItIsAskedFor(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.unlink("a")
	r := w.called()
	w.want(r, "keep a")
	w.answered(r)

	w.open(Options{RemoveObjects: true})
	w.want(w.timed(), "wait a: "+string(FileMoving))
	w.want(w.timed(), "wait a: "+string(NotAsked))
	w.want(w.called(), "remove the object a")
	if w.object("a") != "" {
		t.Error("the object is still there")
	}
	w.want(w.called())
}

func TestARemovalInTheApplicationThatFailsOrIsHeldBackFailsTheHook(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true, MaxRemovals: 1})
	w.inStep("a", "b", "c")
	w.unlink("a")
	w.app.refused["a"] = errors.New("it is published")
	r := w.called()
	w.want(r, "remove the object a: it is published")
	w.answered(r, "a: it is published")
	w.unlink("b")
	r = w.called()
	w.want(r, "hold back a: "+atOnce, "hold back b: "+atOnce)
	w.answered(r, "2 not as in Git", atOnce)
}

// A call can write an object and then fail. What the application has then was made by the bridge, and nobody changed it.
func TestAnImportThatTheApplicationTookHalfwayIsMadeAgain(t *testing.T) {
	for _, o := range []Options{{}, {OnConflict: GitWins}, {OnConflict: AppWins}} {
		for _, start := range []string{"new", "changed"} {
			t.Run(start+", wins "+string(o.OnConflict), func(t *testing.T) {
				w := newWorld(t, o)
				w.inStep("other")
				if start == "changed" {
					w.inStep("a")
				}
				w.pull("a", body("git"))
				w.app.halfway["a"] = errors.New(noCredential)
				for i := range 4 {
					r := w.called()
					w.want(r, "import a: "+noCredential)
					w.answered(r, "1 not as in Git: a: "+noCredential)
					if w.object("a") != half(body("git")) || w.file("a") != body("git") {
						t.Fatalf("the application has %q and the file is %q", w.object("a"), w.file("a"))
					}
					if i == 1 {
						w.open(o)
					}
				}
				delete(w.app.halfway, "a")
				r := w.called()
				w.want(r, "import a")
				w.answered(r)
				w.same("a", body("git"))
				w.want(w.called())
			})
		}
	}
}

// A workflow of n8n is saved, and its credential is not there, so it is not published. The edit that this leaves was made by the bridge. When Git takes
// the version back, both sides are the same, and the edit still has to go: a person would find it, and the next change from Git would be in conflict with it.
func TestAnEditThatACallLeftIsNotTheOneOfAPerson(t *testing.T) {
	for _, o := range []Options{{}, {OnConflict: GitWins}, {OnConflict: AppWins}} {
		t.Run("wins "+string(o.OnConflict), func(t *testing.T) {
			w := newWorld(t, o)
			w.app.drafting = true
			w.inStep("a", "b")
			w.pull("a", body("two"))
			w.app.halfway["a"] = errors.New(noCredential)
			w.want(w.called(), importA+noCredential)
			w.pull("a", body("one"))
			w.want(w.called(), importA+noCredential)
			delete(w.app.halfway, "a")
			w.want(w.called(), "import a")
			if w.app.edited["a"] {
				t.Error("the edit that the call left is still there")
			}
			w.same("a", body("one"))
			w.want(w.called())
		})
	}
}

// The call that is to clear what an earlier one left brings the version that is there already. That it is there does not say that the call was made.
func TestACallThatClearsAnEditIsMadeAgainUntilItWasMade(t *testing.T) {
	for name, fails := range map[string]func(m *memory, fails bool){
		"the driver does not start": func(m *memory, fails bool) {
			m.putting = nil
			if fails {
				m.putting = errors.New("it does not start")
			}
		},
		"the driver does not say anything of it": func(m *memory, fails bool) { m.silent["a"] = fails },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.app.drafting = true
			w.inStep("a", "b")
			w.pull("a", body("two"))
			w.app.halfway["a"] = errors.New(noCredential)
			w.want(w.called(), importA+noCredential)
			w.pull("a", body("one"))
			delete(w.app.halfway, "a")
			fails(w.app, true)
			for range 2 {
				if r := w.called(); len(r.Outcomes) != 1 || r.Outcomes[0].Do != Import || r.Outcomes[0].Err == nil {
					t.Fatalf("the pass did %+v, want an import that failed", r.Outcomes)
				}
			}
			fails(w.app, false)
			w.want(w.called(), "import a")
			if w.app.edited["a"] {
				t.Error("the edit that the call left is still there")
			}
			w.want(w.called())
		})
	}
}

// Git wins over a version of a person, and the call that is to bring the one of Git fails. What the application has is still the version of the person.
func TestTheVersionOfAPersonIsNotTakenForWhatACallLeft(t *testing.T) {
	for wins, want := range map[Winner]string{
		GitWins: "import a: " + string(BothChanged),
		Nobody:  "conflict a: " + string(BothChanged),
		AppWins: "export a: " + string(BothChanged),
	} {
		t.Run("then wins "+string(wins), func(t *testing.T) {
			w := newWorld(t, Options{OnConflict: GitWins})
			w.app.drafting = true
			w.inStep("a", "b")
			w.app.objects["a"] = body("app")
			w.pull("a", body("git"))
			w.app.halfway["a"] = errors.New(noCredential)
			w.want(w.called(), importA+noCredential)
			delete(w.app.halfway, "a")
			w.open(Options{OnConflict: wins})
			w.want(w.called(), want)
			if wins == AppWins {
				// The edit that the call left goes too.
				w.want(w.called(), "import a")
				w.same("a", body("app"))
			}
			if wins != Nobody && w.app.edited["a"] {
				t.Error("the edit that the call left is still there")
			}
		})
	}
}

// The bridge exported a version of a person, and Git wrote another one over it that did not have it. That is still so after a call that failed.
func TestACallThatFailedHalfwayEndsNoConflict(t *testing.T) {
	w := newWorld(t, Options{OnConflict: GitWins})
	w.app.drafting = true
	w.inStep("a", "b")
	w.app.objects["a"] = body("app")
	w.want(w.called(), "export a")
	w.pull("a", body("git"))
	w.app.halfway["a"] = errors.New(noCredential)
	w.want(w.called(), importA+noCredential)
	w.open(Options{})
	w.want(w.called(), "conflict a: "+string(BothChanged))
}

// A call can fail once the application has all of the object, as when it does not start what it was given.
func TestACallThatFailedIsMadeAgainAlsoWhenBothSidesAreTheSame(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.bridge.s.App = &odd{w.app, func(_ string, r *Reply) { r.Err = errors.New("it does not start") }}
	w.pull("a", body("git"))
	for range 2 {
		r := w.called()
		w.want(r, "import a: it does not start")
		w.answered(r, "a: it does not start")
	}
	w.bridge.s.App = w.app
	w.want(w.called(), "import a")
	w.want(w.called())
	w.same("a", body("git"))
}

func TestWhatAPersonDoesAfterAHalfImportIsTheirs(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(w *world)
		want string
	}{
		{name: "finishes it", edit: func(w *world) { w.app.objects["a"] = body("git") }, want: "agree a"},
		{name: "changes it", edit: func(w *world) { w.app.objects["a"] = body("app") }, want: "conflict a: " + string(BothChanged)},
		{name: "edits it", edit: func(w *world) { w.app.edited["a"] = true }, want: "conflict a: " + string(UnpublishedEdit)},
		{name: "removes it", edit: func(w *world) { delete(w.app.objects, "a") }, want: "conflict a: " + string(RemovedInApp)},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b")
			w.pull("a", body("git"))
			w.app.halfway["a"] = errors.New(noCredential)
			w.want(w.called(), "import a: "+noCredential)
			c.edit(w)
			w.want(w.called(), c.want)
		})
	}
}

func TestARemovalThatTheApplicationDidHalfwayIsMadeAgain(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b")
	w.unlink("a")
	w.app.halfway["a"] = errors.New("it could not be archived")
	for range 2 {
		r := w.called()
		w.want(r, "remove the object a: it could not be archived")
		w.answered(r, "it could not be archived")
	}
	if w.file("a") != "" {
		t.Errorf("the file is back: %q", w.file("a"))
	}
	delete(w.app.halfway, "a")
	w.want(w.called(), "remove the object a")
	w.want(w.called())
}

func TestAnImportThatIsRefusedIsTriedAgainAndFailsTheHook(t *testing.T) {
	w := newWorld(t, Options{})
	w.pull("a", body("one"))
	w.pull("b", body("two"))
	w.app.refused["a"] = errors.New(noCredential)
	r := w.called()
	w.want(r, "import a: "+noCredential, "import b")
	if err := r.Answer(); err == nil || err.Error() != "1 not as in Git: a: "+noCredential {
		t.Errorf("the hook is answered %v, want the reason of a alone", err)
	}
	if len(w.app.calls) != 1 || w.app.calls[0] != "put a b" {
		t.Errorf("the application was asked %q, want one call for both", w.app.calls)
	}
	delete(w.app.refused, "a")
	r = w.called()
	w.want(r, "import a")
	w.answered(r)
}

// The application was asked and wrote nothing, so what is there next is the work of a person.
func TestAnImportThatIsRefusedLeavesNoTrace(t *testing.T) {
	w := newWorld(t, Options{OnConflict: AppWins})
	w.inStep("a")
	w.pull("a", body("git"))
	w.app.refused["a"] = errors.New(noCredential)
	w.want(w.called(), "import a: "+noCredential)
	w.app.objects["a"] = body("app")
	w.want(w.called(), "export a: "+string(BothChanged))
	w.same("a", body("app"))
}

// An import that failed is not tried again for a while, and one that went well is made again as soon as it has to be: here a person starts over.
func TestOnlyAnImportThatFailedRests(t *testing.T) {
	w := newWorld(t, Options{OnConflict: GitWins})
	w.pull("a", body("git"))
	w.want(w.called(), "import a")
	w.app.objects["a"] = body("app")
	w.must(os.Remove(w.ledger()))
	w.want(w.timed(), "import a: "+string(BothChanged))
	w.same("a", body("git"))
}

func TestACallThatFailsAsAWholeFailsEachObject(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b", "c")
	w.unlink("a")
	w.pull("b", body("two"))
	w.pull("d", body("two"))
	w.app.putting, w.app.removing = errors.New("the driver was killed"), errors.New("the driver was killed again")
	w.want(w.called(), "remove the object a: killed again", "import b: the driver was killed", "import d: the driver was killed")
	w.app.putting, w.app.removing = nil, nil
	w.want(w.called(), "remove the object a", "import b", "import d")
}

// An n8n that finds nothing to import in a file ends as if all were well.
func TestAnObjectThatTheDriverSaysNothingOfIsNotDone(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b", "c")
	w.pull("a", body("git"))
	w.unlink("b")
	w.pull("new", body("git"))
	w.app.silent["a"], w.app.silent["b"], w.app.silent["new"] = true, true, true
	for range 2 {
		r := w.called()
		w.want(r, "import a: the driver", "remove the object b: the driver", "import new: the driver")
		w.answered(r, "3 not as in Git")
	}
	if w.file("a") != body("git") || w.file("new") != body("git") || w.file("b") != "" {
		t.Errorf("the files are %q, %q and %q, want them as in Git", w.file("a"), w.file("new"), w.file("b"))
	}
}

// wordless is an application whose driver does all of it and says nothing.
type wordless struct{ *memory }

func (m wordless) Put(ctx context.Context, changes []Change) (map[string]Reply, error) {
	_, _ = m.memory.Put(ctx, changes)
	return nil, nil
}

// What such a driver wrote is found at the next look, also when Git went on by then.
func TestWhatADriverWroteAndSaysNothingOfIsNoWorkOfAPerson(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.bridge.s.App = wordless{w.app}
	w.pull("a", body("two"))
	w.want(w.called(), "import a: the driver did not say")
	w.bridge.s.App = w.app
	w.pull("a", body("three"))
	w.want(w.called(), "import a")
	w.same("a", body("three"))
}

// odd is an application whose replies are changed on the way.
type odd struct {
	*memory
	change func(id string, r *Reply)
}

func (o *odd) Put(ctx context.Context, changes []Change) (map[string]Reply, error) {
	replies, err := o.memory.Put(ctx, changes)
	for id, r := range replies {
		o.change(id, &r)
		replies[id] = r
	}
	return replies, err
}

func (o *odd) Remove(ctx context.Context, changes []Change) (map[string]Reply, error) {
	now := Listed{ID: "b", Body: []byte(body("one")), Revision: "r"}
	replies, err := o.memory.Remove(ctx, changes)
	return map[string]Reply{"b": {Now: &now, Err: replies["b"].Err}}, err
}

// A reply that cannot be right counts as a failure, and what became of the object is not known.
func TestAReplyThatCannotBeRightIsAnError(t *testing.T) {
	for name, change := range map[string]func(id string, r *Reply){
		"done, and nothing of what is there now": func(_ string, r *Reply) { r.Now = nil },
		"another ID":                             func(_ string, r *Reply) { r.Now.ID = "x" },
		"no revision":                            func(_ string, r *Reply) { r.Now.Revision = "" },
		"no object":                              func(_ string, r *Reply) { r.Now.Body = []byte(noObject) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b", "c")
			w.app.form = own("x")
			w.bridge.s.App = &odd{w.app, change}
			w.pull("a", body("git"))
			w.pull("new", body("git"))
			r := w.called()
			w.want(r, "import a: error", "import new: error")
			w.answered(r, "a: ", "new: ")
			w.bridge.s.App = w.app
			w.want(w.called(), "conflict a: "+string(CutOff), "conflict new: "+string(CutOff))
		})
	}

	// The driver says why it failed, and that is what a person needs to know, whatever else is wrong with the reply.
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.halfway["a"] = errors.New(noCredential)
	w.bridge.s.App = &odd{w.app, func(_ string, r *Reply) { r.Now.Revision = "" }}
	w.pull("a", body("two"))
	w.want(w.called(), importA+noCredential)
}

// archive is an application that puts an object away when it is to remove it, and still lists it.
type archive struct{ *memory }

func (m archive) Remove(_ context.Context, changes []Change) (map[string]Reply, error) {
	replies := map[string]Reply{}
	for _, c := range changes {
		m.objects[c.ID] = half(m.objects[c.ID])
		m.saved[c.ID]++
		now := m.listed(c.ID)
		replies[c.ID] = Reply{Now: &now}
	}
	return replies, nil
}

func TestARemovalThatLeavesTheObjectThereIsMadeAgain(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b")
	w.bridge.s.App = archive{w.app}
	w.unlink("b")
	for range 2 {
		w.want(w.called(), "remove the object b: still has it")
	}
	w.bridge.s.App = w.app
	w.want(w.called(), "remove the object b")
	w.want(w.called())
}

// An import takes seconds, and the process can be killed in the middle of it. Whether the application has the object is seen at the next pass, and then
// it goes on from what Git has.
func TestAProcessThatIsKilledDuringACall(t *testing.T) {
	const given = "two"
	for _, before := range []bool{true, false} {
		for _, git := range []string{"one", given, "three", ""} {
			t.Run(fmt.Sprintf("Git has %q then, and the call did nothing: %t", git, before), func(t *testing.T) {
				for _, first := range []string{given, ""} {
					w := newWorld(t, Options{RemoveObjects: true})
					w.inStep("a", "b", "c")
					put := func(value string) {
						if value != "" {
							w.pull("a", body(value))
						} else if w.file("a") != "" {
							w.unlink("a")
						}
					}
					put(first)
					w.bridge.s.App = mortal{w.app, before}
					w.killed(Options{RemoveObjects: true})
					put(git)
					w.answered(w.called())
					want := ""
					if git != "" {
						want = body(git)
					}
					w.same("a", want)
					w.want(w.called())
				}
			})
		}
	}
}

// What a call left behind when it was cut off can be a part of an object. It never goes to Git, and nothing is written over it unless Git wins.
func TestWhatACallLeftIsNotTakenForTheWorkOfAPerson(t *testing.T) {
	left := half(body("two"))
	for _, git := range []string{"one", "two", "three"} {
		for _, wins := range []Winner{Nobody, AppWins, GitWins} {
			t.Run(fmt.Sprintf("Git has %s, wins %q", git, wins), func(t *testing.T) {
				o := Options{OnConflict: wins}
				w := newWorld(t, o)
				w.inStep("a", "b")
				w.app.halfway["a"], w.app.halfway["new"] = errors.New(noCredential), errors.New(noCredential)
				w.pull("a", body("two"))
				w.pull("new", body("two"))
				w.bridge.s.App = mortal{memory: w.app}
				w.killed(o)
				delete(w.app.halfway, "a")
				delete(w.app.halfway, "new")
				w.pull("a", body(git))
				w.pull("new", body(git))
				if wins == GitWins {
					w.want(w.called(), "import a: "+string(CutOff), "import new: "+string(CutOff))
					w.same("a", body(git))
					w.same("new", body(git))
					w.want(w.called())
					return
				}
				for range 2 {
					r := w.called()
					w.want(r, "conflict a: "+string(CutOff), "conflict new: "+string(CutOff))
					w.answered(r, "2 not as in Git", string(CutOff))
					if w.object("a") != left || w.file("a") != body(git) || w.object("new") != left || w.file("new") != body(git) {
						t.Fatalf("the application has %q and the file is %q", w.object("a"), w.file("a"))
					}
				}
				w.app.objects["a"], w.app.objects["new"] = body(git), body(git)
				w.answered(w.called())
				w.want(w.called())
				w.same("a", body(git))
			})
		}
	}
}

// mute is an application that does what it is asked, and whose driver is killed before it can say so.
type mute struct{ *memory }

func (m mute) Put(ctx context.Context, changes []Change) (map[string]Reply, error) {
	_, _ = m.memory.Put(ctx, changes)
	return nil, errors.New("the driver took too long")
}

func (m mute) Remove(ctx context.Context, changes []Change) (map[string]Reply, error) {
	_, _ = m.memory.Remove(ctx, changes)
	return nil, errors.New("the driver took too long")
}

func TestWhatACallDidIsSeenWhenItsReplyIsLost(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b", "c")
	w.bridge.s.App = mute{w.app}
	w.pull("a", body("bad"))
	w.unlink("b")
	r := w.called()
	w.want(r, "import a: took too long", "remove the object b: took too long")
	w.answered(r, "2 not as in Git")
	w.bridge.s.App = w.app
	r = w.called()
	w.want(r)
	w.answered(r)

	// Git takes both back.
	w.pull("a", body("one"))
	w.pull("b", body("one"))
	w.want(w.called(), "import a", "import b")
	w.same("a", body("one"))
	w.same("b", body("one"))
}

func TestAListThatCannotBeRightIsNotPlannedFrom(t *testing.T) {
	for word, change := range map[string]func([]Listed) []Listed{
		"twice":    func(l []Listed) []Listed { return append(l, l...) },
		"revision": func(l []Listed) []Listed { l[0].Revision = ""; return l },
	} {
		w := newWorld(t, Options{})
		w.bridge.s.App = oddList{w.app, change}
		w.app.objects["a"] = body("one")
		if _, err := w.bridge.Pass(t.Context(), yes); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("the pass gives %v, want an error with %q", err, word)
		}
	}
}

type oddList struct {
	*memory
	change func([]Listed) []Listed
}

func (o oddList) List(ctx context.Context) ([]Listed, error) {
	l, err := o.memory.List(ctx)
	return o.change(l), err
}

// The application took the object, and its list does not show it, as an archived workflow. Nobody removed it.
func TestAnImportThatTheListDoesNotShowKeepsItsFile(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("b")
	w.pull("a", body("one"))
	w.app.unlisted["a"] = true
	w.want(w.called(), "import a")
	for range 2 {
		r := w.called()
		w.want(r, "hold back a: "+string(NotListed))
		w.answered(r, string(NotListed))
	}
	if w.file("a") != body("one") {
		t.Errorf("the file is %q, want the one from Git", w.file("a"))
	}
	delete(w.app.unlisted, "a")
	w.want(w.called())
	delete(w.app.objects, "a")
	w.want(w.called(), "remove the file a")
}

// The agent can pull again before a pass has seen what the last one imported.
func TestAnImportThatGitTakesBackBeforeItWasSeenIsRemoved(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("b")
	w.pull("a", body("one"))
	w.want(w.called(), "import a")
	w.unlink("a")
	w.want(w.called(), "remove the object a")
	w.want(w.called())
}

// own is a form of an application of its own: it adds a field to each object that it takes.
func own(field string) func(string) string {
	return func(content string) string { return strings.Replace(content, "}", fmt.Sprintf(",%q:true}", field), 1) }
}

func TestAnApplicationThatWritesAnObjectInAFormOfItsOwnSettles(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.form = own("x")
	w.pull("a", body("one"))
	w.want(w.called(), "import a")
	w.want(w.called())
	w.want(w.timed())
	if w.file("a") != body("one") {
		t.Errorf("the file is %q, and nobody changed anything", w.file("a"))
	}
	w.pull("a", body("two"))
	w.want(w.called(), "import a")
	w.app.objects["a"] = `{"v":"three","x":true}`
	w.want(w.called(), "export a")
	w.want(w.called())
}

// Two instances that each have a form of their own, as two versions of the application, and one repository between them.
func TestTwoApplicationsWithFormsOfTheirOwnSettle(t *testing.T) {
	one, two := newWorld(t, Options{}), newWorld(t, Options{})
	one.app.form, two.app.form = own("x"), own("y")
	sync := func(from, to *world) (moved bool) {
		if from.file("a") == to.file("a") {
			return false
		}
		to.pull("a", from.file("a"))
		to.called()
		return true
	}
	one.called()
	two.called()
	one.app.objects["a"] = `{"v":"one","x":true}`
	commits := 0
	for round := range 10 {
		if round == 5 {
			two.app.objects["a"] = `{"v":"two","y":true}`
		}
		one.timed()
		if sync(one, two) {
			commits++
		}
		two.timed()
		if sync(two, one) {
			commits++
		}
	}
	if commits != 2 {
		t.Errorf("%d commits for one new object and one change of it, want 2", commits)
	}
	if !strings.Contains(one.object("a"), "two") || !strings.Contains(two.object("a"), "two") {
		t.Errorf("the applications have %q and %q, want the last change in both", one.object("a"), two.object("a"))
	}
}

func TestOnTheTimerAFileCountsAtTheSecondLook(t *testing.T) {
	w := newWorld(t, Options{})
	w.called()
	w.pull("a", body("one"))
	w.want(w.timed(), "wait a")
	w.pull("a", body("two"))
	w.want(w.timed(), "wait a")
	w.want(w.timed(), "import a")
	w.same("a", body("two"))
}

// A pass that is asked for a moment after another is no second look at a file, when the agent did not wait for it.
func TestTwoPassesInAMomentAreNoTwoLooks(t *testing.T) {
	w := newWorld(t, Options{})
	w.called()
	w.pull("a", body("half"))
	w.want(w.timed(), "wait a")
	r, err := w.bridge.Pass(t.Context(), func() bool { return false })
	w.must(err)
	w.want(r, "wait a")
}

func TestAnUnpublishedEditIsReportedAndStays(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.edited["a"] = true
	w.pull("a", body("git"))
	r := w.called()
	w.want(r, "conflict a: "+string(UnpublishedEdit))
	w.answered(r, string(UnpublishedEdit))
	if w.object("a") != body("one") {
		t.Errorf("the object is %q", w.object("a"))
	}
}

// One call has to fit into the memory of the bridge, and of the driver.
func TestOneCallTakesOnlySoMuch(t *testing.T) {
	w := newWorld(t, Options{})
	w.bridge.s.Canonical = asLine
	big := body(strings.Repeat("x", maxCall/4))
	for i := range 5 {
		w.pull(fmt.Sprint("w", i), big)
	}
	w.want(w.called(), "import w0", "import w1", "import w2", "import w3", "import w4")
	if want := []string{"put w0 w1 w2", "put w3 w4"}; strings.Join(w.app.calls, ",") != strings.Join(want, ",") {
		t.Errorf("the application was asked %q, want %q", w.app.calls, want)
	}
	w.want(w.called())
}

func TestAnAnswerNamesAFewObjectsAndTheNumberOfTheRest(t *testing.T) {
	// Of a text that is too long only whole letters are left.
	if got := (Result{Outcomes: []Outcome{{Action: Action{ID: "a", Do: Import}, Err: errors.New("x" + strings.Repeat("é", maxReason))}}}).Answer().Error(); !utf8.ValidString(got) {
		t.Errorf("the answer is no text: %q", got)
	}
	why := errors.New(strings.Repeat("long ", 1000))
	name := strings.Repeat("\x01", 255)
	one := Result{Outcomes: []Outcome{{Action: Action{ID: name, Do: Import}, Err: why}}}
	if got := one.Answer().Error(); len(got) > maxAnswer || !strings.Contains(got, `1 not as in Git: "\x01`) || !strings.Contains(got, ": long") {
		t.Errorf("the answer about one object has %d bytes, want at most %d, and no byte of its name that is not printed: %s", len(got), maxAnswer, got)
	}
	var r Result
	for i := range 40 {
		r.Outcomes = append(r.Outcomes, Outcome{Action: Action{ID: fmt.Sprintf("w%02d", i), Do: Import}, Err: why})
	}
	got := r.Answer().Error()
	if len(got) > maxAnswer || !strings.Contains(got, "w00") || !strings.Contains(got, "40 not") || !strings.Contains(got, " more") {
		t.Errorf("the answer has %d bytes, want at most %d, the first object and how many there are: %s", len(got), maxAnswer, got)
	}
	for n := range maxReason {
		for i := range r.Outcomes {
			r.Outcomes[i].Err = errors.New(strings.Repeat("x", n+1))
		}
		if got := r.Answer().Error(); len(got) > maxAnswer {
			t.Errorf("with reasons of %d bytes the answer has %d, want at most %d", n+1, len(got), maxAnswer)
		}
	}
}

// To bring an object into its form is most of the work of a pass, and at most passes nothing changed.
func TestOnlyATextThatIsNewIsBroughtIntoItsForm(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	var brought []string
	w.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
		brought = append(brought, id)
		return canonical(id, raw)
	}
	w.inStep("a", "b", "c")
	did := func(why string, want ...string) {
		t.Helper()
		slices.Sort(brought)
		if brought = slices.Compact(brought); !slices.Equal(brought, want) {
			t.Errorf("%s: %q were brought into their form, want %q", why, brought, want)
		}
		brought = nil
	}
	brought = nil
	w.want(w.called())
	w.want(w.timed())
	did("nothing is new")

	w.app.objects["a"] = body("app")
	w.want(w.called(), "export a")
	did("one is new in the application", "a")
	w.want(w.called())
	w.pull("b", `{ "v": "git" }`)
	w.want(w.called(), "import b")
	w.want(w.called())
	did("one is new in Git", "b")
}

// An object says its ID, so the bytes of one are no object under the name of another.
func TestTheSameTextUnderAnotherIDIsNotTheSame(t *testing.T) {
	w := newWorld(t, Options{})
	w.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
		if id != "a" {
			return nil, errors.New("it says another ID")
		}
		return canonical(id, raw)
	}
	if _, err := w.bridge.version("a", []byte(body("one"))); err != nil {
		t.Fatal(err)
	}
	if version, err := w.bridge.version("b", []byte(body("one"))); err == nil {
		t.Errorf("the text of a is %s of b, want an error", version)
	}
}

// What is remembered is what the last pass read, and no more.
func TestATextThatIsGoneIsForgotten(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	for i := range 20 {
		w.app.objects["a"] = body(fmt.Sprint("version ", i))
		w.want(w.called(), "export a")
	}
	w.want(w.called())
	if n := len(w.bridge.known); n != 2 {
		t.Errorf("%d texts are remembered, want those of the two objects", n)
	}
}

func TestATextThatIsNoObjectIsReadAgain(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.pull("b", noObject)
	for range 3 {
		w.answered(w.called(), "b: ")
	}
	w.pull("b", body("git"))
	w.want(w.called(), "import b")
}
