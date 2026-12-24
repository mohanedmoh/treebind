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
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// took makes a pass that a person asked for, who took a side of some objects.
func (w *world) took(take map[string]Winner) Result {
	w.t.Helper()
	r, err := w.bridge.PassForPerson(w.t.Context(), take)
	w.must(err)
	return r
}

// inConflict puts another version of the object on each side, and lets the file rest.
func (w *world) inConflict(id string) {
	w.t.Helper()
	w.app.with(func() { w.app.objects[id] = body("app"); w.app.saved[id]++ })
	w.pull(id, body("git"))
	w.want(w.called(), "conflict "+id+": "+string(BothChanged))
}

func TestAPersonEndsAConflict(t *testing.T) {
	for side, c := range map[Winner]struct{ do, value string }{GitWins: {"import a: ", "git"}, AppWins: {"export a: ", "app"}} {
		t.Run(string(side), func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b", "c")
			w.inConflict("a")
			w.app.objects["b"] = body("app")
			w.pull("b", body("git"))
			w.timed()
			w.want(w.took(map[string]Winner{"a": side}), c.do+string(Chosen), "conflict b: "+string(BothChanged))
			w.same("a", body(c.value))
			w.want(w.timed(), "conflict b: "+string(BothChanged))
		})
	}
}

// The table of docs/bridge.md says how somebody keeps an edit that was not published when Git changed the object.
func TestAnEditThatIsPublishedAfterAChangeInGitStillNeedsAPerson(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.with(func() { w.app.edited["a"] = true; w.app.saved["a"]++ })
	w.pull("a", body("git"))
	w.want(w.called(), "conflict a: "+string(UnpublishedEdit))

	w.app.with(func() { w.app.objects["a"] = body("edit"); delete(w.app.edited, "a"); w.app.saved["a"]++ })
	w.want(w.called(), "conflict a: "+string(BothChanged))
	w.want(w.took(map[string]Winner{"a": AppWins}), "export a: "+string(Chosen))
	w.same("a", body("edit"))
}

// The person was told that it failed.
func TestAChoiceOfAPassThatFailedIsNotKept(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.inConflict("a")
	w.timed()
	w.bridge.toDisk = func(*os.File) error { return errFull }
	if _, err := w.bridge.PassForPerson(t.Context(), map[string]Winner{"a": GitWins}); !errors.Is(err, errFull) {
		t.Fatalf("the person is told %v, want that the disk is full", err)
	}
	w.bridge.toDisk = toDisk
	w.pull("a", body("git later"))
	w.timed()
	w.want(w.timed(), "conflict a: "+string(BothChanged))
	if got := w.object("a"); got != body("app") {
		t.Errorf("the application has %q", got)
	}
}

// Somebody commits a file that is no object, as one with the marks of a merge in it.
func TestTheApplicationIsTakenOverAFileThatIsNoObject(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.pull("a", "<<<<<<< HEAD\n")
	if r := w.called(); len(r.Outcomes) != 1 || r.Outcomes[0].Err == nil {
		t.Fatalf("the pass did %+v, want an import that failed", r.Outcomes)
	}
	w.want(w.took(map[string]Winner{"a": AppWins}), "export a: "+string(Chosen))
	w.same("a", body("one"))
	w.open(Options{})
	if r := w.called(); r.NewLedger || len(r.Outcomes) != 0 {
		t.Errorf("the next bridge did %+v, want nothing", r)
	}
}

// The choice outlasts a call that failed, and the bridge. It is no choice for what somebody makes of the object afterwards.
func TestGitIsTakenOverAnObjectThatCannotBeUsed(t *testing.T) {
	for name, c := range map[string]struct{ now, want string }{
		"nobody was at it":              {noObject, "import a"},
		"somebody changed it":           {body("two"), "conflict a: " + string(BothChanged)},
		"it is another one that is not": {noObject + noObject, "conflict a: " + string(BothChanged)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, Options{})
			w.inStep("a", "b")
			w.app.objects["a"] = noObject
			w.pull("a", body("git"))
			w.want(w.called(), "conflict a: "+string(BothChanged))
			w.app.refused["a"] = errors.New(noCredential)
			w.want(w.took(map[string]Winner{"a": GitWins}), importA+noCredential)
			delete(w.app.refused, "a")
			if c.now != noObject {
				w.app.objects["a"] = c.now
				w.app.saved["a"]++
			}
			w.open(Options{})
			r := w.called()
			if r.NewLedger {
				t.Error("the ledger is lost")
			}
			w.want(r, c.want)
		})
	}
}

func TestAPersonIsToldOfAnIDThatIsOnNeitherSide(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a")
	w.app.objects["app"] = body("one")
	w.pull("git", body("one"))
	r := w.took(map[string]Winner{"z": GitWins, "a": GitWins, "n": AppWins, "app": AppWins, "git": GitWins})
	if want := []string{"n", "z"}; !slices.Equal(r.Unknown, want) {
		t.Errorf("unknown are %v, want %v", r.Unknown, want)
	}
	w.want(r, "export app: "+string(Chosen), "wait git: "+string(FileMoving))
}

