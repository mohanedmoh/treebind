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

package facts

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// What the checks of failure and the writer lock decide from the history of the remote: whether each file that the application
// wrote came to the branch once and whole, and whether the branch only ever moved forward. The suite reads the history with Git on
// the remote, in the formats below, and these functions read what Git printed.

// HistoryFormat is the --format of the git log whose output ParseHistory reads, given with --name-status and --no-renames: a line for
// each commit with its id and the ids of its parents, and a line for each path that it changed.
const HistoryFormat = historyMarker + "%H %P"

const historyMarker = "commit:"

// Commit is a commit of the branch as git log shows it.
type Commit struct {
	ID      string
	Parents []string
	Changes []Change
}

// Change is a path that a commit changed, and how, by the letter that Git gives it: A added, M modified, D deleted, T a change of
// type.
type Change struct {
	Status, Path string
}

// ParseHistory reads what git log printed with HistoryFormat, --name-status and --no-renames, in the order that it printed the
// commits in.
func ParseHistory(output string) ([]Commit, error) {
	var commits []Commit
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if ids, ok := strings.CutPrefix(line, historyMarker); ok {
			fields := strings.Fields(ids)
			if len(fields) == 0 {
				return nil, fmt.Errorf("the line %q of the history names no commit", line)
			}
			commit := Commit{ID: fields[0]}
			if len(fields) > 1 {
				commit.Parents = fields[1:]
			}
			commits = append(commits, commit)
			continue
		}
		status, path, found := strings.Cut(line, "\t")
		if !found || status == "" || path == "" || len(commits) == 0 {
			return nil, fmt.Errorf("the line %q of the history is not a commit and not a path that one changed", line)
		}
		last := &commits[len(commits)-1]
		last.Changes = append(last.Changes, Change{Status: status, Path: path})
	}
	return commits, nil
}

// ParseContents reads what git grep printed for every line of the files at a revision, a line of a file a line as
// <rev>:<path>:<line>, into the content of each file, its lines joined by a newline. A file that has no line is not in it: git grep
// matches nothing in an empty file.
func ParseContents(output, rev string) (map[string]string, error) {
	contents := map[string]string{}
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		rest, ok := strings.CutPrefix(line, rev+":")
		path, text, found := strings.Cut(rest, ":")
		if !ok || !found || path == "" {
			return nil, fmt.Errorf("the line %q is not a line of a file of %s", line, rev)
		}
		if before, seen := contents[path]; seen {
			text = before + "\n" + text
		}
		contents[path] = text
	}
	return contents, nil
}

// mostNamed is how many problems of a check are named. The rest are counted, so that a reason stays a line that a person reads.
const mostNamed = 5

// named is the problems, the first mostNamed of them, and how many more there are.
func named(problems []string) []string {
	if len(problems) <= mostNamed {
		return problems
	}
	return append(slices.Clone(problems[:mostNamed]), fmt.Sprintf("and %d more", len(problems)-mostNamed))
}

// CommittedOnce says what is wrong with how the files that the application wrote came to the branch, from the commits after the
// base to the tip (newest first, as git log gives them) and the content of the files at the tip, and nothing when they came whole
// and once. want is the content that the application wrote, by the path in the repository.
//
// Every file has to be added by one commit and changed by no other: a file that two commits change came twice, or came in part and
// then whole. Its content at the tip has to be what was written. No commit may remove a path, as the application removed none, and
// none may join two lines of history, which two writers that committed on their own make. The commits have to begin at the base: a
// history that does not was rewritten. A burst of no file is a problem too, because nothing shows that it came.
func CommittedOnce(base string, commits []Commit, want, at map[string]string) []string {
	if len(want) == 0 {
		return []string{"the application wrote no file, so nothing shows that its files came"}
	}
	var problems []string
	ids := map[string]bool{}
	for _, commit := range commits {
		ids[commit.ID] = true
	}
	touched := map[string][]string{}
	for _, commit := range commits {
		if len(commit.Parents) > 1 {
			problems = append(problems, fmt.Sprintf("the commit %s joins %d lines of history, which two writers that committed on "+
				"their own make", short(commit.ID), len(commit.Parents)))
		}
		for _, parent := range commit.Parents {
			if !ids[parent] && parent != base {
				problems = append(problems, fmt.Sprintf("the commit %s follows %s, which is not the commit the branch was at "+
					"before: the history was rewritten", short(commit.ID), short(parent)))
			}
		}
		if len(commit.Parents) == 0 {
			problems = append(problems, fmt.Sprintf("the commit %s has no parent, so the branch was replaced", short(commit.ID)))
		}
		for _, change := range commit.Changes {
			touched[change.Path] = append(touched[change.Path], change.Status+" in "+short(commit.ID))
			if change.Status == "D" {
				problems = append(problems, fmt.Sprintf("the commit %s removes %s, which the application did not remove",
					short(commit.ID), change.Path))
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		changes := touched[path]
		switch {
		case len(changes) == 0:
			problems = append(problems, fmt.Sprintf("%s is in no commit", path))
			continue
		case len(changes) > 1:
			// git log gives the newest first, and the history is read from the oldest.
			slices.Reverse(changes)
			problems = append(problems, fmt.Sprintf("%s is changed by %d commits (%s): it came more than once, or in part",
				path, len(changes), strings.Join(changes, ", ")))
		case !strings.HasPrefix(changes[0], "A "):
			problems = append(problems, fmt.Sprintf("%s is not added by its commit (%s)", path, changes[0]))
		}
		if content, ok := at[path]; !ok {
			problems = append(problems, fmt.Sprintf("%s is not on the branch at its tip, or is empty there", path))
		} else if content != want[path] {
			problems = append(problems, fmt.Sprintf("%s says %q at the tip, and the application wrote %q", path, content, want[path]))
		}
	}
	return named(problems)
}

// Forward says which of the tips of the branch that were seen in turn did not move the branch forward: a tip that is not in the
// history from the base to the last tip was replaced, and one that is not a descendant of the tip of the history seen before
// it went back or aside. commits are the commits after the base to the last tip, as git log gives them. Seeing no tip is a problem: nothing then
// shows that the branch moved forward.
func Forward(base string, commits []Commit, tips []string) []string {
	if len(tips) == 0 {
		return []string{"no tip of the branch was seen"}
	}
	parents := map[string][]string{}
	for _, commit := range commits {
		parents[commit.ID] = commit.Parents
	}
	var problems []string
	known := map[string]bool{}
	last := "" // the last tip seen that is in the history, which the next one is judged from
	for _, tip := range tips {
		_, inHistory := parents[tip]
		if !inHistory && tip != base {
			if !known[tip] {
				problems = append(problems, fmt.Sprintf("the tip %s that was seen is not in the history of the branch from %s to %s: "+
					"the branch was rewritten", short(tip), short(base), short(tips[len(tips)-1])))
			}
			known[tip] = true
			continue
		}
		if last != "" && tip != last && !ancestor(parents, last, tip) {
			problems = append(problems, fmt.Sprintf("the tip %s does not descend from %s, the tip of the history that was seen before it",
				short(tip), short(last)))
		}
		last = tip
	}
	return named(problems)
}

// ancestor says whether a is b or one of its ancestors, through the parents that are known.
func ancestor(parents map[string][]string, a, b string) bool {
	seen := map[string]bool{}
	for next := []string{b}; len(next) > 0; {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if id == a {
			return true
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		next = append(next, parents[id]...)
	}
	return false
}

// short is the beginning of a commit id, as a person reads it.
func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
