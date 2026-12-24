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
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// App is an application, as its driver sees it. Each call has to end by itself, also when the application hangs. The bridge does not cut one off:
// an object that was left halfway is one that a person has to look at. Once a call has ended, also with an error, nothing of it is written any more.
// What would come later looks like the work of a person.
type App interface {
	// List gives every object of the application. When it cannot give all of them it gives an error: what is missing in a list counts as removed.
	// What a call wrote is in every list after it: a copy of the database that lags behind looks as if a person had taken it back.
	List(ctx context.Context) ([]Listed, error)
	// Put writes the objects, in one call for many of them, because a call can cost seconds. It gives a reply for each, by ID. Of one that has
	// none it is not known whether it was written, and the next pass looks. With an error the call failed as a whole, for all that have no reply
	// of their own.
	//
	// An object that is no longer at the revision of its change is not written. One that is written keeps its ID, and is there all the time: an
	// object that is gone counts as one that a person removed. It also keeps what the canonical form leaves out, which the bridge does not see.
	Put(ctx context.Context, changes []Change) (map[string]Reply, error)
	// Remove removes the objects, with the same rules. The changes have no body.
	Remove(ctx context.Context, changes []Change) (map[string]Reply, error)
}

// Listed is an object that the application has.
type Listed struct {
	ID string
	// Body is the object as the application writes it.
	Body []byte
	// Revision is whatever text the driver needs to see that the object was written since, and is never empty. Every write has to give another one,
	// also one that brings back what was there before, and one that saves an edit which is not published (see Object).
	Revision string
	// Edited says that the application holds an edit of the object that is not in Body (see Object).
	Edited bool
}

// Change is an object that the application is to have.
type Change struct {
	ID string
	// Body is the object in its canonical form.
	Body []byte
	// Revision is the one that was listed, and is empty for an object that the application does not have.
	Revision string
}

// Reply is what became of a change.
type Reply struct {
	// Now is the object as this call left it, the way List gives it, and not as somebody left it since: a driver that cannot tell leaves the reply
	// out. The application may have made something else of it than what it was given. It is nil when the call wrote nothing of the object, and
	// after a removal. A call that wrote it and failed then, as when a workflow is saved and not published, gives it beside the error.
	Now *Listed
	// Err is why the application does not have all of the change.
	Err error
}

// Settings is what a bridge works with.
type Settings struct {
	// Volume is the directory that holds the two others. It is one mount, since a file cannot be renamed from one to another.
	Volume string
	// Synced is the directory of the files, relative to Volume. It is the one that the Treebind syncs, and not one inside it, which a pull can
	// replace. State is the one of the bridge's own, which is made when it is not there, and is in nothing that a Treebind syncs.
	Synced, State string
	App           App
	// Canonical gives the form in which an object is compared and written, for what the application lists and for what a file holds.
	Canonical func(id string, raw []byte) ([]byte, error)
	Options   Options
}

// Bridge keeps an application and a directory in step. Its passes are made one after the other, by one caller.
type Bridge struct {
	s      Settings
	volume *os.Root
	// state is the state directory, and stateDir the same one as a file. lock is held for as long as the bridge is open.
	state          *os.Root
	stateDir, lock *os.File
	// staged is the name in the state directory under which this bridge writes a file before it renames it to its place.
	staged string
	// asked says that the agent or a person has asked for a pass since the bridge was opened.
	asked bool
	// before is what the pass before left of the files, and nil before the first.
	before map[string]Hash
	// unsaved is the ledger of a pass that could not write it, and nil when it is on the disk.
	unsaved Ledger
	// resting has the imports that failed and are not to be tried again yet.
	resting map[string]rest
	// known has the version of each text that the last pass read, and passes counts them. To bring a text into its form is most of the work of a
	// pass, and in most of them no text is new.
	known  map[text]known
	passes int
	// toDisk is toDisk, but in a test.
	toDisk func(*os.File) error
}

// ErrInUse is the error of Open when another bridge works on the directory.
var ErrInUse = errors.New("another bridge works on this directory")

// Open makes a bridge, and takes its directory for as long as it is open.
func Open(s Settings) (*Bridge, error) { return openWith(s, toDisk) }