// A person can ask in the middle of a pull, unlike the agent.
func TestAPassForAPersonUsesNoFileThatMayStillBeWritten(t *testing.T) {
	w := newWorld(t, Options{RemoveObjects: true})
	w.inStep("a", "b", "c")
	w.pull("a", body("git"))
	w.unlink("b")
	w.want(w.took(map[string]Winner{"a": GitWins, "b": GitWins}), "wait a: "+string(FileMoving), "wait b: "+string(FileMoving))
	w.want(w.took(map[string]Winner{"b": GitWins}), "import a", "remove the object b: "+string(Chosen))
	w.unlink("a")
	w.want(w.took(nil), "wait a: "+string(FileMoving))
	w.want(w.took(nil), "wait a: "+string(NotAsked))
}

// Whoever asks started the bridge knowingly, and the agent makes no call for some repositories.
func TestAPersonCanAskForTheFirstPass(t *testing.T) {
	w := newWorld(t, Options{})
	w.app.objects["a"] = body("app")
	if r := w.timed(); !r.NotStarted {
		t.Fatalf("the pass did %+v before anybody asked", r)
	}
	w.want(w.took(nil), "export a")
	w.want(w.timed())
}

func TestAnImportThatRestsIsMadeForAPerson(t *testing.T) {
	w := newWorld(t, Options{})
	w.inStep("a", "b")
	w.app.refused["a"] = errors.New(noCredential)
	w.pull("a", body("git"))
	w.want(w.called(), importA+noCredential)
	delete(w.app.refused, "a")
	w.want(w.timed(), importA+noCredential)
	w.want(w.took(nil), "import a")
}

// What a pass finds of a file counts only once an earlier one found the same, and that one must not have been a moment ago.
func TestAPersonWaitsForTheTimeBetweenTwoPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, Options{})
		w.inStep("a", "b")
		l, app, _ := loopOf(w, nil)
		time.Sleep(interval + 2*time.Second)
		w.inConflictAt("a")
		began := time.Now()
		r, err := l.AskForPerson(t.Context(), map[string]Winner{"a": GitWins})
		w.must(err)
		w.want(r, "wait a: "+string(FileMoving))
		if took := time.Since(began); took != MinEvery-2*time.Second {
			t.Errorf("the pass for a person began after %s", took)
		}
		r, err = l.AskForPerson(t.Context(), map[string]Winner{"a": GitWins})
		w.must(err)
		w.want(r, "import a: "+string(Chosen))
		w.same("a", body("git"))
		if want := seconds(0, 30, 35, 40); !slices.Equal(app.passes(), want) {
			t.Errorf("the passes began at %v, want %v", app.passes(), want)
		}
	})
}

// inConflictAt changes both sides while a loop runs.
func (w *world) inConflictAt(id string) {
	w.app.with(func() { w.app.objects[id] = body("app"); w.app.saved[id]++ })
	w.pull(id, body("git"))
}

// The agent has a few seconds, and a person does not.
func TestTheAgentDoesNotWaitForAPerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, Options{})
		w.inStep("a", "b")
		l, app, _ := loopOf(w, nil)
		person := make(chan Result, 2)
		for range 2 {
			go func() {
				r, _ := l.AskForPerson(t.Context(), nil)
				person <- r
			}()
		}
		time.Sleep(time.Second)
		w.must(l.Ask(t.Context()))
		<-person
		<-person
		// Each person gets a pass of their own, in the time after the one before.
		if want := seconds(0, 1, 6, 11); !slices.Equal(app.passes(), want) {
			t.Errorf("the passes began at %v, want %v", app.passes(), want)
		}
	})
}

func TestAPersonWhoGaveUpTakesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, Options{})
		w.inStep("a", "b")
		w.inConflictAt("a")
		w.want(w.called(), "conflict a: "+string(BothChanged))
		l, app, stop := loopOf(w, nil)
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := l.AskForPerson(ctx, map[string]Winner{"a": GitWins}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the person is answered %v, want that their time is over", err)
		}
		time.Sleep(2 * interval)
		if got := w.object("a"); got != body("app") {
			t.Errorf("the application has %q, want what the person made", got)
		}
		// Nor is there a pass every few seconds for somebody who is gone.
		if want := seconds(0, 5, 35); !slices.Equal(app.passes(), want) {
			t.Errorf("the passes began at %v, want %v", app.passes(), want)
		}
		// One who waits when the bridge is stopped is told so.
		_, _ = l.AskForPerson(t.Context(), nil)
		answer := make(chan error)
		go func() { _, err := l.AskForPerson(t.Context(), nil); answer <- err }()
		time.Sleep(time.Second)
		stop()
		if err := <-answer; !errors.Is(err, ErrStopped) {
			t.Errorf("the person is answered %v, want that the bridge is stopped", err)
		}
		if _, err := l.AskForPerson(t.Context(), nil); !errors.Is(err, ErrStopped) {
			t.Errorf("the person is answered %v, want that the bridge is stopped", err)
		}
	})
}

// A pass that has begun is not cut off, whoever asked for it.
func TestAnImportGoesOnWhenThePersonGaveUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, Options{})
		w.inStep("a", "b")
		w.inConflictAt("a")
		w.want(w.called(), "conflict a: "+string(BothChanged))
		l, app, _ := loopOf(w, nil)
		app.with(func() { app.putTakes = 20 * time.Second })
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := l.AskForPerson(ctx, map[string]Winner{"a": GitWins}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the person is answered %v, want that their time is over", err)
		}
		time.Sleep(20 * time.Second)
		w.same("a", body("git"))
	})
}

func TestAPersonIsToldWhyThereWasNoPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, Options{})
		w.app.listing = errors.New("connection refused")
		l, _, _ := loopOf(w, nil)
		if _, err := l.AskForPerson(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("the person is answered %v, want the reason", err)
		}
	})
}
