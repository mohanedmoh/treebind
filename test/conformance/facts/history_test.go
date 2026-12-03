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
	"reflect"
	"strings"
	"testing"
)

// Commit ids of the tests, as Git prints them, and the files of a burst.
const (
	idBase  = "85fe62afbe7fd9de8a8ab659832c4e40c435f6df"
	idOne   = "db05ecc0000000000000000000000000000000a1"
	idTwo   = "dfaeb880000000000000000000000000000000b2"
	idThree = "bf260890000000000000000000000000000000c3"
	idAside = "aaaaaaa0000000000000000000000000000000d4"
	idJoin  = "0d9563d0000000000000000000000000000000e5"
	idElse  = "7f4986d0000000000000000000000000000000f6"

	fileZero  = "burst/0.txt"
	fileOne   = "burst/1.txt"
	fileTwo   = "burst/2.txt"
	fileHello = "hello.txt"
	textZero  = "file 0"
)

// logOf is what git log prints with HistoryFormat, --name-status and --no-renames: a line for the commit, an empty line and the paths.
func logOf(commits ...Commit) string {
	var b strings.Builder
	for _, commit := range commits {
		fmt.Fprintf(&b, "commit:%s\n\n", strings.Join(append([]string{commit.ID}, commit.Parents...), " "))
		for _, change := range commit.Changes {
			fmt.Fprintf(&b, "%s\t%s\n", change.Status, change.Path)
		}
	}
	return b.String()
}

func added(paths ...string) []Change {
	changes := make([]Change, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, Change{Status: "A", Path: path})
	}
	return changes
}

// burstWant is what the application wrote in the files of the tests.
var burstWant = map[string]string{fileZero: textZero, fileOne: "file 1", fileTwo: "file 2"}

// aLine is a history of two commits after the base that add the three files, newest first, as git log gives it.
var aLine = []Commit{
	{ID: idTwo, Parents: []string{idOne}, Changes: added(fileOne, fileTwo)},
	{ID: idOne, Parents: []string{idBase}, Changes: added(fileZero)},
}

func TestParseHistoryReadsWhatGitLogPrints(t *testing.T) {
	merge := Commit{ID: idJoin, Parents: []string{idTwo, idAside}}
	root := Commit{ID: idElse, Changes: []Change{{Status: "A", Path: fileHello}}}
	want := []Commit{aLine[0], aLine[1], merge, root}
	got, err := ParseHistory(logOf(want...))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseHistory = %+v, want %+v", got, want)
	}
	if got, err := ParseHistory(""); err != nil || len(got) != 0 {
		t.Errorf("ParseHistory of nothing = %+v, %v", got, err)
	}
	// What the remote printed on kind, with the carriage return of a terminal that some kubectl add.
	got, err = ParseHistory("commit:" + idOne + " " + idBase + "\r\n\r\nA\tby/0.txt\r\nM\thello.txt\r\n")
	if err != nil || len(got) != 1 || len(got[0].Changes) != 2 || got[0].Changes[1] != (Change{"M", fileHello}) {
		t.Errorf("ParseHistory with carriage returns = %+v, %v", got, err)
	}
}

func TestParseHistoryRefusesWhatIsNotAHistory(t *testing.T) {
	for name, output := range map[string]string{
		"a path before any commit":  "A\tburst/0.txt\n",
		"a commit with no id":       "commit:\n",
		"a line with no tab":        "commit:" + idOne + "\nA burst/0.txt\n",
		"a change with no path":     "commit:" + idOne + "\nA\t\n",
		"a change with no status":   "commit:" + idOne + "\n\tburst/0.txt\n",
		"what git says of an error": "fatal: invalid --pretty format: x\n",
	} {
		if commits, err := ParseHistory(output); err == nil {
			t.Errorf("%s: ParseHistory = %+v and no error", name, commits)
		}
	}
}

func TestParseContentsReadsWhatGitGrepPrints(t *testing.T) {
	output := idTwo + ":burst/0.txt:file 0\n" + idTwo + ":burst/1.txt:file 1: with a colon\n" + idTwo + ":two-lines.txt:one\n" +
		idTwo + ":two-lines.txt:two\n"
	got, err := ParseContents(output, idTwo)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{fileZero: textZero, fileOne: "file 1: with a colon", "two-lines.txt": "one\ntwo"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseContents = %q, want %q", got, want)
	}
	for name, output := range map[string]string{
		"a line of another revision": idOne + ":burst/0.txt:file 0\n",
		"a line with no path":        idTwo + "::file 0\n",
		"a line with no content":     idTwo + ":burst/0.txt\n",
	} {
		if got, err := ParseContents(output, idTwo); err == nil {
			t.Errorf("%s: ParseContents = %q and no error", name, got)
		}
	}
}

