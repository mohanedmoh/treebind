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

package app

import (
	"maps"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/commit"
	"github.com/mohanedmoh/treebind/internal/agent/scan"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// databaseGrace is how long a database has to have been in use, with changes that are not committed, before the report
// counts it: an application that writes one now and then is no reason to say that something is left out (docs/adr/0054).
const databaseGrace = 5 * time.Minute

// leftOut keeps which changed files are left out of the commits for a reason that the configuration does not give.
type leftOut struct {
	// databases is, for each database that the last scan found in use, the time of the first of the scans without a break
	// that found it so.
	databases map[string]time.Time
	// secrets, unreadable, blocked and large are the files that a commit could not take, for as long as they are changes.
	secrets, unreadable, blocked, large map[string]bool
	// synced says whether the Treebind syncs a path. A scan names a database in use when it lists a file beside it, also
	// one that spec.paths leaves out, and what is left out by the spec is not counted.
	synced func(path string) bool
}

func newLeftOut(synced func(path string) bool) *leftOut {
	return &leftOut{secrets: map[string]bool{}, unreadable: map[string]bool{}, blocked: map[string]bool{}, large: map[string]bool{},
		synced: synced}
}

// scanned takes what a scan found at now.
func (l *leftOut) scanned(found scan.Result, now time.Time) {
	databases := make(map[string]time.Time, len(found.InUse))
	for _, database := range found.InUse {
		if !l.synced(database.Path) {
			continue
		}
		since, known := l.databases[database.Path]
		if !known {
			since = now
		}
		databases[database.Path] = since
	}
	l.databases = databases

	changes := make(map[string]bool, len(found.Changes))
	for _, change := range found.Changes {
		changes[change.Path] = true
	}
	gone := func(path string, _ bool) bool { return !changes[path] }
	maps.DeleteFunc(l.secrets, gone)
	maps.DeleteFunc(l.unreadable, gone)
	maps.DeleteFunc(l.blocked, gone)
	maps.DeleteFunc(l.large, gone)
}

// committed takes what a commit did with the files that it was given. A commit that was put off looked at none of them,
// one that had its fill did not look at all of them, and one that left a file for another reason, to settle again or for a
// database, did not come to say whether it could take it: none of these says that a file is taken now.
func (l *leftOut) committed(given []scan.Change, result commit.Result) {
	if result.Outcome != commit.Deferred && result.Rest == 0 {
		undecided := map[string]bool{}
		for _, list := range [][]string{result.Unsettled, result.LeftForDatabase, result.Left} {
			for _, path := range list {
				undecided[path] = true
			}
		}
		for _, change := range given {
			if !undecided[change.Path] {
				delete(l.secrets, change.Path)
				delete(l.unreadable, change.Path)
				delete(l.blocked, change.Path)
				delete(l.large, change.Path)
			}
		}
	}
	for _, secret := range result.Secrets {
		l.secrets[secret.Path] = true
	}
	for _, file := range result.Large {
		l.large[file.Path] = true
	}
	for _, path := range result.Unreadable {
		l.unreadable[path] = true
	}
	for _, blocked := range result.Blocked {
		l.blocked[blocked.Path] = true
	}
}

// report is what the report says at now, which is never nil: the reasons that have a file, those that a person has to act
// on first.
func (l *leftOut) report(now time.Time) []status.LeftOut {
	databases := 0
	for _, since := range l.databases {
		if now.Sub(since) >= databaseGrace {
			databases++
		}
	}
	entries := []status.LeftOut{}
	for _, entry := range []status.LeftOut{
		{Reason: status.LeftOutSecret, Count: len(l.secrets)},
		{Reason: status.LeftOutLarge, Count: len(l.large)},
		{Reason: status.LeftOutUnreadable, Count: len(l.unreadable)},
		{Reason: status.LeftOutBlocked, Count: len(l.blocked)},
		{Reason: status.LeftOutDatabaseInUse, Count: databases},
	} {
		if entry.Count > 0 {
			entries = append(entries, entry)
		}
	}
	return entries
}
