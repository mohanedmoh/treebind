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

// Package bridge keeps the objects of an application, as the workflows of n8n, in step with a directory of files, one file for each
// object (docs/adr/0097). The directory is the one that a Treebind syncs. The package knows no application: it is given what the
// application has, and says what is to be done.
//
// It compares each side with the ledger, which has what that side had when both were last in step. Two states say that something differs.
// Only the ledger says which side changed, and so whether the change goes to the file or to the application, or whether both changed and one
// would be lost.
package bridge

import (
	"maps"
	"slices"
)

// Hash stands for one version of an object, in its canonical form. It is empty for an object that is not there.
type Hash string

// Object is an object as the application has it.
type Object struct {
	Hash Hash
	// Revision is another one after every write of the object, also after one that brings back what was there before and after one that saves an
	// edit, and is never empty. Where it is the same, nobody wrote the object. The application may count one up that changes nothing here.
	Revision string
	// Edited says that the application also holds an edit of the object that is not part of it, as the draft of a workflow of which
	// another version is published. An import writes over it.
	Edited bool
}

// Files is what was read of the directory. A file that is there and cannot be read as an object has a hash that no object has.
type Files struct {
	// Now and Before are the files of this pass and of the pass before. A file with no version is not there. Before is nil in the first pass.
	Now, Before map[string]Hash
	// Whole says that no pull can have been writing the files while they were read: the agent waits for the answer to its hook, and
	// its loop with it.
	Whole bool
}

// Ledger is what is known of the objects that both sides had, by ID.
type Ledger map[string]Entry

// Entry is what the ledger has of one object.
type Entry struct {
	// App and File are the versions that the two sides had when they were last in step. They differ where the application keeps the object in
	// a form of its own. Both are empty for an object that was never on both sides.
	App  Hash `json:"app,omitempty"`
	File Hash `json:"file,omitempty"`
	// Wrote and Gave are a write of the file, and of the object in the application, of which no pass has seen yet what became of it.
	Wrote *Write `json:"wrote,omitempty"`
	Gave  *Write `json:"gave,omitempty"`
	// Open says that both sides count as changed, whatever they had. A pass found on one of them neither what was written there nor what was there
	// before, and so the work of somebody who may not have seen the other side. It stays until both sides are the same.
	Open bool `json:"open,omitempty"`
	// Part says that the application may have only a part of what a call gave it. That never goes to Git. It stays until both sides are the same,
	// or until somebody removes the object in the application.
	Part bool `json:"part,omitempty"`
	// Left is the revision at which a call that failed left the object in the application. For as long as it has that one nobody was at it since: an
	// edit that is not published was made by the call and by no person. The call is still to be made again, also when both sides are the same.
	Left string `json:"left,omitempty"`
	// Held is why the object, which one side has no more, is not removed on the other. It stays until both have the object, or neither. Once a person
	// took the side that has it no more it is Chosen, and holds nothing back.
	Held Why `json:"held,omitempty"`
}

// Write is what was about to be written to one side, or has been.
type Write struct {
	// To is the version, and is empty for a removal.
	To Hash `json:"to,omitempty"`
	// From is what was there before: the version of a file, or the revision of an object. Once it is known that a file was written it is what was
	// written, since to find the version from before again means then that somebody brought it back.
	From string `json:"from,omitempty"`
}

// Winner is the side that is followed when both sides changed.
type Winner string

// The sides that a person can choose. With Nobody neither side is written, and the conflict is reported.
const (
	Nobody  Winner = ""
	GitWins Winner = "git"
	AppWins Winner = "app"
)

// Options is what a person chose. The zero value loses nothing: it reports a conflict and removes nothing on either side.
type Options struct {
	OnConflict Winner
	// RemoveObjects says that an object whose file was removed in Git is removed in the application too.
	RemoveObjects bool
	// MaxRemovals is the most objects that may be missing on one side at once. When more are, none of them is removed on the other.
	MaxRemovals int
}

// Do is what is done with an object.
type Do string

// What can be done. The first group writes one side, the second only the ledger, and the third nothing: each of those has a reason.
const (
	Export       Do = "export"
	Import       Do = "import"
	RemoveFile   Do = "remove the file"
	RemoveObject Do = "remove the object"

	// Agree keeps in the ledger that both sides are the same.
	Agree Do = "agree"
	// Forget takes an object out of the ledger that is gone on both sides.
	Forget Do = "forget"

	// Conflict is an object that changed on both sides.
	Conflict Do = "conflict"
	// Keep is an object that stays in the application although its file was removed in Git.
	Keep Do = "keep"
	// Hold is a removal that is not carried out, because it looks like a mistake.
	Hold Do = "hold back"
	// Wait is a change of a file that a later pass looks at again.
	Wait Do = "wait"
)

// Why is the reason that an object is left as it is. What is done in spite of a change of the other side, because a person chose who wins,
// has one too.
type Why string

