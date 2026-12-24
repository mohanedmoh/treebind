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
	"fmt"
	"maps"
	"slices"
	"testing"
)

// Three versions of an object. The first is the one that both sides last had, where they had one.
const (
	v1 Hash = "1"
	v2 Hash = "2"
	v3 Hash = "3"
)

const (
	id = "w1"
	// other is an object that is on both sides and in the ledger, so that no side of a case has lost all that it had.
	other = "other"
)

// wrote is the entry of an object whose file a pass was about to write, and written the one once it did.
func wrote(before Entry, h Hash) Entry {
	before.Wrote = &Write{To: h, From: string(before.File)}
	return before
}

func written(h Hash) Entry {
	e := both(h)
	e.Wrote = &Write{To: h, From: string(h)}
	return e
}

// gave is the entry of an object that a call was about to bring into the application, which had it at the revision r1, or did not have it.
func gave(before Entry, h Hash) Entry {
	from := "r1"
	if before.App == "" {
		from = ""
	}
	before.Gave = &Write{To: h, From: from}
	return before
}

// open is the entry of an object that is in conflict whatever the two sides have, until that is the same, and part the one of an object of which a
// call may have left a part in the application.
func open(before Entry) Entry {
	before.Wrote, before.Gave, before.Open = nil, nil, true
	return before
}

func part(before Entry) Entry {
	before.Wrote, before.Gave, before.Part = nil, nil, true
	return before
}

func hashes(h Hash) map[string]Hash {
	out := map[string]Hash{other: v1}
	if h != "" {
		out[id] = h
	}
	return out
}

// planOne plans for a single object, and gives what is done with it and its entry of the ledger afterwards.
func planOne(app Object, files Files, e Entry, o Options) (Action, Entry) {
	return planTaking(Nobody, app, files, e, o)
}

// planTaking does so when a person took a side of the object.
func planTaking(side Winner, app Object, files Files, e Entry, o Options) (Action, Entry) {
	if o.MaxRemovals == 0 {
		o.MaxRemovals = 10
	}
	objects, ledger := map[string]Object{other: {Hash: v1}}, Ledger{other: both(v1)}
	if app.Hash != "" {
		objects[id] = app
	}
	if e != (Entry{}) {
		ledger[id] = e
	}
	given := maps.Clone(ledger)
	var take map[string]Winner
	if side != Nobody {
		take = map[string]Winner{id: side}
	}
	actions, next := Plan(objects, files, ledger, take, o)
	if !maps.Equal(ledger, given) {
		panic("the plan changed the ledger that it was given")
	}
	if kept, there := next[id]; there && kept == (Entry{}) {
		panic("the ledger keeps an entry with nothing in it")
	}
	switch len(actions) {
	case 0:
		return Action{}, next[id]
	case 1:
		return actions[0], next[id]
	}
	return Action{Do: Do(fmt.Sprintf("%d actions", len(actions)))}, next[id]
}

// asked is what was read of the directory in a pass that the hook asked for.
func asked(file Hash) Files { return Files{Now: hashes(file), Whole: true} }

func check(t *testing.T, got Action, do Do, why Why) {
	t.Helper()
	if got.Do != do || got.Why != why {
		t.Errorf("do %q because %q, want %q because %q", got.Do, got.Why, do, why)
	}
}

func TestWhatIsDoneWithAnObject(t *testing.T) {
	for _, c := range []struct {
		name      string
		app, file Hash
		ledger    Hash
		options   Options
		do        Do
		why       Why
	}{
		{name: "nothing changed", app: v1, file: v1, ledger: v1},
		{name: "changed in the application", app: v2, file: v1, ledger: v1, do: Export},
		{name: "new in the application", app: v1, do: Export},
		{name: "changed in Git alone", app: v1, file: v2, ledger: v1, do: Import},
		{name: "new in Git", file: v1, do: Import},
		{name: "changed on both sides to the same", app: v2, file: v2, ledger: v1, do: Agree},
		{name: "on both sides and the ledger is lost", app: v1, file: v1, do: Agree},
		{name: "gone on both sides", ledger: v1, do: Forget},

		{name: "changed on both sides", app: v2, file: v3, ledger: v1, do: Conflict, why: BothChanged},
		{name: "new on both sides", app: v2, file: v3, do: Conflict, why: BothChanged},
		{name: "removed in the application and changed in Git", file: v2, ledger: v1, do: Conflict, why: RemovedInApp},
		{name: "removed in Git and changed in the application", app: v2, ledger: v1, do: Conflict, why: RemovedInGit},

		{name: "removed in the application", file: v1, ledger: v1, do: RemoveFile},
		{name: "removed in Git", app: v1, ledger: v1, do: Keep, why: NotRemoved},
		{name: "removed in Git with the opt-in", app: v1, ledger: v1, options: Options{RemoveObjects: true}, do: RemoveObject},

		{name: "Git wins", app: v2, file: v3, ledger: v1, options: Options{OnConflict: GitWins}, do: Import, why: BothChanged},
		{name: "Git wins over a new object", app: v2, file: v3, options: Options{OnConflict: GitWins}, do: Import, why: BothChanged},
		{name: "Git wins over a removal", file: v2, ledger: v1, options: Options{OnConflict: GitWins}, do: Import, why: RemovedInApp},
		{name: "a removal in Git wins", app: v2, ledger: v1, options: Options{OnConflict: GitWins, RemoveObjects: true}, do: RemoveObject, why: RemovedInGit},
		{name: "a removal in Git wins without the opt-in", app: v2, ledger: v1, options: Options{OnConflict: GitWins}, do: Keep, why: NotRemoved},
		{name: "the application wins", app: v2, file: v3, ledger: v1, options: Options{OnConflict: AppWins}, do: Export, why: BothChanged},
		{name: "the application wins over a removal", app: v2, ledger: v1, options: Options{OnConflict: AppWins}, do: Export, why: RemovedInGit},
		{name: "a removal in the application wins", file: v2, ledger: v1, options: Options{OnConflict: AppWins}, do: RemoveFile, why: RemovedInApp},
		{name: "a side that wins has nothing to win", app: v1, file: v2, ledger: v1, options: Options{OnConflict: AppWins}, do: Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := planOne(Object{Hash: c.app}, asked(c.file), both(c.ledger), c.options)
			check(t, got, c.do, c.why)
			if c.do != "" && (got.ID != id || got.App != c.app || got.File != c.file) {
				t.Errorf("the action is about %q, %q and %q, want %q, %q and %q", got.ID, got.App, got.File, id, c.app, c.file)
			}
		})
	}
}

// An application may keep an object in a form of its own, and another instance of it in yet another. What counts is whether a side changed
// from what it had, and not whether the two are the same.
func TestAnObjectThatEachSideHasInItsOwnForm(t *testing.T) {
	const own, file, another Hash = "own form", "file", "another"
	for _, c := range []struct {
		name      string
		app, file Hash
		do        Do
		why       Why
		entry     Entry
	}{
		{name: "nothing changed", app: own, file: file, entry: Entry{App: own, File: file}},
		{name: "changed in the application", app: another, file: file, do: Export, entry: Entry{App: own, File: file}},
		{name: "changed in Git", app: own, file: another, do: Import, entry: Entry{App: own, File: file}},
		{name: "changed on both sides", app: another, file: v3, do: Conflict, why: BothChanged, entry: Entry{App: own, File: file}},
		{name: "Git took the form of the application", app: own, file: own, do: Agree, entry: Entry{App: own, File: file}},
		{name: "the application took the form of Git", app: file, file: file, do: Agree, entry: Entry{App: own, File: file}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, entry := planOne(Object{Hash: c.app}, asked(c.file), Entry{App: own, File: file}, Options{})
			check(t, got, c.do, c.why)
			if entry != c.entry {
				t.Errorf("the entry is %+v, want %+v", entry, c.entry)
			}
		})
	}
}