func openWith(s Settings, toDisk func(*os.File) error) (*Bridge, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	volume, err := os.OpenRoot(s.Volume)
	if err != nil {
		return nil, err
	}
	b := &Bridge{s: s, volume: volume, staged: stagedPrefix + rand.Text(), known: map[text]known{}, toDisk: toDisk}
	if err := b.take(); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

// agentDir is the directory of the sync agent at the root of a claim.
const agentDir = ".treebind"

func (s Settings) check() error {
	switch {
	case s.App == nil || s.Canonical == nil:
		return errors.New("a bridge needs an application and a canonical form")
	case s.Options.OnConflict != Nobody && s.Options.OnConflict != GitWins && s.Options.OnConflict != AppWins:
		return fmt.Errorf("%q cannot win a conflict", s.Options.OnConflict)
	case !filepath.IsLocal(s.Synced) || !filepath.IsLocal(s.State):
		return fmt.Errorf("the directories %q and %q are not both inside the volume", s.Synced, s.State)
	case within(s.Synced, s.State) || within(s.State, s.Synced):
		return fmt.Errorf("one of the directories %q and %q is inside the other", s.Synced, s.State)
	case within(agentDir, s.State) || within(agentDir, s.Synced):
		return fmt.Errorf("%s belongs to the sync agent", agentDir)
	}
	return nil
}

// within says whether the directory is the other one or is inside it.
func within(outer, inner string) bool {
	relative, err := filepath.Rel(outer, inner)
	return err == nil && filepath.IsLocal(relative)
}

const (
	// stateMode is the mode of the files of the state directory. They hold no secret, and an image whose user has another ID still has the
	// group of the volume. The umask of the program has to leave the group its rights, as the one of the agent does.
	stateMode = 0o660
	// stagedPrefix is the start of the name of a staged file. The rest is another one for each bridge: where a lock does not hold, as on some
	// network file systems, two of them would write each other's content to a file.
	stagedPrefix = "staged."
)

// take opens the state directory, and locks it. The lock goes with the process, however that ends. It is not the writer lock of the agent
// (docs/adr/0012), which has to hold between nodes: a volume that lets two pods write at once is for one bridge all the same.
func (b *Bridge) take() (err error) {
	if b.state, err = openDirectory(b.volume, b.s.State, true); err != nil {
		return err
	}
	if b.stateDir, err = b.state.Open("."); err != nil {
		return err
	}
	if b.lock, err = b.state.OpenFile("lock", os.O_RDWR|os.O_CREATE, stateMode); err != nil {
		return fmt.Errorf("the state directory cannot be locked: %w", err)
	}
	if err := syscall.Flock(int(b.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = ErrInUse
		}
		return fmt.Errorf("the state directory cannot be locked: %w", err)
	}
	// What a bridge that was stopped had staged.
	names, err := b.stateDir.Readdirnames(-1)
	for _, name := range names {
		if strings.HasPrefix(name, stagedPrefix) {
			err = errors.Join(err, b.state.Remove(name))
		}
	}
	// Its last ledger may not be on the disk for good yet, and this bridge goes on from it.
	return errors.Join(err, b.toDisk(b.stateDir))
}

// Close gives the directory back.
func (b *Bridge) Close() error {
	var errs []error
	for _, open := range []*os.File{b.lock, b.stateDir} {
		if open != nil {
			errs = append(errs, open.Close())
		}
	}
	if b.state != nil {
		errs = append(errs, b.state.Close())
	}
	return errors.Join(append(errs, b.volume.Close())...)
}

// Outcome is an action and how it went. An action that turned into a Wait is one whose file changed since it was planned.
type Outcome struct {
	Action
	Err error
}

// Result is what a pass did.
type Result struct {
	// NotStarted says that nothing was looked at, because the agent has still to ask for the first pass.
	NotStarted bool
	// NewLedger says that there was no ledger to read: this is the first pass on the volume, or the ledger was lost.
	NewLedger bool
	// Unknown has the IDs that a person named and that neither side has.
	Unknown []string
	// Outcomes has every object that is not as it was, in the order of the IDs, after those that cannot have a file and the files that can be no
	// object. Those have an ID that is none.
	Outcomes []Outcome
}

// Pass brings both sides in step once. whole is asked after the files were read, and says whether the agent was waiting all that time for the
// answer to its call, so that no pull can have been writing them. It is nil for a pass that the agent did not ask for, which is to begin
// some seconds after the one before: a file that both saw the same is taken for one that nobody is writing.
//
// With no ledger nothing is done until the agent has asked once. The agent makes its first call after the first checkout. Until then it can still
// write its files over what the bridge put into the directory, or refuse the directory because there is something in it.
//
// The result has what was done, also when an error ended the pass before its end.
func (b *Bridge) Pass(ctx context.Context, whole func() bool) (Result, error) {
	return b.pass(ctx, request{asked: whole != nil, whole: whole})
}

// PassForPerson is a pass that a person asked for. It can be the first one, and it tries again what failed. Otherwise it is one like those of the timer,
// and is to begin as long after the one before: unlike the agent a person can ask while a pull writes the files.
//
// take has the side that the person chose for some objects (see Plan). Where the action is to wait for the file, the choice is to be made again.
func (b *Bridge) PassForPerson(ctx context.Context, take map[string]Winner) (Result, error) {
	return b.pass(ctx, request{asked: true, take: take})
}

// request is who asked for a pass, and for what.
type request struct {
	asked bool
	whole func() bool
	take  map[string]Winner
}

func (b *Bridge) pass(ctx context.Context, r request) (Result, error) {
	b.asked = b.asked || r.asked
	ledger, lost, err := b.readLedger()
	if err != nil {
		return Result{}, err
	}
	if ledger == nil && !b.asked {
		return Result{NotStarted: true}, nil
	}
	b.passes++
	p := &pass{b: b, asked: r.asked, result: Result{NewLedger: ledger == nil || lost}}
	if p.files, err = b.openSynced(); err != nil {
		return p.result, err
	}
	err = p.run(ctx, ledger, r)
	return p.result, errors.Join(err, p.files.close())
}

// pass is one pass that is under way.
type pass struct {
	b     *Bridge
	asked bool
	files *directory
	// objects is what the application listed, and broken why one of them cannot be used.
	objects map[string]Listed
	broken  map[string]error
	ledger  Ledger
	// changed says that the ledger is to be written.
	changed bool
	resting map[string]rest
	result  Result
}

// run looks at both sides, plans, and carries it out: the files first, which takes little time, and then the application.
func (p *pass) run(ctx context.Context, ledger Ledger, r request) error {
	app, err := p.readApp(ctx)
	if err != nil {
		return err
	}
	now, strangers, err := p.files.list()
	if err != nil {
		return err
	}
	maps.DeleteFunc(p.b.known, func(_ text, k known) bool { return k.pass != p.b.passes })
	files := Files{Now: now, Before: p.b.before, Whole: r.whole != nil && r.whole()}
	if r.whole != nil && !files.Whole {
		// The agent gave up. The pass before may have been a moment ago, and says nothing about a file that is being written.
		files.Before = nil
	}
	for _, name := range strangers {
		p.result.Outcomes = append(p.result.Outcomes, Outcome{
			Action: Action{ID: name, Do: Import, File: unusable(unusableFile, nil)}, Err: errors.New("the name of the file is not the ID of an object"),
		})
	}
	for _, id := range slices.Sorted(maps.Keys(r.take)) {
		if app[id].Hash == "" && now[id] == "" {
			p.result.Unknown = append(p.result.Unknown, id)
		}
	}
	var actions []Action
	actions, p.ledger = Plan(app, files, ledger, r.take, p.b.s.Options)
	// A person whose pass failed is told so, and has chosen nothing.
	untaken := maps.Clone(p.ledger)
	if len(r.take) > 0 {
		_, untaken = Plan(app, files, ledger, nil, p.b.s.Options)
	}
	p.changed = p.result.NewLedger || p.b.unsaved != nil || !maps.Equal(p.ledger, ledger)
	// From here on it is what this pass leaves of the files.
	p.b.before = now
	for _, a := range actions {
		p.result.Outcomes = append(p.result.Outcomes, Outcome{Action: a})
	}
	return p.carryOut(ctx, untaken)
}

// readApp asks the application for its objects.
func (p *pass) readApp(ctx context.Context) (map[string]Object, error) {
	listed, err := p.b.s.App.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("the application did not list its objects: %w", err)
	}
	objects := map[string]Object{}
	p.objects, p.broken = map[string]Listed{}, map[string]error{}
	for _, l := range listed {
		if _, there := objects[l.ID]; there {
			return nil, fmt.Errorf("the application lists %q twice", l.ID)
		}
		if l.Revision == "" {
			return nil, fmt.Errorf("the application lists %q without a revision", l.ID)
		}
		if !isID(l.ID) {
			p.result.Outcomes = append(p.result.Outcomes, Outcome{
				Action: Action{ID: l.ID, Do: Export, App: unusable(unusableObject, nil)}, Err: errors.New("its ID is not a name for a file"),
			})
			continue
		}
		object := Object{Revision: l.Revision, Edited: l.Edited}
		if version, err := p.b.version(l.ID, l.Body); err != nil {
			object.Hash, p.broken[l.ID] = unusable(unusableObject, l.Body), err
		} else {
			object.Hash = version
		}
		objects[l.ID], p.objects[l.ID] = object, l
	}
	return objects, nil
}