// The reasons.
const (
	BothChanged     Why = "changed on both sides"
	RemovedInApp    Why = "removed in the application and changed in Git"
	RemovedInGit    Why = "removed in Git and changed in the application"
	UnpublishedEdit Why = "changed in Git, and the application holds an edit that is not published"
	CutOff          Why = "a call was cut off, and the application has neither the version from before nor the new one"

	NotRemoved Why = "removed in Git, and it is set that objects are not removed"
	FileMoving Why = "the file may still be written"
	NotAsked   Why = "an object is removed only when the agent asks after a pull"

	TooManyRemovals Why = "removed together with more others than may be removed at once"
	AppLost         Why = "the application has none of the objects that it had"
	FilesLost       Why = "the directory has none of the files that it had"
	NotListed       Why = "the application has not listed it since it was imported"

	// Chosen is the reason of what is done because a person took one side of this object.
	Chosen Why = "a person chose this side"
)

// Action is what is done with one object, and the two states that it was decided on. Whoever carries it out looks again whether the
// side that it writes is still in that state.
type Action struct {
	ID        string
	Do        Do
	Why       Why
	App, File Hash
}

// Plan says what is to be done, in the order of the IDs, and gives the ledger with what this look at both sides added to it. An object that is
// as it was on both sides has no action. The ledger that was given stays as it is, and no action is in the one that is returned: what is done, and
// how it went, is for the caller to add.
//
// take has the side that a person chose for some of the objects, where they differ now. It is used up by this plan, and is no setting: whoever goes
// on from the other side later is in conflict again. While a pull may be writing the file the action is to wait. The choice is then not used, but for
// one of a file that has the version both had: that one is kept, because the next plan would write the file.
//
// The caller has a whole list of the application. A list that failed or was cut off is not one to plan from: what is missing in it looks
// removed.
func Plan(app map[string]Object, files Files, ledger Ledger, take map[string]Winner, o Options) ([]Action, Ledger) {
	inApp := func(id string) bool { return app[id].Hash != "" }
	isFile := func(id string) bool { return files.Now[id] != "" }
	next := Ledger{}
	for id, e := range ledger {
		if e = e.seen(app[id], files.Now[id], files.settled(id)); e != (Entry{}) {
			next[id] = e
		}
	}
	next.hold(func(e Entry) Hash { return e.App }, inApp, isFile, AppLost, o.MaxRemovals)
	next.hold(func(e Entry) Hash { return e.File }, isFile, inApp, FilesLost, o.MaxRemovals)

	// Only now, because the entry of one that was taken says nothing of what a side had.
	taken := map[string]Winner{}
	stays := func(id string) bool { return taken[id] == GitWins && files.Now[id] == "" && !o.RemoveObjects }
	for id, side := range take {
		app, file := app[id], files.Now[id]
		if app.Hash == file || file != next[id].File && !files.settled(id) {
			continue
		}
		taken[id] = side
		if stays(id) {
			// Nothing comes of the choice, so nothing of it is kept either: it is not for the day on which removals are allowed.
			continue
		}
		if e := next[id].take(side, app, file); e != (Entry{}) {
			next[id] = e
		} else {
			delete(next, id)
		}
	}

	ids := slices.AppendSeq(make([]string, 0, len(app)+len(files.Now)+len(next)), maps.Keys(app))
	ids = slices.AppendSeq(ids, maps.Keys(files.Now))
	ids = slices.AppendSeq(ids, maps.Keys(next))
	slices.Sort(ids)

	var actions []Action
	for _, id := range slices.Compact(ids) {
		e, side := next[id], taken[id]
		if side == AppWins {
			// What a call left is no change of the file. It is cleared once the file has the version of the application.
			e.Left = ""
		}
		do, why := decide(app[id], files.Now[id], e, files.settled(id), files.Whole, o)
		if stays(id) {
			do, why = Keep, NotRemoved
		}
		if side != Nobody && why == "" {
			why = Chosen
		}
		if do != "" {
			actions = append(actions, Action{ID: id, Do: do, Why: why, App: app[id].Hash, File: files.Now[id]})
		}
	}
	return actions, next
}

// settled says that the file is not in the middle of a pull. Git writes a file in place, so that it can be there in part, or be gone for a
// moment. A file that two passes saw the same is taken for whole.
func (f Files) settled(id string) bool {
	return f.Whole || (f.Before != nil && f.Before[id] == f.Now[id])
}

// seen gives the entry of an object once it is known what both sides have now, and so what became of a write. Where that is neither what was
// written nor what was there before, somebody was at it, or a call left a part of the object.
func (e Entry) seen(app Object, file Hash, settled bool) Entry {
	switch wrote, gave := e.Wrote, e.Gave; {
	case wrote != nil && file == wrote.To && (settled || file != ""):
		// A file that a pull has taken away for a moment is not one that was removed.
		e = e.inStep(file, app)
	case wrote != nil && settled:
		e.Wrote, e.Open = nil, e.Open || string(file) != wrote.From && !e.onOneSide(*wrote)
	case gave != nil && app.Revision == gave.From:
		// Also when it has what the call was to write: such a call is made to clear what an earlier one left beside it.
		e.Gave = nil
	case gave != nil && app.Hash == gave.To:
		e = both(app.Hash)
	case gave != nil:
		e.Gave, e.Part, e.Open = nil, true, e.Open || !e.onOneSide(*gave)
	}
	if app.Hash == "" {
		// No call takes away what it was to write. Somebody removed the object, or what the call left of it.
		e.Part = false
	}
	if app.Hash != "" && (file != "" || e.Held == NotListed) {
		e.Held = ""
	}
	return e
}