// An edit that is not published yet is no change of the object, and an import would write over it.
func TestAnUnpublishedEditIsNotWrittenOver(t *testing.T) {
	edited := Object{Hash: v1, Edited: true, Revision: "r1"}
	for _, c := range []struct {
		name    string
		object  Object
		file    Hash
		options Options
		do      Do
		why     Why
	}{
		{name: "nothing else changed", object: edited, file: v1},
		{name: "changed in Git", object: edited, file: v2, do: Conflict, why: UnpublishedEdit},
		{name: "changed in Git, the application wins", object: edited, file: v2, options: Options{OnConflict: AppWins}, do: Conflict, why: UnpublishedEdit},
		{name: "changed in Git, Git wins", object: edited, file: v2, options: Options{OnConflict: GitWins}, do: Import, why: UnpublishedEdit},
		{name: "removed in Git", object: edited, options: Options{RemoveObjects: true}, do: Conflict, why: UnpublishedEdit},
		{name: "removed in Git, without the opt-in", object: edited, do: Keep, why: NotRemoved},
		{name: "changed on both sides beside it, Git wins", object: Object{Hash: v2, Edited: true, Revision: "r2"}, file: v3, options: Options{OnConflict: GitWins}, do: Import, why: BothChanged},
		{name: "published another version since", object: Object{Hash: v2, Edited: true}, file: v1, do: Export},
		{name: "Git has the published version", object: Object{Hash: v2, Edited: true}, file: v2, do: Agree},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := planOne(c.object, asked(c.file), both(v1), c.options)
			check(t, got, c.do, c.why)
		})
	}
}

// An import can fail when it wrote the object already: n8n saves a workflow and then refuses to publish it. What the application has then is what the
// bridge made of it, and not a change of a person.
func TestAnImportThatWasNotFinishedIsMadeAgain(t *testing.T) {
	const half, mine, theirs = Hash("half"), "r1", "r2"
	unfinished := Entry{App: half, File: v2, Left: mine}
	for _, c := range []struct {
		name    string
		app     Object
		file    Hash
		entry   Entry
		options Options
		do      Do
		why     Why
	}{
		{name: "nobody touched it", app: Object{Hash: half, Revision: mine}, file: v2, do: Import},
		{name: "it is left as an edit", app: Object{Hash: half, Revision: mine, Edited: true}, file: v2, do: Import},
		{name: "a person edits what is left", app: Object{Hash: half, Revision: theirs, Edited: true}, file: v2, do: Conflict, why: UnpublishedEdit},
		{name: "Git has what the call left", app: Object{Hash: half, Revision: mine}, file: half, do: Import},
		{name: "Git has what a person left", app: Object{Hash: half, Revision: theirs}, file: half, do: Agree},
		{name: "a person finished it", app: Object{Hash: v2, Revision: theirs}, file: v2, do: Agree},
		{name: "a person changed it", app: Object{Hash: v3, Revision: theirs}, file: v2, do: Conflict, why: BothChanged},
		{name: "a person removed it", file: v2, do: Conflict, why: RemovedInApp},
		{name: "Git has another version", app: Object{Hash: half, Revision: mine}, file: v3, do: Import},
		{name: "Git went back", app: Object{Hash: half, Revision: mine}, file: v1, do: Import},
		{name: "Git removed it", app: Object{Hash: half, Revision: mine}, do: Keep, why: NotRemoved},
		{name: "Git removed it, with the opt-in", app: Object{Hash: half, Revision: mine}, options: Options{RemoveObjects: true}, do: RemoveObject},
		{name: "a removal that was not finished", app: Object{Hash: half, Revision: mine}, entry: Entry{App: half, Left: mine}, options: Options{RemoveObjects: true}, do: RemoveObject},
		{name: "a removal that was not finished, and the file is back", app: Object{Hash: half, Revision: mine}, file: v1, entry: Entry{App: half, Left: mine}, do: Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.entry == (Entry{}) {
				c.entry = unfinished
			}
			got, entry := planOne(c.app, asked(c.file), c.entry, c.options)
			check(t, got, c.do, c.why)
			if entry != c.entry {
				t.Errorf("the entry is %+v, want it as it was, %+v", entry, c.entry)
			}
		})
	}
}

// gone is the version of an object that is not there.
const gone Hash = ""

// after is one object at the pass after one that wrote it, or was about to.
type after struct {
	name      string
	entry     Entry
	app, file Hash
	// again says that somebody wrote the object in the application since, and left it as it had been. revision is the one that it has, where that does
	// not follow from this and the entry.
	again    bool
	revision string
	options  Options
	do       Do
	why      Why
	next     Entry
}

func (c after) check(t *testing.T) {
	t.Helper()
	object := Object{Hash: c.app, Revision: "r2"}
	switch {
	case c.revision != "":
		object.Revision = c.revision
	case c.app == c.entry.App && !c.again:
		object.Revision = "r1"
	}
	got, next := planOne(object, asked(c.file), c.entry, c.options)
	check(t, got, c.do, c.why)
	if next != c.next {
		t.Errorf("the entry is %+v, want %+v", next, c.next)
	}
}

// What a pass writes to a file is not what both sides have until a later pass finds it there. A pull that was under way can have written over it, and
// so can somebody who takes back in Git what the pass brought there.
func TestWhatAPassWroteCountsOnceItIsSeen(t *testing.T) {
	conflict := open(both(v2))
	for _, c := range []after{
		{name: "it is there", entry: written(v2), app: v2, file: v2, next: both(v2)},
		{name: "it is there, and the application went on", entry: written(v2), app: v3, file: v2, do: Export, next: both(v2)},
		{name: "it is there, and the application has it no more", entry: written(v2), file: v2, do: RemoveFile, next: both(v2)},
		{name: "another version is there", entry: written(v2), app: v2, file: v3, do: Conflict, why: BothChanged, next: conflict},
		{name: "another version is there, and the application changed too", entry: written(v2), app: v1, file: v3, do: Conflict, why: BothChanged, next: conflict},
		{name: "it is gone", entry: written(v2), app: v2, do: Conflict, why: RemovedInGit, next: conflict},
		{name: "it is gone on both sides", entry: written(v2), do: Forget, next: conflict},
		{name: "both sides have another version", entry: written(v2), app: v3, file: v3, do: Agree, next: conflict},
		{name: "another version is there, and Git wins", entry: written(v2), app: v2, file: v3, options: Options{OnConflict: GitWins}, do: Import, why: BothChanged, next: conflict},
		{name: "another version is there, and the application wins", entry: written(v2), app: v2, file: v3, options: Options{OnConflict: AppWins}, do: Export, why: BothChanged, next: conflict},

		{name: "the file is removed", entry: written(gone)},
		{name: "the file is removed, and the object is new", entry: written(gone), app: v3, do: Export},
		{name: "the file is back", entry: written(gone), file: v1, do: Conflict, why: RemovedInApp, next: open(Entry{})},
	} {
		t.Run(c.name, c.check)
	}
}