func TestCommittedOnceHoldsAFileThatCameOnceAndWhole(t *testing.T) {
	if problems := CommittedOnce(idBase, aLine, burstWant, burstWant); len(problems) != 0 {
		t.Errorf("CommittedOnce of a burst that came once and whole = %q", problems)
	}
	// Other paths may change: the check is of the files that the application wrote.
	other := append([]Commit{{ID: idThree, Parents: []string{idTwo}, Changes: []Change{{"M", fileHello}}}}, aLine...)
	if problems := CommittedOnce(idBase, other, burstWant, burstWant); len(problems) != 0 {
		t.Errorf("CommittedOnce with a change of another file = %q", problems)
	}
}

func TestCommittedOnceSaysWhatIsWrong(t *testing.T) {
	missingTwo := map[string]string{fileZero: textZero, fileOne: "file 1"}
	for name, tc := range map[string]struct {
		commits []Commit
		at      map[string]string
		want    string
	}{
		"a file that no commit has": {
			[]Commit{{ID: idTwo, Parents: []string{idOne}, Changes: added(fileOne)}, aLine[1]}, missingTwo,
			"burst/2.txt is in no commit",
		},
		"a file that came twice": {
			append([]Commit{{ID: idAside, Parents: []string{idThree}, Changes: added(fileZero)},
				{ID: idThree, Parents: []string{idTwo}, Changes: []Change{{"D", fileZero}}}}, aLine...), burstWant,
			"burst/0.txt is changed by 3 commits (A in db05ecc00000, D in bf2608900000, A in aaaaaaa00000)",
		},
		"a file that came in part and then whole": {
			append([]Commit{{ID: idThree, Parents: []string{idTwo}, Changes: []Change{{"M", fileOne}}}}, aLine...), burstWant,
			"burst/1.txt is changed by 2 commits (A in dfaeb8800000, M in bf2608900000): it came more than once, or in part",
		},
		"a file that a commit changes and none adds": {
			[]Commit{{ID: idTwo, Parents: []string{idOne}, Changes: []Change{{"M", fileOne}, {"A", fileTwo}}}, aLine[1]}, burstWant,
			"burst/1.txt is not added by its commit (M in dfaeb8800000)",
		},
		"a file whose type a commit changed and none added": {
			[]Commit{{ID: idTwo, Parents: []string{idOne}, Changes: []Change{{"T", fileOne}, {"A", fileTwo}}}, aLine[1]}, burstWant,
			"burst/1.txt is not added by its commit (T in dfaeb8800000)",
		},
		"a file that is not whole at the tip": {
			aLine, map[string]string{fileZero: textZero, fileOne: "fil", fileTwo: "file 2"},
			`burst/1.txt says "fil" at the tip, and the application wrote "file 1"`,
		},
		"a file that is not at the tip": {aLine, missingTwo, "burst/2.txt is not on the branch at its tip"},
		"a file that a commit removes": {
			append([]Commit{{ID: idThree, Parents: []string{idTwo}, Changes: []Change{{"D", fileHello}}}}, aLine...), burstWant,
			"the commit bf2608900000 removes hello.txt, which the application did not remove",
		},
		"a merge": {
			append([]Commit{{ID: idJoin, Parents: []string{idTwo, idAside}}, {ID: idAside, Parents: []string{idBase}}}, aLine...),
			burstWant, "the commit 0d9563d00000 joins 2 lines of history",
		},
		"a history that does not begin at the base": {
			[]Commit{aLine[0], {ID: idOne, Parents: []string{idElse}, Changes: added(fileZero)}}, burstWant,
			"the commit db05ecc00000 follows 7f4986d00000, which is not the commit the branch was at before: the history was rewritten",
		},
		"a branch that was replaced": {
			[]Commit{aLine[0], {ID: idOne, Changes: added(fileZero)}}, burstWant,
			"the commit db05ecc00000 has no parent, so the branch was replaced",
		},
		"no commit at all": {nil, nil, "burst/0.txt is in no commit"},
	} {
		t.Run(name, func(t *testing.T) {
			problems := CommittedOnce(idBase, tc.commits, burstWant, tc.at)
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Errorf("CommittedOnce = %q, want one that says %q", problems, tc.want)
			}
		})
	}
}