// carryOut does what was planned. The ledger has what is about to be written before each side is, and what came of it after, so that a stop at any
// point leaves one that the next pass can go on from.
func (p *pass) carryOut(ctx context.Context, untaken Ledger) error {
	planned := maps.Clone(p.ledger)
	p.announce()
	if err := p.writeLedger(); err != nil {
		// Nothing is done, so nothing was announced either.
		p.b.unsaved, p.result.Outcomes = untaken, nil
		return err
	}
	p.toFiles(planned)
	p.resting = map[string]rest{}
	p.toApp(ctx, Import, p.b.s.App.Put)
	p.toApp(ctx, RemoveObject, p.b.s.App.Remove)
	p.b.resting = p.resting
	return p.writeLedger()
}

// keep puts an entry into the ledger.
func (p *pass) keep(id string, e Entry) {
	if e == (Entry{}) {
		delete(p.ledger, id)
	} else {
		p.ledger[id] = e
	}
	p.changed = true
}

// announce puts into the ledger what both sides have already, and what is about to be written to the files.
func (p *pass) announce() {
	for i := range p.result.Outcomes {
		o := &p.result.Outcomes[i]
		if o.Do == Export && o.Err == nil {
			o.Err = p.broken[o.ID]
		}
		if o.Err != nil {
			continue
		}
		switch o.Do {
		case Agree, Forget:
			p.keep(o.ID, Entry{App: o.App, File: o.File})
		case Export, RemoveFile:
			e := p.ledger[o.ID]
			e.Wrote = &Write{To: o.App, From: string(o.File)}
			p.keep(o.ID, e)
		}
	}
}