// The pass was stopped, and nobody knows whether it wrote the file.
func TestWhatAPassWasAboutToWrite(t *testing.T) {
	over, overNew, winning := both(v1), Entry{Wrote: &Write{To: v2, From: string(v3)}}, Options{OnConflict: AppWins}
	over.Wrote = overNew.Wrote
	for _, c := range []after{
		{name: "it did", entry: wrote(both(v1), v2), app: v2, file: v2, next: both(v2)},
		{name: "it did, over a form of the application's own", entry: wrote(Entry{App: v1, File: v3}, v2), app: v2, file: v2, next: both(v2)},
		{name: "it did, over an import that was not finished", entry: wrote(Entry{App: v1, File: v3, Left: "r"}, v2), app: v2, file: v2, next: both(v2)},
		{name: "it did, and what an import left is there still", entry: wrote(Entry{App: v1, File: v3, Left: "r"}, v2), app: v2, revision: "r", file: v2, do: Import, next: Entry{App: v2, File: v2, Left: "r"}},
		{name: "it did not", entry: wrote(both(v1), v2), app: v2, file: v1, do: Export, next: both(v1)},
		{name: "it did not, and the application went back", entry: wrote(both(v1), v2), app: v1, file: v1, next: both(v1)},
		{name: "another version is there", entry: wrote(both(v1), v2), app: v2, file: v3, do: Conflict, why: BothChanged, next: open(both(v1))},
		{name: "another version is there, and the application went back", entry: wrote(both(v1), v2), app: v1, file: v3, do: Conflict, why: BothChanged, next: open(both(v1))},

		// The application won over what Git had changed. What was there before is that, and not what both sides had.
		{name: "over a change of Git, and it did not", entry: over, app: v2, file: v3, do: Conflict, why: BothChanged, next: both(v1)},
		{name: "over a change of Git, and Git went back since", entry: over, app: v2, file: v1, do: Conflict, why: BothChanged, next: open(both(v1))},
		{name: "over a file that is new too, and it did not", entry: overNew, app: v2, file: v3, options: winning, do: Export, why: BothChanged},
		{name: "over a file that is new too, and there is another", entry: overNew, app: v2, file: v1, options: winning, do: Export, why: BothChanged, next: open(Entry{})},
		{name: "over a file that is new too, and it is gone", entry: overNew, app: v2, options: winning, do: Export, why: RemovedInGit, next: open(Entry{})},

		{name: "a new object, and it did", entry: wrote(Entry{}, v2), app: v2, file: v2, next: both(v2)},
		{name: "a new object, and it did not", entry: wrote(Entry{}, v2), app: v2, do: Export},
		{name: "a new object, and another version is there", entry: wrote(Entry{}, v2), app: v2, file: v3, do: Conflict, why: BothChanged},
		{name: "a new object that the application has no more, and another version is there", entry: wrote(Entry{}, v2), file: v3, do: Import},
		{name: "a removal, and it did", entry: wrote(both(v1), gone)},
		{name: "a removal, and it did not", entry: wrote(both(v1), gone), file: v1, do: RemoveFile, next: both(v1)},
		{name: "a removal, and another version is there", entry: wrote(both(v1), gone), file: v3, do: Conflict, why: RemovedInApp, next: open(both(v1))},
	} {
		t.Run(c.name, c.check)
	}
}

// A call was cut off, and nobody knows whether the application has what it was given. It can also have a part of it, which no person made.
func TestWhatACallWasAboutToGive(t *testing.T) {
	removing, winning := Options{RemoveObjects: true}, Options{OnConflict: GitWins}
	cutOff := part(open(both(v1)))
	overNew, overRemoved := Entry{Gave: &Write{To: v2, From: "r1"}}, both(v1)
	overRemoved.Gave = &Write{To: v2}
	again := Entry{App: v1, File: v1, Left: "r1"}
	for _, c := range []after{
		{name: "it has it", entry: gave(both(v1), v2), app: v2, file: v2, next: both(v2)},
		{name: "it has it, and Git went on", entry: gave(both(v1), v2), app: v2, file: v3, do: Import, next: both(v2)},
		{name: "it has it, and Git went back", entry: gave(both(v1), v2), app: v2, file: v1, do: Import, next: both(v2)},
		{name: "it has it, and Git removed it", entry: gave(both(v1), v2), app: v2, do: Keep, why: NotRemoved, next: both(v2)},
		{name: "it does not have it", entry: gave(both(v1), v2), app: v1, file: v2, do: Import, next: both(v1)},
		{name: "it does not have it, and Git went back", entry: gave(both(v1), v2), app: v1, file: v1, next: both(v1)},
		{name: "it has something else", entry: gave(both(v1), v2), app: v3, file: v2, do: Conflict, why: CutOff, next: cutOff},
		{name: "it has something else, and Git went back", entry: gave(both(v1), v2), app: v3, file: v1, do: Conflict, why: CutOff, next: cutOff},
		{name: "it has something else, and Git has the same", entry: gave(both(v1), v2), app: v3, file: v3, do: Agree, next: cutOff},
		{name: "it has something else, and Git wins", entry: gave(both(v1), v2), app: v3, file: v2, options: Options{OnConflict: GitWins}, do: Import, why: CutOff, next: cutOff},
		{name: "it has something else, and the application wins", entry: gave(both(v1), v2), app: v3, file: v2, options: Options{OnConflict: AppWins}, do: Conflict, why: CutOff, next: cutOff},
		{name: "it has nothing", entry: gave(both(v1), v2), file: v2, do: Conflict, why: RemovedInApp, next: open(both(v1))},
		{name: "it has nothing, and Git went back", entry: gave(both(v1), v2), file: v1, do: Conflict, why: RemovedInApp, next: open(both(v1))},
		{name: "it has nothing, and the application wins", entry: gave(both(v1), v2), file: v2, options: Options{OnConflict: AppWins}, do: RemoveFile, why: RemovedInApp, next: open(both(v1))},
		{name: "a person took it back there", entry: gave(both(v1), v2), app: v1, again: true, file: v2, do: Conflict, why: CutOff, next: cutOff},
		{name: "a person took it back there, and Git went back too", entry: gave(both(v1), v2), app: v1, again: true, file: v1, do: Agree, next: cutOff},

		{name: "new, and it has it", entry: gave(Entry{}, v2), app: v2, file: v2, next: both(v2)},
		{name: "new, and it does not have it", entry: gave(Entry{}, v2), file: v2, do: Import},
		{name: "new, and it has something else", entry: gave(Entry{}, v2), app: v3, file: v2, do: Conflict, why: CutOff, next: part(Entry{})},

		// Git won over what the application had. Whoever removes it there removes more than what the call left.
		{name: "over one that is new too, and it does not have it", entry: overNew, app: v3, revision: "r1", file: v2, options: winning, do: Import, why: BothChanged},
		{name: "over one that is new too, and it has something else", entry: overNew, app: v3, file: v2, options: winning, do: Import, why: CutOff, next: part(open(Entry{}))},
		{name: "over one that is new too, and it has nothing", entry: overNew, file: v2, options: winning, do: Import, why: RemovedInApp, next: open(Entry{})},
		{name: "over one that is new too and was removed there, and it has something else", entry: Entry{Gave: overRemoved.Gave, Open: true}, app: v3, file: v2, options: winning, do: Import, why: CutOff, next: part(open(Entry{}))},
		{name: "over a removal, and it does not have it", entry: overRemoved, file: v2, options: winning, do: Import, why: RemovedInApp, next: both(v1)},
		{name: "over a removal, and it has something else", entry: overRemoved, app: v3, file: v2, options: winning, do: Import, why: CutOff, next: cutOff},

		{name: "a removal, and it is gone", entry: gave(both(v1), gone), options: removing},
		{name: "a removal, it is gone, and Git has it back", entry: gave(both(v1), gone), file: v1, options: removing, do: Import},
		{name: "a removal, and it is there", entry: gave(both(v1), gone), app: v1, options: removing, do: RemoveObject, next: both(v1)},
		{name: "a removal, and there is something else", entry: gave(both(v1), gone), app: v3, options: removing, do: Conflict, why: CutOff, next: cutOff},
		{name: "a removal, and a person brought it back", entry: gave(both(v1), gone), app: v1, again: true, options: removing, do: Conflict, why: CutOff, next: cutOff},
		{name: "over an import that was not finished, and it is as it was", entry: gave(Entry{App: v1, File: v2, Left: "r"}, v3), app: v1, file: v3, do: Import, next: Entry{App: v1, File: v2, Left: "r"}},
		{name: "again, with the version that is there already, and it was not made", entry: gave(again, v1), app: v1, revision: "r1", file: v1, do: Import, next: again},
		{name: "again, with the version that is there already, and it was made", entry: gave(again, v1), app: v1, again: true, file: v1, next: both(v1)},
	} {
		t.Run(c.name, c.check)
	}
}