func TestCommittedOnceDoesNotPassABurstOfNoFile(t *testing.T) {
	problems := CommittedOnce(idBase, aLine, nil, burstWant)
	if len(problems) != 1 || !strings.Contains(problems[0], "wrote no file") {
		t.Errorf("CommittedOnce with no file = %q", problems)
	}
}

func TestCommittedOnceNamesFiveProblemsAndCountsTheRest(t *testing.T) {
	want := map[string]string{}
	for i := range 8 {
		want[fmt.Sprintf("burst/%d.txt", i)] = "x"
	}
	problems := CommittedOnce(idBase, nil, want, nil)
	// Each file is in no commit: eight problems, five named.
	if len(problems) != 6 || problems[5] != "and 3 more" {
		t.Errorf("CommittedOnce = %q, want five problems and the count of the rest", problems)
	}
	for i := 5; i < 8; i++ {
		delete(want, fmt.Sprintf("burst/%d.txt", i))
	}
	if problems := CommittedOnce(idBase, nil, want, nil); len(problems) != 5 || strings.Contains(strings.Join(problems, "\n"), "more") {
		t.Errorf("CommittedOnce with five problems = %q, want the five and no count", problems)
	}
}

func TestForwardHoldsABranchThatOnlyMovedForward(t *testing.T) {
	line := append([]Commit{{ID: idThree, Parents: []string{idTwo}}}, aLine...)
	for name, tips := range map[string][]string{
		"every commit seen":            {idBase, idOne, idTwo, idThree},
		"a tip seen again":             {idBase, idBase, idOne, idOne, idThree},
		"a commit that no look caught": {idBase, idThree},
		"no move":                      {idBase},
		"the tip alone":                {idThree},
	} {
		if problems := Forward(idBase, line, tips); len(problems) != 0 {
			t.Errorf("%s: Forward = %q", name, problems)
		}
	}
}

func TestForwardSaysWhereTheBranchWentBackOrWasRewritten(t *testing.T) {
	// A merge of two lines: the second line is aside of the first, and the merge descends from both.
	twoLines := []Commit{
		{ID: idJoin, Parents: []string{idOne, idAside}},
		{ID: idAside, Parents: []string{idBase}},
		{ID: idOne, Parents: []string{idBase}},
	}
	for name, tc := range map[string]struct {
		commits []Commit
		tips    []string
		want    string
	}{
		"no tip": {aLine, nil, "no tip of the branch was seen"},
		"a tip that the history does not have": {
			aLine, []string{idBase, idElse, idElse, idTwo},
			"the tip 7f4986d00000 that was seen is not in the history of the branch from 85fe62afbe7f to dfaeb8800000",
		},
		"a tip that went back": {aLine, []string{idTwo, idOne}, "the tip db05ecc00000 does not descend from dfaeb8800000"},
		"a tip aside":          {twoLines, []string{idOne, idAside, idJoin}, "the tip aaaaaaa00000 does not descend from db05ecc00000"},
	} {
		t.Run(name, func(t *testing.T) {
			problems := Forward(idBase, tc.commits, tc.tips)
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Errorf("Forward = %q, want one that says %q", problems, tc.want)
			}
		})
	}
	// A tip that is not in the history is named once, however often it was seen.
	if problems := Forward(idBase, aLine, []string{idElse, idElse, idElse}); len(problems) != 1 {
		t.Errorf("Forward named a tip that the history does not have %d times: %q", len(problems), problems)
	}
	// The tip after one that is not in the history is judged from the last tip that is, so that one rewrite is one problem.
	if problems := Forward(idBase, aLine, []string{idBase, idElse, idTwo}); len(problems) != 1 {
		t.Errorf("Forward named one tip that the history does not have as %d problems: %q", len(problems), problems)
	}
	if problems := Forward(idBase, aLine, []string{idTwo, idElse, idOne}); len(problems) != 2 ||
		!strings.Contains(problems[1], "the tip db05ecc00000 does not descend from dfaeb8800000") {
		t.Errorf("Forward = %q, want the tip not in the history, and the one after it judged from the tip before it", problems)
	}
}
