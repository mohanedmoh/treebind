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

// Package settle says which of the changes that a scan finds are done: a file is settled when what the
// scan saw of it has not changed for the settle time, so that a file that is still being written is not
// committed half done (FR-3, R-10).
//
// The time is the agent's own. The tracker is given the time of each scan by its caller, and compares
// those, and never reads a time that the volume reports: a file server's clock is not the agent's, and
// the modification time of a file can be set to anything. What the volume reports is only compared with
// itself, between scans, as what a scan saw of a file (package scan).
//
// Each file settles on its own. A file that keeps changing, a log, waits and does not hold back the files
// that have stopped; the price is that what an application writes over a few seconds can be split over
// more than one commit. A deletion settles like any other change, so the delete half of an atomic save,
// which is followed by the file again, is not committed.
package settle

import (
	"hash/maphash"
	"slices"
	"time"

	"github.com/treebind/treebind/internal/agent/scan"
	"github.com/treebind/treebind/internal/agent/transient"
)

// Observation is what the tracker says of the changes of one scan.
type Observation struct {
	// Settled are the changes that have not changed for the settle time, in the order of the scan.
	Settled []scan.Change
	// Waiting are the changes that have, in the order of the scan.
	Waiting []scan.Change
	// Next is how long until the first of the waiting changes settles if nothing changes it, or zero when
	// nothing is waiting. It is when to look again.
	Next time.Duration
}

// Tracker follows the changes from scan to scan. It is not safe for concurrent use: the agent has one
// loop, and the scans are in it.
type Tracker struct {
	settle time.Duration
	seed   maphash.Seed
	// first is the time of the first scan.
	first time.Time
	// since has a sight for each file that has a change, by the hash of its path. An application can change tens of thousands of
	// files at once, and what is kept of them is memory that the agent's Git does not get, so neither the paths nor what the
	// scan saw are kept.
	since map[uint64]sight
}

// sight is a change as a scan saw it.
type sight struct {
	// what is the hash of the change.
	what uint64
	// at is when the scan that first saw it so was made, counted from the first scan.
	at time.Duration
}

// New returns a Tracker for a settle time. A settle time that is not positive settles every change at once.
func New(settle time.Duration) *Tracker {
	return &Tracker{settle: settle, seed: maphash.MakeSeed()}
}

// Restart makes the files wait for their quiet period again, whatever the next scan sees of them: it is as if they
// had not been seen. It is for a file that was found, when it was to be committed, not to be what it had settled as.
func (t *Tracker) Restart(paths ...string) {
	for _, path := range paths {
		delete(t.since, maphash.String(t.seed, path))
	}
}

// Len is how many files the tracker holds a change of.
func (t *Tracker) Len() int { return len(t.since) }

// Observe takes the changes of a scan that was made at now, and says which are settled. A change that is
// the same as it was at the last scan, in what it is and in what the scan saw of the file, keeps the time
// it had. Any other change, a file that was not there or that was written again or deleted, starts its
// quiet period at now. A file that has no change in this scan is forgotten: it was committed, or put back.
//
// When all of the changes have settled, or all of them wait, the list that it gives is the list that it was given, which nobody writes
// to then.
func (t *Tracker) Observe(now time.Time, changes []scan.Change) Observation {
	if t.since == nil {
		t.first = now
	}
	var o Observation
	// The answers are kept, and not looked up again by the path: a scan can give a file twice, as deleted and as new.
	next, done, settled := make(map[uint64]sight, len(changes)), make([]bool, len(changes)), 0
	for i, c := range changes {
		path, seen := maphash.String(t.seed, c.Path), sight{what: maphash.Comparable(t.seed, c), at: now.Sub(t.first)}
		if last, ok := t.since[path]; ok && last.what == seen.what {
			seen.at = last.at
		}
		next[path] = seen
		if done[i] = t.settled(seen, now); done[i] {
			settled++
		} else if left := t.settle - now.Sub(t.first.Add(seen.at)); o.Next == 0 || left < o.Next {
			o.Next = left
		}
	}
	t.since = next
	switch settled {
	case len(changes):
		o.Settled = slices.Clip(changes)
	case 0:
		o.Waiting = slices.Clip(changes)
	default:
		o.Settled, o.Waiting = make([]scan.Change, 0, settled), make([]scan.Change, 0, len(changes)-settled)
		for i, c := range changes {
			if done[i] {
				o.Settled = append(o.Settled, c)
			} else {
				o.Waiting = append(o.Waiting, c)
			}
		}
	}
	return o
}

func (t *Tracker) settled(seen sight, now time.Time) bool {
	return transient.Settled(t.first.Add(seen.at), now, t.settle)
}