// Once nobody knows who made what is there, only the same on both sides ends the conflict. What was written before says nothing any more.
func TestAConflictThatIsOpenEndsWhenBothSidesAreTheSame(t *testing.T) {
	for name, entry := range map[string]Entry{"open": open(both(v1)), "a part": part(open(both(v1)))} {
		reason := func(plain Why) Why {
			if entry.Part {
				return CutOff
			}
			return plain
		}
		for _, c := range []after{
			{name: "the application has what it had", app: v1, file: v2, do: Conflict, why: reason(BothChanged), next: entry},
			{name: "Git has what it had", app: v2, file: v1, do: Conflict, why: reason(BothChanged), next: entry},
			{name: "the application has nothing", file: v1, do: Conflict, why: RemovedInApp, next: open(both(v1))},
			{name: "Git has nothing", app: v1, do: Conflict, why: reason(RemovedInGit), next: entry},
			{name: "both have what they had", app: v1, file: v1, do: Agree, next: entry},
			{name: "both have another version", app: v3, file: v3, do: Agree, next: entry},
			{name: "both have nothing", do: Forget, next: open(both(v1))},
		} {
			c.entry = entry
			t.Run(name+", "+c.name, c.check)
		}
	}
	// Nobody ever had the object but Git, and what the call left was removed.
	after{entry: part(Entry{}), file: v2, do: Import}.check(t)
	after{entry: part(open(Entry{})), file: v2, do: Conflict, why: RemovedInApp, next: open(Entry{})}.check(t)
	after{entry: open(Entry{}), file: v2, do: Conflict, why: RemovedInApp, next: open(Entry{})}.check(t)
}

// Outside the hook a pull may be writing the files at the moment that they are read.
func TestAFileThatMayBeHalfWrittenWaits(t *testing.T) {
	removing := Options{RemoveObjects: true}
	for _, c := range []struct {
		name         string
		app          Hash
		file, before Hash
		first, whole bool
		ledger       Entry
		do           Do
		why          Why
	}{
		{name: "changed since the pass before", app: v1, file: v2, before: v1, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "the same as in the pass before", app: v1, file: v2, before: v2, ledger: both(v1), do: Import},
		{name: "in the first pass", app: v1, file: v2, first: true, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "asked by the hook", app: v1, file: v2, first: true, whole: true, ledger: both(v1), do: Import},
		{name: "gone since the pass before", app: v1, before: v1, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "gone in the first pass", app: v1, first: true, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "gone for two passes", app: v1, ledger: both(v1), do: Wait, why: NotAsked},
		{name: "gone, asked by the hook", app: v1, before: v1, whole: true, ledger: both(v1), do: RemoveObject},
		{name: "gone on both sides since the pass before", before: v1, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "both sides changed", app: v2, file: v3, before: v1, ledger: both(v1), do: Wait, why: FileMoving},
		{name: "what the application has already", app: v2, file: v2, before: v1, ledger: both(v1), do: Agree},
		{name: "only the application changed", app: v2, file: v1, first: true, ledger: both(v1), do: Export},
		{name: "new in the application, in the first pass", app: v1, first: true, do: Export},
		{name: "written by the pass before", app: v2, file: v2, before: v1, ledger: written(v2)},
		{name: "written over since the pass before", app: v2, file: v3, before: v2, ledger: written(v2), do: Wait, why: FileMoving},
		{name: "written over since, with what the application has now", app: v3, file: v3, before: v2, ledger: written(v2), do: Agree},
		{name: "gone since the pass before wrote it", app: v2, before: v2, ledger: written(v2), do: Wait, why: FileMoving},
		{name: "gone since the pass before wrote it, and the application changed", app: v3, before: v2, ledger: written(v2), do: Wait, why: FileMoving},
		{name: "about to be written as new, and not there in the first pass", app: v2, first: true, ledger: wrote(Entry{}, v1), do: Wait, why: FileMoving},
		{name: "about to be written as new, and not there for two passes", app: v2, ledger: wrote(Entry{}, v1), do: Export},
		{name: "about to be removed, and gone since the pass before", before: v1, ledger: wrote(both(v1), gone), do: Wait, why: FileMoving},
		{name: "about to be removed, and gone in the first pass", first: true, ledger: wrote(both(v1), gone), do: Wait, why: FileMoving},
		{name: "about to be removed, and gone for two passes", ledger: wrote(both(v1), gone)},
		{name: "a removed file, back since the pass before", file: v1, ledger: written(gone), do: Wait, why: FileMoving},
		{name: "a removed file, back for two passes", file: v1, before: v1, ledger: written(gone), do: Conflict, why: RemovedInApp},
		{name: "a call was cut off, and the file changed since", app: v3, file: v2, before: v1, ledger: part(open(both(v1))), do: Wait, why: FileMoving},
		{name: "not finished, in the first pass", app: v1, file: v2, first: true, ledger: Entry{App: v1, File: v2, Left: "r"}, do: Wait, why: FileMoving},
		{name: "not finished", app: v1, file: v2, before: v2, ledger: Entry{App: v1, File: v2, Left: "r"}, do: Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := Files{Now: hashes(c.file), Before: hashes(c.before), Whole: c.whole}
			if c.first {
				files.Before = nil
			}
			got, next := planOne(Object{Hash: c.app}, files, c.ledger, removing)
			check(t, got, c.do, c.why)
			if c.why == FileMoving && next != c.ledger {
				t.Errorf("the entry is %+v, want it as it was, %+v", next, c.ledger)
			}
		})
	}
}

// sides is an application, a directory and the ledger, for what takes more than one pass.
type sides struct {
	app    map[string]Object
	files  map[string]Hash
	ledger Ledger
	o      Options
}

// name gives the ID of the object with the number.
func name(i int) string { return fmt.Sprintf("w%02d", i) }

// step gives n objects that both sides have.
func step(n int, o Options) *sides {
	s := &sides{app: map[string]Object{}, files: map[string]Hash{}, ledger: Ledger{}, o: o}
	for i := range n {
		s.app[name(i)], s.files[name(i)], s.ledger[name(i)] = Object{Hash: v1}, v1, both(v1)
	}
	return s
}

// lose takes the objects from the number on, up to the other, out of the application, or the files out of the directory.
func (s *sides) loseObjects(from, to int) {
	for i := from; i < to; i++ {
		delete(s.app, name(i))
	}
}

func (s *sides) loseFiles(from, to int) {
	for i := from; i < to; i++ {
		delete(s.files, name(i))
	}
}

// stop is a point at which a pass is stopped.
type stop int

const (
	never stop = iota
	// beforeTheWrite is after the ledger has what is about to be written, and beforeTheLedger after a side was written.
	beforeTheWrite
	beforeTheLedger
)

// pass plans, does it as a pass does when nothing goes wrong, and gives how many actions there were of each kind and for each reason.
func (s *sides) pass(whole bool) map[string]int { return s.passUntil(whole, never) }

func (s *sides) passUntil(whole bool, at stop) map[string]int {
	actions, next := Plan(s.app, Files{Now: s.files, Before: s.files, Whole: whole}, s.ledger, nil, s.o)
	done := map[string]int{}
	for _, a := range actions {
		if a.Why == "" {
			done[string(a.Do)]++
		} else {
			done[string(a.Do)+": "+string(a.Why)]++
		}
		s.do(a, next, at)
		if next[a.ID] == (Entry{}) {
			delete(next, a.ID)
		}
	}
	s.ledger = next
	return done
}

// do carries out one action. The ledger has what is about to be written, then the side is, and then the ledger has what came of it.
func (s *sides) do(a Action, next Ledger, at stop) {
	about, came := next[a.ID], both(a.File)
	switch a.Do {
	case Export, RemoveFile:
		about.Wrote, came = &Write{To: a.App, From: string(a.File)}, written(a.App)
	case Import, RemoveObject:
		about.Gave = &Write{To: a.File, From: s.app[a.ID].Revision}
	case Agree, Forget:
	default:
		return
	}
	if at == beforeTheWrite {
		next[a.ID] = about
		return
	}
	switch a.Do {
	case Export:
		s.files[a.ID] = a.App
	case RemoveFile:
		delete(s.files, a.ID)
	case Import:
		s.app[a.ID] = Object{Hash: a.File, Revision: "written"}
	case RemoveObject:
		delete(s.app, a.ID)
	}
	if next[a.ID] = came; at == beforeTheLedger {
		next[a.ID] = about
	}
}