// toFiles writes and removes the files. One that was written has still to be found there by a later pass, and of one that was not the ledger has what it
// had before.
func (p *pass) toFiles(before Ledger) {
	for i := range p.result.Outcomes {
		o := &p.result.Outcomes[i]
		if o.Err != nil || (o.Do != Export && o.Do != RemoveFile) {
			continue
		}
		err := p.toFile(o)
		if err == nil {
			e := before[o.ID].inStep(o.App, Object{Revision: p.objects[o.ID].Revision})
			e.Wrote = &Write{To: o.App, From: string(o.App)}
			p.keep(o.ID, e)
		} else {
			p.keep(o.ID, before[o.ID])
		}
		o.went(err)
	}
}

// toFile brings the file of an object to what the application has.
func (p *pass) toFile(o *Outcome) error {
	if o.Do == RemoveFile {
		err := p.files.removeFile(o.Action)
		if err == nil {
			delete(p.b.before, o.ID)
		}
		return err
	}
	body, err := p.b.s.canonical(o.ID, p.objects[o.ID].Body)
	if err == nil {
		err = p.b.export(p.files, o.Action, body)
	}
	if err == nil {
		p.b.before[o.ID] = o.App
	}
	return err
}

// went keeps how an action went. One whose file changed meanwhile becomes a Wait, and is planned again.
func (o *Outcome) went(err error) {
	if errors.Is(err, errMoved) {
		o.Do, o.Why, err = Wait, FileMoving, nil
	}
	o.Err = err
}

