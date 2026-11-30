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

package scan

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/paths"
)

const appDB = "app.db"

// What the files of SQLite hold, as far as the agent reads them. The headers of the journals are the ones that were
// seen from SQLite 3.37.2 (docs/adr/0052).
var (
	database = "SQLite format 3\x00" + strings.Repeat("\x01", 84)
	// writtenAhead is a write-ahead log that holds frames.
	writtenAhead = "\x37\x7f\x06\x82" + strings.Repeat("\x02", 60)
	// pendingJournal is the journal of a transaction that has not written to the database yet: no magic, and the rest
	// of the header.
	pendingJournal = strings.Repeat("\x00", 12) + "\x1a\x59\x4d\x6a\x00\x00\x00\x02\x00\x00\x02\x00\x00\x00\x10\x00"
	// hotJournal is the journal of a transaction that writes to the database, or that a crash left.
	hotJournal = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7" + strings.Repeat("\x03", 56)
	// persistedJournal is what journal_mode=PERSIST leaves after a commit: a header of zeroes, and the pages after it.
	persistedJournal = strings.Repeat("\x00", 28) + strings.Repeat("\x04", 100)
)

func wantLeft(t *testing.T, got Result, want map[paths.Reason]int) {
	t.Helper()
	if !maps.Equal(got.Left, want) {
		t.Errorf("left out = %v, want %v", got.Left, want)
	}
}

func wantInUse(t *testing.T, got Result, want ...Database) {
	t.Helper()
	if !slices.Equal(got.InUse, want) {
		t.Errorf("databases in use = %v, want %v", got.InUse, want)
	}
}

func TestADatabaseWhoseSidecarSaysItIsInUseIsLeftOutWithItsSidecars(t *testing.T) {
	for name, c := range map[string]struct{ suffix, content string }{
		"a write-ahead log that holds changes": {walSuffix, writtenAhead},
		"the journal of a transaction":         {journalSuffix, pendingJournal},
		"a hot journal":                        {journalSuffix, hotJournal},
		"a journal that is only beginning":     {journalSuffix, "\x00\x00\x01"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", map[string]string{fileA: "a\n"})
			w.write("data/app.db", database)
			w.write("data/app.db"+c.suffix, c.content)
			w.write(fileNew, "other\n")

			got := w.scan()

			wantKinds(t, got, map[string]Kind{fileNew: Added})
			wantLeft(t, got, map[paths.Reason]int{paths.LiveDatabase: 1, paths.DatabaseSidecar: 1})
			wantInUse(t, got, Database{Path: "data/app.db", Beside: "data/app.db" + c.suffix})
		})
	}
}

func TestADatabaseThatNoSidecarSaysIsInUseIsSynced(t *testing.T) {
	for name, sidecars := range map[string]map[string]string{
		"no sidecar":                         {},
		"a journal that TRUNCATE emptied":    {journalSuffix: ""},
		"a journal that PERSIST zeroed":      {journalSuffix: persistedJournal},
		"an empty write-ahead log and index": {walSuffix: "", shmSuffix: "\x18\xe2\x2d\x00"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", map[string]string{fileA: "a\n"})
			// A name says nothing: it is what the file holds that makes it a database.
			w.write("app", database)
			for suffix, content := range sidecars {
				w.write("app"+suffix, content)
			}

			got := w.scan()

			wantKinds(t, got, map[string]Kind{"app": Added})
			var left map[paths.Reason]int
			if len(sidecars) > 0 {
				left = map[paths.Reason]int{paths.DatabaseSidecar: len(sidecars)}
			}
			wantLeft(t, got, left)
			wantInUse(t, got)
		})
	}
}

func TestAFileThatOnlyHasTheNameOfADatabaseOrOfASidecarIsSynced(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	for _, name := range []string{
		"report", "report-journal", // two texts
		"notes.db", "notes.db-wal", "notes.db-shm", // not SQLite, whatever the name
		"orphan.db-wal", "trade-journal", "-wal", // nothing beside them
		"dir.db/x", "dir.db-journal", // beside a directory
		"empty.db-journal",
	} {
		w.write(name, "SQLite format 3 is not how this begins\n")
	}
	w.write("empty.db", "")
	if err := os.Symlink("report", w.path("link-wal")); err != nil {
		t.Fatal(err)
	}

	got := w.scan()

	if len(got.Changes) != 13 {
		t.Errorf("the scan lists %v, want all thirteen files", kinds(t, got))
	}
	wantLeft(t, got, nil)
	wantInUse(t, got)
}

func TestTheRemovalOfADatabaseOrOfASidecarIsAChange(t *testing.T) {
	w := newWorld(t, "", map[string]string{
		"kept.db": database, "kept.db-wal": writtenAhead, "gone.db": database,
	})
	// A sidecar that a repository holds, and that the application removes, has to be removable there: SQLite would
	// otherwise replay it over a database that is newer.
	if err := os.Remove(w.path("kept.db-wal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(w.path("gone.db")); err != nil {
		t.Fatal(err)
	}
	w.write("gone.db-journal", hotJournal)

	got := w.scan()

	wantKinds(t, got, map[string]Kind{"kept.db-wal": Deleted, "gone.db": Deleted, "gone.db-journal": Added})
	wantInUse(t, got)
}

func TestADatabaseInUseIsNamedOnceThoughOnlyItsSidecarsAreListed(t *testing.T) {
	// In WAL mode the database file does not change while the changes are in the log.
	w := newWorld(t, "", map[string]string{appDB: database})
	w.write("app.db-wal", writtenAhead)
	w.write("app.db-shm", "index")

	got := w.scan()

	wantKinds(t, got, map[string]Kind{})
	wantLeft(t, got, map[paths.Reason]int{paths.DatabaseSidecar: 2})
	wantInUse(t, got, Database{Path: appDB, Beside: "app.db-wal"})
}

func TestTheSidecarsOfADatabaseThatAPatternExcludesAreLeftOutToo(t *testing.T) {
	w := newWorld(t, "", map[string]string{fileA: "a\n"}, func(f *filters) { f.exclude = []string{"*.db"} })
	w.write(appDB, database)
	w.write("app.db-wal", writtenAhead)

	got := w.scan()

	wantKinds(t, got, map[string]Kind{})
	wantLeft(t, got, map[paths.Reason]int{paths.Excluded: 1, paths.DatabaseSidecar: 1})
}

func TestAJournalThatCannotBeReadCountsAsThatOfATransaction(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode says")
	}
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	w.write(appDB, database)
	w.write(appDB+journalSuffix, persistedJournal)
	if err := os.Chmod(w.path(appDB+journalSuffix), 0); err != nil {
		t.Fatal(err)
	}

	got := w.scan()

	wantKinds(t, got, map[string]Kind{})
	wantInUse(t, got, Database{Path: appDB, Beside: appDB + journalSuffix})
}

func TestANameThatIsTooLongToHaveASidecarDoesNotFailTheScan(t *testing.T) {
	long := strings.Repeat("n", 255)
	w := newWorld(t, "", map[string]string{fileA: "a\n"})
	w.write(long, database)

	wantKinds(t, w.scan(), map[string]Kind{long: Added})
}