// want makes a pass and checks what it did.
func (s *sides) want(t *testing.T, whole bool, want map[string]int) {
	t.Helper()
	if got := s.pass(whole); !maps.Equal(got, want) {
		t.Errorf("the pass did %v, want %v", got, want)
	}
}

// did names a kind of action with its reason, as pass does.
func did(do Do, why Why) string { return string(do) + ": " + string(why) }

func TestRemovalsAreHeldBackWhenThereAreTooManyOrASideLostAll(t *testing.T) {
	const n = 5
	for _, c := range []struct {
		name       string
		app, files int // how many of the n are still there
		most       int
		want       map[string]int
	}{
		{name: "as many objects as allowed", app: 2, files: n, most: 3, want: map[string]int{string(RemoveFile): 3}},
		{name: "one object too many", app: 1, files: n, most: 3, want: map[string]int{did(Hold, TooManyRemovals): 4}},
		{name: "none allowed", app: 4, files: n, want: map[string]int{did(Hold, TooManyRemovals): 1}},
		{name: "the application has none of them", files: n, most: 100, want: map[string]int{did(Hold, AppLost): n}},
		{name: "as many files as allowed", app: n, files: 2, most: 3, want: map[string]int{string(RemoveObject): 3}},
		{name: "one file too many", app: n, files: 1, most: 3, want: map[string]int{did(Hold, TooManyRemovals): 4}},
		{name: "the directory has none of them", app: n, most: 100, want: map[string]int{did(Hold, FilesLost): n}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := step(n, Options{RemoveObjects: true, MaxRemovals: c.most})
			s.loseObjects(c.app, n)
			s.loseFiles(c.files, n)
			s.want(t, true, c.want)
		})
	}
}

// An application with an empty database looks as if everything had been removed, and still does when somebody makes the first object in it.
func TestWhatIsHeldBackStaysHeldBack(t *testing.T) {
	const n = 8
	for _, c := range []struct {
		name string
		lose func(s *sides, from, to int)
		add  func(s *sides, id string)
		why  Why
		// took is what is done with an object that is new on the side that lost the others.
		took Do
	}{
		{name: "the objects", lose: (*sides).loseObjects, add: func(s *sides, id string) { s.app[id] = Object{Hash: v2} }, why: AppLost, took: Export},
		{name: "the files", lose: (*sides).loseFiles, add: func(s *sides, id string) { s.files[id] = v2 }, why: FilesLost, took: Import},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := step(n, Options{RemoveObjects: true, MaxRemovals: 100})
			c.lose(s, 0, n)
			held := map[string]int{did(Hold, c.why): n}
			c.add(s, "new")
			s.want(t, true, map[string]int{string(c.took): 1, did(Hold, c.why): n})
			s.want(t, true, held)
			s.want(t, true, held)

			// What a person removes afterwards goes, beside what is held back.
			c.add(s, "new2")
			s.pass(true)
			s.pass(true)
			delete(s.app, "new2")
			if c.took == Import {
				s.app["new2"] = Object{Hash: v2}
				delete(s.files, "new2")
			}
			after := s.pass(true)
			if after[string(RemoveFile)]+after[string(RemoveObject)] != 1 || after[did(Hold, c.why)] != n {
				t.Errorf("the pass did %v, want one removal and %d held back", after, n)
			}
		})
	}
}

// A timer pass removes no object. It still has to see that the directory lost everything: a new object that it exports is there at the next look.
func TestAPassThatRemovesNothingHoldsBackToo(t *testing.T) {
	const n = 8
	s := step(n, Options{RemoveObjects: true, MaxRemovals: 100})
	s.loseFiles(0, n)
	s.app["new"] = Object{Hash: v1}
	s.want(t, false, map[string]int{string(Export): 1, did(Hold, FilesLost): n})
	s.want(t, true, map[string]int{did(Hold, FilesLost): n})
}

// Also in the first pass, which cannot tell yet whether a file is gone or is only being written.
func TestTheFirstPassHoldsBackToo(t *testing.T) {
	const n = 8
	s := step(n, Options{RemoveObjects: true, MaxRemovals: 100})
	s.loseFiles(0, n)
	_, s.ledger = Plan(s.app, Files{Now: s.files}, s.ledger, nil, s.o)
	s.files["new"], s.app["new"], s.ledger["new"] = v1, Object{Hash: v1}, both(v1)
	s.want(t, true, map[string]int{did(Hold, FilesLost): n})
}

// An object that was never on both sides says nothing of what a side had. This one was written a moment ago, and a pull may be writing its file.
func TestAnObjectThatWasNeverOnBothSidesIsNoSignThatASideIsWhole(t *testing.T) {
	const n = 4
	s := step(n, Options{RemoveObjects: true, MaxRemovals: 100})
	s.loseObjects(0, n)
	s.app["new"], s.ledger["new"] = Object{Hash: v2}, wrote(Entry{}, v1)
	actions, _ := Plan(s.app, Files{Now: s.files}, s.ledger, nil, s.o)
	if len(actions) != n+1 || actions[0].Do != Wait || actions[n].Do != Hold {
		t.Errorf("the plan is %v, want the new one to wait and the others held back", actions)
	}

	// Nor is its file one that the directory lost.
	s = step(n, Options{RemoveObjects: true})
	s.app["new"], s.ledger["new"] = Object{Hash: v2}, wrote(Entry{}, v1)
	if _, next := Plan(s.app, Files{Now: s.files}, s.ledger, nil, s.o); next["new"].Held != "" {
		t.Errorf("the entry is %+v, and nothing was removed", next["new"])
	}
}

func TestTheNumberOfRemovalsIsTheOneOfWhatIsMissing(t *testing.T) {
	const n, most = 20, 10
	s := step(n, Options{MaxRemovals: most})
	s.loseObjects(0, most+1)
	// Two of them were changed in Git as well. They are missing in the application all the same.
	s.files[name(0)], s.files[name(1)] = v2, v2
	s.want(t, true, map[string]int{did(Hold, TooManyRemovals): most - 1, did(Conflict, RemovedInApp): 2})

	// Somebody removes some of the files, and the others are not enough to be too many. They were never looked at one by one.
	s.loseFiles(2, 5)
	s.want(t, true, map[string]int{string(Forget): 3, did(Hold, TooManyRemovals): most - 4, did(Conflict, RemovedInApp): 2})
	s.want(t, true, map[string]int{did(Hold, TooManyRemovals): most - 4, did(Conflict, RemovedInApp): 2})

	// Nor when the two are again as they were.
	s.files[name(0)], s.files[name(1)] = v1, v1
	s.want(t, true, map[string]int{did(Hold, TooManyRemovals): most - 2})

	// What a person removes now counts by itself.
	s.loseObjects(most+1, most+4)
	s.want(t, true, map[string]int{string(RemoveFile): 3, did(Hold, TooManyRemovals): most - 2})
}

// What is gone on both sides was removed on both, and is nothing to hold back.
func TestWhatIsGoneOnBothSidesIsNotCounted(t *testing.T) {
	const most = 3
	s := step(10, Options{MaxRemovals: most})
	s.loseObjects(0, 5)
	s.loseFiles(0, 4)
	s.want(t, true, map[string]int{string(Forget): 4, string(RemoveFile): 1})
}

// A removal that was let through, and is not finished, is none of the next ones.
func TestARemovalThatIsNotFinishedIsNotCountedAgain(t *testing.T) {
	s := step(5, Options{RemoveObjects: true, MaxRemovals: 1})
	s.app[name(0)], s.ledger[name(0)] = Object{Hash: v1, Revision: "r"}, Entry{App: v1, Left: "r"}
	s.loseFiles(0, 2)
	s.want(t, true, map[string]int{string(RemoveObject): 2})
}

// The application has it still, and so has not lost everything.
func TestAnObjectWhoseRemovalIsNotFinishedIsThere(t *testing.T) {
	s := step(3, Options{RemoveObjects: true, MaxRemovals: 2})
	s.app[name(0)], s.ledger[name(0)] = Object{Hash: v1, Revision: "r"}, Entry{App: v1, Left: "r"}
	s.loseFiles(0, 1)
	s.loseObjects(1, 3)
	s.want(t, true, map[string]int{string(RemoveObject): 1, string(RemoveFile): 2})
}