// maxCall is how much one call of the application is given, 16 MiB, or one object that is larger.
const maxCall = 16 << 20

// caller is one of the two calls that write the application.
type caller func(context.Context, []Change) (map[string]Reply, error)

// toApp makes the calls for all the actions of a kind.
func (p *pass) toApp(ctx context.Context, do Do, call caller) {
	var changes []Change
	var outcomes []*Outcome
	size := 0
	send := func() {
		if len(changes) > 0 {
			p.send(ctx, call, changes, outcomes)
		}
		changes, outcomes, size = nil, nil, 0
	}
	for i := range p.result.Outcomes {
		o := &p.result.Outcomes[i]
		if o.Do != do || o.Err != nil {
			continue
		}
		found := p.files.look(o.ID)
		if found.hash != o.File {
			o.went(errMoved)
			continue
		}
		if o.Err = found.err; o.Err != nil || p.rests(o) {
			continue
		}
		var body []byte
		if o.File != "" {
			if body, o.Err = p.b.s.canonical(o.ID, found.raw); o.Err != nil {
				continue
			}
		}
		if size+len(body) > maxCall {
			send()
		}
		size += len(body)
		changes = append(changes, Change{ID: o.ID, Body: body, Revision: p.objects[o.ID].Revision})
		outcomes = append(outcomes, o)
	}
	send()
}

// send makes one call. The ledger has before it what the application is about to be given, or there is no call, and after it what the driver said.
func (p *pass) send(ctx context.Context, call caller, changes []Change, outcomes []*Outcome) {
	before := make([]Entry, 0, len(outcomes))
	for _, o := range outcomes {
		e := p.ledger[o.ID]
		before = append(before, e)
		e.Gave = &Write{To: o.File, From: p.objects[o.ID].Revision}
		p.keep(o.ID, e)
	}
	if err := p.writeLedger(); err != nil {
		for i, o := range outcomes {
			o.Err = err
			p.keep(o.ID, before[i])
		}
		return
	}
	replies, failed := call(ctx, changes)
	for i, o := range outcomes {
		reply, replied := replies[o.ID]
		switch {
		case replied:
			o.Err = p.learn(o.Action, before[i], reply)
		case failed != nil:
			o.Err = failed
		default:
			o.Err = errors.New("the driver did not say what became of it")
		}
		p.rest(o)
	}
	// One that cannot be written now is tried again before the next call, and at the end of the pass.
	_ = p.writeLedger()
}

// learn puts what a driver says into the ledger, and gives why the application does not have the change. Where it does not say enough the ledger stays
// with what the application was given. What it has now is not always that, so the two sides have a version each.
func (p *pass) learn(a Action, before Entry, r Reply) error {
	removed := a.Do == RemoveObject && r.Err == nil
	switch {
	case r.Now == nil && r.Err != nil:
		p.keep(a.ID, before)
		return r.Err
	case r.Now == nil && removed:
		p.keep(a.ID, Entry{})
		return nil
	case r.Now == nil:
		return errors.New("the driver did not say what the application has now")
	case removed:
		r.Err = errors.New("the application still has it")
	}
	now, err := p.b.now(a.ID, r.Now)
	if err != nil {
		return errors.Join(r.Err, err)
	}
	if r.Err == nil {
		p.keep(a.ID, Entry{App: now, File: a.File, Held: NotListed})
		return nil
	}
	e := Entry{App: now, File: a.File}
	if now == a.App {
		// Only an edit was saved, if anything. The application still has the version from before, and a person may have made that one.
		e = before
	}
	e.Left = r.Now.Revision
	p.keep(a.ID, e)
	return r.Err
}

