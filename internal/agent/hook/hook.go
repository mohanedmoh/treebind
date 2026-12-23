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

// Package hook is where the loop of the agent lets code that is not its own run: two named points, one after a pull and one
// before a commit (NFR-13, docs/adr/0086). The one hook there is calls the application after a pull (package notify,
// docs/adr/0094), for a Treebind that asks for it. An agent that has no hook has a Set with none in it, and the points do nothing. A
// hook is code of the agent, added to a Set where the agent starts. It is not code that a Treebind or the application can name,
// because the loop runs in a container that holds the credential of the Git host.
//
// What a hook is given is a hint about what to do and not a ledger of what was done. A run of AfterPull that is owed is kept across a
// restart and a stop (docs/adr/0093), and one that was cut off, or that a hook after it failed, is made again, so a hook is written to
// be run again for what it has done before, and to be able to read the whole of Dir. What is in Dir is what the application wrote,
// and a hook that opens a path in it does not follow a link that the application put there.
package hook

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Point names a place in the loop. The names are what an adapter is written against, and they do not change.
type Point string

const (
	// AfterPull is after a pull that changed a file of the work tree, and after the first checkout of a volume that cloned or adopted
	// the files of the branch, which is a run with no From. A pull that moved the checkout to a commit with the same files runs
	// none. The files are in the work tree when the hooks run, and the Pull check has been published. A hook that fails does not undo
	// the pull: it is said in the report, apart from the checks, and all the hooks of the point run again, after a wait that grows from 10
	// seconds to 5 minutes and at once after a pull that changed a file, with the commit that they missed as From. They run again too when
	// that change was taken back meanwhile. A run that is owed is made at the next start of the agent when a stop or a restart comes first.
	AfterPull Point = "AfterPull"
	// BeforeCommit is before the commit step commits the files that have settled, after the lock files of a Git command that was
	// stopped have been cleared. A hook that fails stops the commit: the Commit check says so with the reason CommitFailed, and the
	// files are still there for the next scan. What a hook writes into the work tree is a change like the application's own, seen
	// by the scan after it and committed when it has settled; it is not in the commit that follows the hook. A file that was
	// settled and that the hook writes is left out of that commit as one that changed, and waits its quiet period again, so that a
	// hook that writes a file at every run, with the same bytes too, keeps it out for ever: it writes when the bytes differ.
	BeforeCommit Point = "BeforeCommit"
)

// Points lists the points of the loop, in the order of the loop.
func Points() []Point { return []Point{AfterPull, BeforeCommit} }

// Timeout is the most that the hooks of a point run, all together. It is far below what the loop promises of the code between its
// waits (package heartbeat), so that a hook that does not end is ended by its context and not by the restart that a liveness probe
// would bring. A hook that does not obey its context holds the loop until that restart.
const Timeout = time.Minute

// Event is what a hook is told.
type Event struct {
	// Point is the point that is running.
	Point Point
	// Dir is the directory that the Treebind syncs, on the claim.
	Dir string
	// From and To are, at AfterPull, the commits that the checkout moved between since the hooks last ran well: From is empty when the
	// checkout had no commit, or when nothing says which it was.
	From, To string
	// Commit is, at AfterPull, the last commit of the branch on the Git host that the files are of, for a hook that names it to others: To
	// can be a commit that is only on the volume. It is empty when it is not known.
	Commit string
	// Changed are, at AfterPull, the files that differ between From and To, added, changed or removed, as Paths are written. It is nil
	// when every file may have changed since the application read it: they are too many or not known, or a run for another commit failed.
	// While a run is owed, what the application itself changed and the agent committed is among them. A hook is given a copy.
	Changed []string
	// IgnoreCase is true, at AfterPull, on a volume that takes names that differ only in case for one, for a hook that has patterns: those of
	// the Treebind ignore case there.
	IgnoreCase bool
	// Paths are, at BeforeCommit, the files that settled and that the commit that follows may take, relative to Dir and with slashes,
	// as Git writes them. The commit still leaves out the files that hold a secret, are too large, or are a database in use. A hook
	// is given a copy.
	Paths []string
}

// Func is a hook. It obeys its context, which ends when the time of all the hooks of the point (Timeout) is over and when the agent
// is told to stop. What it returns is published: by the field Hook of the report at AfterPull, and by the message of the Commit check at
// BeforeCommit.
type Func func(ctx context.Context, event Event) error

// Error is the failure of a hook.
type Error struct {
	Point Point
	// Name is the name that the hook was added with.
	Name string
	Err  error
}

func (e *Error) Error() string {
	return fmt.Sprintf("the hook %q of %s failed: %v", e.Name, e.Point, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

type entry struct {
	name string
	run  Func
}

// Set is the hooks of an agent, by point. The zero value has none, and so has a nil *Set. It is safe for concurrent use.
type Set struct {
	mu      sync.Mutex
	entries map[Point][]entry
}

// Add adds a hook to a point, after the ones that the point has. It refuses a point that the loop does not have, no name, no code,
// and a name that the point has already.
func (s *Set) Add(point Point, name string, run Func) error {
	switch {
	case !slices.Contains(Points(), point):
		return fmt.Errorf("the loop of the agent has no point %q; it has %v", point, Points())
	case name == "":
		return fmt.Errorf("a hook of %s has no name", point)
	case run == nil:
		return fmt.Errorf("the hook %q of %s has no code", name, point)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.entries[point], func(e entry) bool { return e.name == name }) {
		return fmt.Errorf("%s has a hook named %q already", point, name)
	}
	if s.entries == nil {
		s.entries = map[Point][]entry{}
	}
	s.entries[point] = append(s.entries[point], entry{name: name, run: run})
	return nil
}

// Has says whether the point has a hook, so that the loop does not make what a hook is told for none.
func (s *Set) Has(point Point) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries[point]) > 0
}

// Run runs the hooks of the point of the event in the order that they were added, for at most Timeout all together, and stops at
// the first that fails, which it returns as an *Error. A hook that panics has failed.
func (s *Set) Run(ctx context.Context, event Event) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	hooks := slices.Clone(s.entries[event.Point])
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	for _, h := range hooks {
		if err := ctx.Err(); err != nil {
			// No hook starts when the time of the point is over, and the one that would have is the one that is named.
			return &Error{Point: event.Point, Name: h.name, Err: fmt.Errorf("not started: %w", err)}
		}
		given := event
		given.Paths, given.Changed = slices.Clone(event.Paths), slices.Clone(event.Changed)
		if err := call(ctx, h.run, given); err != nil {
			return &Error{Point: event.Point, Name: h.name, Err: err}
		}
	}
	return nil
}

// call runs one hook, and turns a panic into a failure.
func call(ctx context.Context, run Func, event Event) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("it panicked: %v", recovered)
		}
	}()
	return run(ctx, event)
}