func TestAnObjectThatIsBackIsNoLongerHeldBack(t *testing.T) {
	const n = 8
	s := step(n, Options{MaxRemovals: 10})
	s.loseObjects(0, n)
	s.want(t, true, map[string]int{did(Hold, AppLost): n})
	for i := range n {
		s.app[name(i)] = Object{Hash: v1}
	}
	s.want(t, true, map[string]int{})
	s.loseObjects(0, 1)
	s.want(t, true, map[string]int{string(RemoveFile): 1})
}

func TestWhatIsHeldBackIsSettledInGit(t *testing.T) {
	s := step(3, Options{MaxRemovals: 10})
	s.loseObjects(0, 3)
	s.want(t, true, map[string]int{did(Hold, AppLost): 3})
	s.loseFiles(0, 3)
	s.want(t, true, map[string]int{string(Forget): 3})
	if len(s.ledger) != 0 {
		t.Errorf("the ledger still has %v", s.ledger)
	}
}

// A removal that is held back does not hold back the rest of the pass.
func TestAChangeIsCarriedOutBesideRemovalsThatAreHeldBack(t *testing.T) {
	s := step(5, Options{MaxRemovals: 1})
	s.loseObjects(1, 5)
	s.files[name(0)] = v2
	s.want(t, true, map[string]int{string(Import): 1, did(Hold, TooManyRemovals): 4})
}

// What the application was given and never listed was not removed by a person: the driver may have put it where its list does not look.
func TestAnImportThatWasNeverListedRemovesNoFile(t *testing.T) {
	imported := Entry{App: v1, File: v1, Held: NotListed}
	got, next := planOne(Object{}, asked(v1), imported, Options{})
	check(t, got, Hold, NotListed)
	if next != imported {
		t.Errorf("the entry is %+v, want it as it was", next)
	}
	got, next = planOne(Object{Hash: v1}, asked(v1), imported, Options{})
	check(t, got, "", "")
	if next != both(v1) {
		t.Errorf("the entry is %+v once it was listed, want %+v", next, both(v1))
	}
}

func TestTheOrderIsTheOneOfTheIDs(t *testing.T) {
	app := map[string]Object{}
	for i := range 20 {
		app[name(i)] = Object{Hash: v1}
	}
	got, _ := Plan(app, Files{Whole: true}, nil, nil, Options{})
	if len(got) != 20 || !slices.IsSortedFunc(got, func(a, b Action) int { return slices.Compare([]byte(a.ID), []byte(b.ID)) }) {
		t.Errorf("the plan has %d actions, want 20 in the order of their IDs: %v", len(got), got)
	}
}

// A person can end a conflict by choosing a side for one object. What the other side has then counts as what both last had.
func TestAPersonTakesASide(t *testing.T) {
	removing := Options{RemoveObjects: true}
	mine, edited, theirs := Object{Hash: v2, Revision: "r2"}, Object{Hash: v1, Revision: "r2", Edited: true}, Object{Hash: v1, Revision: "r1"}
	overApp, taken := Entry{App: v2, File: v2, Left: "r2"}, func(e Entry) Entry { e.Held = Chosen; return e }
	for _, c := range []struct {
		name    string
		side    Winner
		app     Object
		file    Hash
		entry   Entry
		options Options
		do      Do
		why     Why
		next    Entry
	}{
		{name: "Git, where both changed", side: GitWins, app: mine, file: v3, entry: both(v1), do: Import, why: Chosen, next: overApp},
		{name: "the application, where both changed", side: AppWins, app: mine, file: v3, entry: both(v1), do: Export, why: Chosen, next: both(v3)},
		{name: "Git, where both are new", side: GitWins, app: mine, file: v3, do: Import, why: Chosen, next: overApp},
		{name: "the application, where both are new", side: AppWins, app: mine, file: v3, do: Export, why: Chosen, next: both(v3)},
		{name: "Git, although the application wins otherwise", side: GitWins, app: mine, file: v3, entry: both(v1), options: Options{OnConflict: AppWins}, do: Import, why: Chosen, next: overApp},
		{name: "the application, although Git wins otherwise", side: AppWins, app: mine, file: v3, entry: both(v1), options: Options{OnConflict: GitWins}, do: Export, why: Chosen, next: both(v3)},

		{name: "Git, over a removal", side: GitWins, file: v2, entry: both(v1), do: Import, why: Chosen},
		{name: "a removal in the application", side: AppWins, file: v2, entry: both(v1), do: RemoveFile, why: Chosen, next: taken(both(v2))},
		{name: "a removal in Git", side: GitWins, app: mine, entry: both(v1), options: removing, do: RemoveObject, why: Chosen, next: taken(overApp)},
		{name: "a removal in Git, without the opt-in", side: GitWins, app: mine, entry: both(v1), do: Keep, why: NotRemoved, next: both(v1)},
		{name: "a removal in Git that was held back, without the opt-in", side: GitWins, app: theirs, entry: Entry{App: v1, File: v1, Held: FilesLost}, do: Keep, why: NotRemoved, next: Entry{App: v1, File: v1, Held: FilesLost}},
		{name: "Git, which never had the object, without the opt-in", side: GitWins, app: mine, do: Keep, why: NotRemoved},
		{name: "the application, over a removal", side: AppWins, app: mine, entry: both(v1), do: Export, why: Chosen},

		{name: "Git, over an edit that is not published", side: GitWins, app: edited, file: v2, entry: both(v1), do: Import, why: Chosen, next: Entry{App: v1, File: v1, Left: "r2"}},
		{name: "the application, beside an edit that is not published", side: AppWins, app: edited, file: v2, entry: both(v1), do: Export, why: Chosen, next: both(v2)},
		{name: "Git, over what a call left in part", side: GitWins, app: mine, file: v3, entry: part(open(both(v1))), do: Import, why: Chosen, next: overApp},
		{name: "what a call left in part", side: AppWins, app: mine, file: v3, entry: part(open(both(v1))), do: Export, why: Chosen, next: both(v3)},
		{name: "a call that was cut off", side: AppWins, app: mine, file: v3, entry: gave(both(v1), v3), do: Export, why: Chosen, next: both(v3)},
		{name: "the application, beside what a call that failed left", side: AppWins, app: theirs, file: v2, entry: Entry{App: v1, File: v1, Left: "r1"}, do: Export, why: Chosen, next: Entry{App: v2, File: v2, Left: "r1"}},
		{name: "the application, where only Git changed", side: AppWins, app: theirs, file: v2, entry: both(v1), do: Export, why: Chosen, next: both(v2)},
		{name: "Git, where only the application changed", side: GitWins, app: mine, file: v1, entry: both(v1), do: Import, why: Chosen, next: overApp},

		{name: "Git, for a removal that was held back", side: GitWins, app: theirs, entry: Entry{App: v1, File: v1, Held: TooManyRemovals}, options: removing, do: RemoveObject, why: Chosen, next: taken(Entry{App: v1, File: v1, Left: "r1"})},
		{name: "the application, for a removal in Git that was held back", side: AppWins, app: theirs, entry: Entry{App: v1, File: v1, Held: FilesLost}, options: removing, do: Export, why: Chosen},
		{name: "a removal in the application that was held back", side: AppWins, file: v1, entry: Entry{App: v1, File: v1, Held: AppLost}, do: RemoveFile, why: Chosen, next: taken(both(v1))},
		{name: "Git, for a removal in the application that was held back", side: GitWins, file: v1, entry: Entry{App: v1, File: v1, Held: AppLost}, do: Import, why: Chosen},

		{name: "a side of two that are the same", side: GitWins, app: theirs, file: v1, entry: both(v1), next: both(v1)},
		{name: "a side of two that became the same", side: AppWins, app: mine, file: v2, entry: open(both(v1)), do: Agree, next: open(both(v1))},
		{name: "a side of what is on neither", side: GitWins, entry: both(v1), do: Forget, next: both(v1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, next := planTaking(c.side, c.app, asked(c.file), c.entry, c.options)
			check(t, got, c.do, c.why)
			if next != c.next {
				t.Errorf("the entry is %+v, want %+v", next, c.next)
			}
		})
	}
}