// now gives the version of an object that a call left in the application.
func (b *Bridge) now(id string, l *Listed) (Hash, error) {
	switch {
	case l.ID != id:
		return "", fmt.Errorf("the application has it as %q now", l.ID)
	case l.Revision == "":
		return "", errors.New("the driver did not say at which revision it is now")
	}
	version, err := b.version(id, l.Body)
	if err != nil {
		return "", fmt.Errorf("what the application has now cannot be used: %w", err)
	}
	return version, nil
}

const (
	// firstRest is how long an import that failed is not tried again by the bridge itself, and maxRest what that grows to: it doubles with each
	// failure in a row. A call can cost seconds and a few hundred MiB, and the agent asks again by itself.
	firstRest = 30 * time.Second
	maxRest   = 5 * time.Minute
)

// rest is the time in which an import that failed is not tried again. A file that changed first waits for its second look, which ends the rest.
type rest struct {
	err   error
	wait  time.Duration
	until time.Time
}

// rests says whether an import has failed a moment ago, and gives the outcome the error of then. When the agent asks everything is tried.
func (p *pass) rests(o *Outcome) bool {
	r, failed := p.b.resting[o.ID]
	if p.asked || !failed || !time.Now().Before(r.until) {
		return false
	}
	p.resting[o.ID], o.Err = r, r.err
	return true
}

// rest keeps for the next passes that an import failed.
func (p *pass) rest(o *Outcome) {
	if o.Err == nil {
		return
	}
	wait := firstRest
	if r, failed := p.b.resting[o.ID]; failed {
		wait = min(2*r.wait, maxRest)
	}
	p.resting[o.ID] = rest{err: o.Err, wait: wait, until: time.Now().Add(wait)}
}

// writeLedger writes the ledger if there is something new in it, once the files that were written are on the disk. It must not be ahead of them: after
// a machine that lost its power they would look as if Git had taken a change back. What the application did stays known when the ledger cannot be
// written, for as long as the bridge runs.
func (p *pass) writeLedger() error {
	if !p.changed {
		return nil
	}
	err := p.b.toDisk(p.files.self)
	if err == nil {
		err = p.b.writeLedger(p.ledger)
	}
	if err != nil {
		p.b.unsaved = p.ledger
		return err
	}
	p.changed, p.b.unsaved = false, nil
	return nil
}

// soon says that a pass is to be made again in a moment: it wrote a file, which counts once it was seen, or there is one that may still be written.
func (r Result) soon() bool {
	return slices.ContainsFunc(r.Outcomes, func(o Outcome) bool {
		return (o.Do == Export || o.Do == RemoveFile) && o.Err == nil || o.Why == FileMoving
	})
}

const (
	// maxAnswer is the longest answer to the hook, below the 1 KiB of it that the agent keeps.
	maxAnswer = 1000
	// maxReason is the longest name, and the longest reason, of one object in it.
	maxReason = 200
)

// Answer is what the hook is told: nil when the application has what is in Git, or the objects where that is not so. An export that failed is not in
// it, nor an object that a person chose to keep.
func (r Result) Answer() error {
	var reasons []string
	for _, o := range r.Outcomes {
		if why := o.missing(); why != "" {
			name := o.ID
			if !isID(name) {
				name = strconv.Quote(name)
			}
			reasons = append(reasons, short(name)+": "+short(why))
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	head := fmt.Sprintf("%d not as in Git: ", len(reasons))
	text, others := head+reasons[0], reasons[1:]
	for i, reason := range others {
		more := fmt.Sprintf(", and %d more", len(others)-i)
		if len(text)+len(reason)+len(more)+2 > maxAnswer {
			return errors.New(text + more)
		}
		text += "; " + reason
	}
	return errors.New(text)
}

// missing says why the application does not have what is in Git, or nothing when it has, or when a person chose that it does not.
func (o Outcome) missing() string {
	switch {
	case (o.Do == Import || o.Do == RemoveObject) && o.Err != nil:
		return o.Err.Error()
	case o.Do == Conflict || o.Do == Wait || o.Do == Hold:
		return string(o.Why)
	}
	return ""
}

func short(text string) string {
	if len(text) <= maxReason {
		return text
	}
	return strings.ToValidUTF8(text[:maxReason], "") + "..."
}