// unfinished says that the application still has what a call that failed left.
func (e Entry) unfinished(app Object) bool { return e.Left != "" && app.Revision == e.Left }

// onOneSide says that the object was new, and was written to the side that did not have it. Then nobody can have changed on that side what they had
// from before, and the object is a new one whatever became of the write.
func (e Entry) onOneSide(w Write) bool { return e.App == "" && w.From == "" && w.To != "" }

// both is the entry of an object that the two sides have in the same form.
func both(h Hash) Entry { return Entry{App: h, File: h} }

// inStep is the entry of an object whose file has the version. What a call left in the application beside the version that it has stays to be cleared.
func (e Entry) inStep(file Hash, app Object) Entry {
	next := both(file)
	if e.unfinished(app) {
		next.Left = e.Left
	}
	return next
}

// take is the entry of an object once a person took a side. What the other side has counts as what both last had, so that only the side that was taken
// has changed. The person saw what they gave up, and that includes an edit that is not published.
func (e Entry) take(side Winner, app Object, file Hash) Entry {
	chosen, other := app.Hash, file
	if side == GitWins {
		chosen, other = file, app.Hash
	}
	next := e.inStep(other, app)
	if side == GitWins {
		next.Left = app.Revision
	}
	if chosen == "" {
		next.Held = Chosen
	}
	return next
}

// held says that the object is not removed, although one side has it no more.
func (e Entry) held() bool { return e.Held != "" && e.Held != Chosen }

// hold holds back the removals that look like a mistake: when one side has none of the objects that it had, or more than most of them are
// missing. An application with an empty database, a key that sees no objects and a volume that is not the right one all look as if
// everything had been removed.
//
// It is kept for each object, because the next look would say something else: the application with the empty database has an object again as
// soon as somebody makes one. All that is missing counts, and not only what would be removed now, as one in conflict would not be.
func (l Ledger) hold(had func(Entry) Hash, has, other func(id string) bool, none Why, most int) {
	lostAll := true
	var lost []string
	for id, e := range l {
		switch {
		case had(e) == "":
		case has(id):
			lostAll = false
		case e.Held == "" && other(id):
			lost = append(lost, id)
		}
	}
	why := none
	if !lostAll {
		why = TooManyRemovals
		if len(lost) <= most {
			return
		}
	}
	for _, id := range lost {
		e := l[id]
		e.Held = why
		l[id] = e
	}
}

// decide says what is done with one object.
func decide(app Object, file Hash, e Entry, settled, whole bool, o Options) (Do, Why) {
	unsure := e.Wrote != nil || e.Open || e.Part
	appChanged, fileChanged := app.Hash != e.App || unsure, file != e.File || e.Left != "" || unsure
	switch {
	case !appChanged && !fileChanged:
		return "", ""
	case app.Hash == file && file != "" && !e.unfinished(app):
		// Also when the file may still be written: it has all of the object already.
		return Agree, ""
	case fileChanged && !settled:
		return Wait, FileMoving
	case app.Hash == file && file != "":
		// The call that failed is made again. It writes over nothing that a person made.
		return Import, ""
	case app.Hash == file:
		return Forget, ""
	}
	var over Why
	if appChanged && fileChanged {
		over = conflict(app.Hash, file, e)
	}
	switch {
	case over != "" && o.OnConflict == Nobody, over == CutOff && o.OnConflict == AppWins:
		return Conflict, over
	case fileChanged && (!appChanged || o.OnConflict == GitWins):
		return towardApp(app, file, e, over, whole, o)
	case app.Hash != "":
		return Export, over
	case e.held():
		return Hold, e.Held
	}
	return RemoveFile, over
}

// towardApp says how the change of a file goes to the application. over is the conflict that Git won, if there was one.
func towardApp(app Object, file Hash, e Entry, over Why, whole bool, o Options) (Do, Why) {
	edit := app.Edited && app.Revision != e.Left
	switch {
	case file == "" && !o.RemoveObjects:
		return Keep, NotRemoved
	case edit && o.OnConflict != GitWins:
		return Conflict, UnpublishedEdit
	case edit && over == "":
		over = UnpublishedEdit
	}
	switch {
	case file != "":
		return Import, over
	case e.held():
		return Hold, e.Held
	case !whole && e.Held != Chosen:
		return Wait, NotAsked
	}
	return RemoveObject, over
}

func conflict(app, file Hash, e Entry) Why {
	switch {
	case e.Part:
		return CutOff
	case app == "":
		return RemovedInApp
	case file == "":
		return RemovedInGit
	}
	return BothChanged
}