// A person asks at any time, also while a pull writes.
func TestAFileThatMayStillBeWrittenIsNotTaken(t *testing.T) {
	app := Object{Hash: v2, Revision: "r2"}
	for _, side := range []Winner{GitWins, AppWins} {
		for name, before := range map[string]map[string]Hash{"no pass before": nil, "another file before": hashes(v1)} {
			got, next := planTaking(side, app, Files{Now: hashes(v3), Before: before}, both(v1), Options{})
			check(t, got, Wait, FileMoving)
			if next != both(v1) {
				t.Errorf("%s, %s: the entry is %+v, want it as it was", side, name, next)
			}
		}
		got, _ := planTaking(side, app, Files{Now: hashes(v3), Before: hashes(v3)}, both(v1), Options{})
		if got.Why != Chosen {
			t.Errorf("%s: a file that rests is not taken: %+v", side, got)
		}
	}
	// A file that has the version that both had is not one that is being written. It still has to rest before it is imported.
	got, _ := planTaking(AppWins, Object{}, Files{Now: hashes(v1)}, Entry{App: v1, File: v1, Held: AppLost}, Options{})
	check(t, got, RemoveFile, Chosen)
	got, next := planTaking(GitWins, app, Files{Now: hashes(v1)}, both(v1), Options{})
	check(t, got, Wait, FileMoving)
	got, _ = planOne(app, Files{Now: hashes(v1), Before: hashes(v1)}, next, Options{})
	check(t, got, Import, "")
}

// The choice is for what the two sides have now. Whoever goes on from the side that was not taken is in conflict with the other, as before.
func TestWhatAPersonTookIsNoRuleForWhatComesLater(t *testing.T) {
	_, next := planTaking(GitWins, Object{Hash: v2, Revision: "r2"}, asked(v3), both(v1), Options{})
	for name, c := range map[string]struct {
		app  Object
		file Hash
		do   Do
		why  Why
	}{
		"the import failed":                           {app: Object{Hash: v2, Revision: "r2"}, file: v3, do: Import},
		"the import failed, and Git went on":          {app: Object{Hash: v2, Revision: "r2"}, file: v1, do: Import},
		"the application went on":                     {app: Object{Hash: v1, Revision: "r3"}, file: v3, do: Conflict, why: BothChanged},
		"a person began an edit in the application":   {app: Object{Hash: v2, Revision: "r3", Edited: true}, file: v3, do: Conflict, why: UnpublishedEdit},
		"the object was removed from the application": {file: v3, do: Conflict, why: RemovedInApp},
	} {
		got, _ := planOne(c.app, asked(c.file), next, Options{})
		if got.Do != c.do || got.Why != c.why {
			t.Errorf("%s: do %q because %q, want %q because %q", name, got.Do, got.Why, c.do, c.why)
		}
	}
}

// A choice that could do nothing is no choice for the day on which removals are allowed, or on which Git has the object again.
func TestAChoiceThatRemovesNothingIsNotKept(t *testing.T) {
	app := Object{Hash: v2, Revision: "r2", Edited: true}
	got, next := planTaking(GitWins, app, asked(""), both(v1), Options{})
	check(t, got, Keep, NotRemoved)
	got, _ = planOne(app, asked(""), next, Options{RemoveObjects: true})
	check(t, got, Conflict, RemovedInGit)
	got, _ = planOne(app, asked(v3), next, Options{})
	check(t, got, Conflict, BothChanged)
}

// A removal that a person named is carried out once the file rests, and is not counted with the others.
func TestARemovalThatAPersonTookIsNotHeldBackAgain(t *testing.T) {
	object := Object{Hash: v1, Revision: "r1"}
	app, ledger := map[string]Object{}, Ledger{}
	for _, id := range []string{"a", "b", "c", "d"} {
		app[id], ledger[id] = object, both(v1)
	}
	files := Files{Now: map[string]Hash{"d": v1}, Before: map[string]Hash{"d": v1}}
	o := Options{RemoveObjects: true, MaxRemovals: 1}
	actions, held := Plan(app, files, ledger, nil, o)
	if len(actions) != 3 || actions[0].Do != Hold {
		t.Fatalf("the plan is %v, want three removals that are held back", actions)
	}
	actions, next := Plan(app, files, held, map[string]Winner{"a": GitWins}, o)
	want := []Action{{ID: "a", Do: RemoveObject, Why: Chosen, App: v1}, {ID: "b", Do: Hold, Why: TooManyRemovals, App: v1}, {ID: "c", Do: Hold, Why: TooManyRemovals, App: v1}}
	if !slices.Equal(actions, want) {
		t.Errorf("the plan is %v, want %v", actions, want)
	}
	// The call failed. The removal needs no second word.
	actions, _ = Plan(app, files, next, nil, o)
	if want[0].Why = ""; !slices.Equal(actions, want) {
		t.Errorf("then the plan is %v, want %v", actions, want)
	}
}

// An application that lost everything, or a directory, has a new object soon, and a person takes a side of that one.
func TestAChoiceDoesNotHideThatASideLostEverything(t *testing.T) {
	ledger := Ledger{"a": both(v1), "b": both(v1)}
	o := Options{RemoveObjects: true, MaxRemovals: 10}
	files := map[string]Hash{"a": v1, "b": v1}
	for _, side := range []Winner{GitWins, AppWins} {
		actions, next := Plan(map[string]Object{"z": {Hash: v2, Revision: "r1"}}, Files{Now: files, Whole: true}, ledger, map[string]Winner{"z": side}, o)
		if len(actions) != 3 || actions[0].Why != AppLost || actions[1].Why != AppLost || actions[2].Why != Chosen {
			t.Errorf("%s was taken: the plan is %v, want that nothing else is removed", side, actions)
		}
		if next["a"].Held != AppLost || next["b"].Held != AppLost {
			t.Errorf("%s was taken: the ledger has %+v", side, next)
		}
		app := map[string]Object{"a": {Hash: v1, Revision: "r1"}, "b": {Hash: v1, Revision: "r1"}}
		actions, _ = Plan(app, Files{Now: map[string]Hash{"z": v2}, Whole: true}, ledger, map[string]Winner{"z": side}, o)
		if len(actions) != 3 || actions[0].Why != FilesLost || actions[1].Why != FilesLost || actions[2].Why != Chosen {
			t.Errorf("%s was taken: the plan is %v, want that nothing else is removed", side, actions)
		}
	}
}

// state is one object on both sides, with its entry and the settings.
type state struct {
	app   Object
	files Files
	entry Entry
	o     Options
}

func (s state) String() string {
	return fmt.Sprintf("application %+v, file %q (before %q, whole %t), entry %+v (wrote %+v, gave %+v), %+v",
		s.app, s.files.Now[id], s.files.Before[id], s.files.Whole, s.entry, s.entry.Wrote, s.entry.Gave, s.o)
}

// every calls f with every state of one object and every setting.
func every(f func(s state)) {
	versions := []Hash{"", v1, v2, v3}
	truth := []bool{false, true}
	entries := []Entry{
		{}, both(v1), {App: v1, File: v2},
		{App: v1, File: v2, Left: "r1"}, {App: v1, Left: "r1"}, {App: v1, File: v1, Left: "r1"}, gave(Entry{App: v1, File: v1, Left: "r1"}, v1),
		wrote(Entry{}, v2), wrote(both(v1), v2), wrote(both(v1), gone), wrote(Entry{App: v1, File: v2, Left: "r1"}, v3), written(v2), written(gone),
		gave(Entry{}, v2), gave(both(v1), v2), gave(both(v1), gone), gave(Entry{App: v1, File: v2, Left: "r1"}, v3),
		open(both(v1)), part(open(both(v1))), open(Entry{}), part(Entry{}), part(open(Entry{})), wrote(open(both(v1)), v3), gave(part(open(both(v1))), v3),
		{Wrote: &Write{To: v2, From: string(v3)}}, {Gave: &Write{To: v2, From: "r1"}}, {App: v1, File: v1, Gave: &Write{To: v2}},
		{App: v1, File: v1, Held: AppLost}, {App: v1, File: v2, Held: NotListed},
	}
	for _, app := range versions {
		for _, revision := range []string{"r1", "r2"} {
			for _, edited := range truth {
				object := Object{Hash: app, Revision: revision, Edited: edited}
				if app == "" {
					if object = (Object{}); edited || revision == "r2" {
						continue
					}
				}
				for _, now := range versions {
					for _, before := range versions {
						for _, whole := range truth {
							for _, e := range entries {
								for _, wins := range []Winner{Nobody, GitWins, AppWins} {
									for _, remove := range truth {
										f(state{
											app:   object,
											files: Files{Now: hashes(now), Before: hashes(before), Whole: whole}, entry: e,
											o: Options{OnConflict: wins, RemoveObjects: remove, MaxRemovals: 10},
										})
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

// looked is a state with what was decided for it.
type looked struct {
	state
	got    Action
	next   Entry
	writes bool
	// moving says that a pull may be writing the file, and edited that a person has an edit in the application that is not published.
	appChanged, fileChanged, moving, edited bool
	// again says that both sides have the same version, and that a call which failed left something beside it. It is made again, and writes over
	// nothing that a person made.
	again bool
}

func (l looked) String() string {
	return fmt.Sprintf("%s: %q because %q, and the entry is %+v", l.state, l.got.Do, l.got.Why, l.next)
}

func lookAt(s state) looked {
	got, next := planOne(s.app, s.files, s.entry, s.o)
	file := s.files.Now[id]
	// What was written and is not there counts as a change of both: nobody knows who made what is there, and what they had seen.
	unsure := next.Wrote != nil || next.Open || next.Part
	return looked{
		state: s, got: got, next: next,
		writes:      slices.Contains([]Do{Export, Import, RemoveFile, RemoveObject}, got.Do),
		appChanged:  s.app.Hash != next.App || unsure,
		fileChanged: file != next.File || next.Left != "" || unsure,
		moving:      !s.files.Whole && s.files.Before[id] != file,
		edited:      s.app.Edited && s.app.Revision != next.Left,
		again:       file != "" && s.app.Hash == file && next.Left != "" && s.app.Revision == next.Left,
	}
}

func TestWhatIsNeverWritten(t *testing.T) {
	every(func(s state) {
		l := lookAt(s)
		toApp := l.got.Do == Import || l.got.Do == RemoveObject
		for what, broken := range map[string]bool{
			"equal sides are written":                                          l.writes && s.app.Hash == s.files.Now[id] && !l.again,
			"a call that failed counts as done":                                l.again && l.got.Do != Import && !l.moving,
			"one of two changes is lost":                                       l.writes && s.o.OnConflict == Nobody && l.appChanged && l.fileChanged && !l.again,
			"an unpublished edit is lost":                                      toApp && l.edited && s.o.OnConflict != GitWins,
			"a file that may be half written is used or written over":          l.writes && l.fileChanged && l.moving,
			"a side that did not change is taken for the newer one":            (l.got.Do == Import && !l.fileChanged) || (l.got.Do == Export && !l.appChanged),
			"an object is removed without the opt-in, or outside the hook":     l.got.Do == RemoveObject && (!s.o.RemoveObjects || !s.files.Whole),
			"what is held back is removed":                                     (l.got.Do == RemoveObject || l.got.Do == RemoveFile) && l.next.Held != "",
			"what a call left is taken for the work of a person":               l.next.Part && (l.got.Do == Export || l.got.Do == RemoveFile),
			"an object that both sides have, or neither, is taken for removed": l.got.Do == Hold && (s.app.Hash == "") == (s.files.Now[id] == ""),
		} {
			if broken {
				t.Errorf("%s: %s", what, l)
			}
		}
	})
}

func TestNothingIsPassedOverInSilence(t *testing.T) {
	every(func(s state) {
		l := lookAt(s)
		if l.got.Do == "" && (l.appChanged || l.fileChanged) {
			t.Errorf("a change has no action: %s", l)
		}
		if l.next.Gave != nil || (l.next.Wrote != nil && !l.moving) {
			t.Errorf("both sides were looked at, and the ledger does not say what became of a write: %s", l)
		}
		// What is done has a reason where it goes over a change of the other side, and what is not done always has one.
		reason := !l.writes && !slices.Contains([]Do{"", Agree, Forget}, l.got.Do)
		switch l.got.Do {
		case Import, RemoveObject:
			reason = l.appChanged && !l.again || l.edited
		case Export, RemoveFile:
			reason = l.fileChanged
		}
		if (l.got.Why != "") != reason {
			t.Errorf("a reason is missing, or there is one too many: %s", l)
		}
	})
}

func TestWhatAPersonTookWins(t *testing.T) {
	every(func(s state) {
		file := s.files.Now[id]
		moving := !s.files.Whole && s.files.Before[id] != file
		_, seen := planOne(s.app, s.files, s.entry, s.o)
		for side, loses := range map[Winner][]Do{GitWins: {Import, RemoveObject}, AppWins: {Export, RemoveFile}} {
			got, next := planTaking(side, s.app, s.files, s.entry, s.o)
			writes := slices.Contains([]Do{Export, Import, RemoveFile, RemoveObject}, got.Do)
			for what, broken := range map[string]bool{
				"the side that was taken is written":                      writes && !slices.Contains(loses, got.Do) && s.app.Hash != file,
				"a file that may be half written is used or written over": writes && moving && (file != seen.File || side == GitWins),
				"an object is removed without the opt-in":                 got.Do == RemoveObject && !s.o.RemoveObjects,
				"it is not done":                     !writes && !moving && s.app.Hash != file && (got.Do != Keep || s.o.RemoveObjects),
				"nothing came of it, and it is kept": got.Do == Keep && next != seen,
				"nothing says why":                   writes && got.Why != Chosen && s.app.Hash != file || !writes && got.Why == Chosen,
				"the ledger could not be read again": (next.App == "") != (next.File == "") && (next.File != "" || next.Left == ""),
			} {
				if broken {
					t.Errorf("%s was taken, and %s: %s: %q because %q, and the entry is %+v", side, what, s, got.Do, got.Why, next)
				}
			}
		}
	})
}

// sides gives the state as sides, for more than one pass.
func (s state) sides() *sides {
	out := &sides{app: map[string]Object{other: {Hash: v1}}, files: maps.Clone(s.files.Now), ledger: Ledger{other: both(v1)}, o: s.o}
	if s.app.Hash != "" {
		out.app[id] = s.app
	}
	if s.entry != (Entry{}) {
		out.ledger[id] = s.entry
	}
	return out
}

func TestAPlanThatWasCarriedOutLeavesNothingToDo(t *testing.T) {
	every(func(s state) {
		all := s.sides()
		first := all.pass(true)
		again := all.pass(true)
		for what := range again {
			if _, before := first[what]; !before || slices.Contains([]string{string(Export), string(Import), string(RemoveFile), string(RemoveObject)}, what) {
				t.Errorf("%s: after %v comes %v", s, first, again)
			}
		}
	})
}

// Wherever a pass is stopped, what comes out after the next ones is the same.
func TestAStopChangesNothingInTheEnd(t *testing.T) {
	every(func(s state) {
		whole := s.sides()
		whole.pass(true)
		whole.pass(true)
		for _, at := range []stop{beforeTheWrite, beforeTheLedger} {
			stopped := s.sides()
			stopped.passUntil(true, at)
			stopped.pass(true)
			stopped.pass(true)
			if whole.app[id].Hash != stopped.app[id].Hash || whole.files[id] != stopped.files[id] || whole.ledger[id] != stopped.ledger[id] {
				t.Errorf("%s: with a stop at %d the end is %+v, %q and %+v, want %+v, %q and %+v", s, at,
					stopped.app[id], stopped.files[id], stopped.ledger[id], whole.app[id], whole.files[id], whole.ledger[id])
			}
		}
	})
}
