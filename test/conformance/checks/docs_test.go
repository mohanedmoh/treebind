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

package checks

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// docs/conformance.md says what the suite checks, how it is run and what its report says, and what it says is held to the code
// here: the table of the checks is made from Definitions, the commands that the page gives are read as the make target reads them,
// and the words of the statuses, the results and the reasons of a skipped check are the ones that the report package writes.

func read(t *testing.T, elements ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", "..", ".."}, elements...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// squash is a text with every run of white space made one space, so that a line that the page breaks is the line that the code has.
func squash(text string) string { return strings.Join(strings.Fields(text), " ") }

// block returns the fenced block that follows the marker `<!-- tested: name -->`, or fails when there is none.
func block(t *testing.T, page, name string) string {
	t.Helper()
	marker := "<!-- tested: " + name + " -->\n```sh\n"
	_, rest, found := strings.Cut(page, marker)
	if !found {
		t.Fatalf("docs/conformance.md has no tested block %q", name)
	}
	body, _, found := strings.Cut(rest, "\n```")
	if !found {
		t.Fatalf("the tested block %q is not closed", name)
	}
	return body
}

// testedBlocks are the names of every tested block of the page, which this test has to know of: a block that no test holds is not
// tested.
var testedBlocks = []string{
	"choose-the-release", "install-the-release", "check-out-the-release", "look-at-the-cluster", "remove-the-release",
	"run-read-write-once", "run-read-write-many", "find-what-a-run-left",
}

func TestEveryTestedBlockOfThePageIsOneThatATestHolds(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	found := regexp.MustCompile(`<!-- tested: (.+?) -->`).FindAllStringSubmatch(page, -1)
	names := make([]string, 0, len(found))
	for _, match := range found {
		names = append(names, match[1])
	}
	slices.Sort(names)
	want := slices.Clone(testedBlocks)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the page has the tested blocks %v, and the tests hold %v", names, want)
	}
	// A block of commands that is not marked is a block that nothing runs.
	fences := strings.Count(page, "\n```sh\n")
	if fences != len(testedBlocks) {
		t.Errorf("the page has %d blocks of sh and %d are tested: an untested block of commands does not go in", fences, len(testedBlocks))
	}
}

// makeVariables are the variables of `make conformance` on the command line of a command of the page.
func makeVariables(t *testing.T, command string) map[string]string {
	t.Helper()
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "make" || fields[1] != "conformance" {
		t.Fatalf("%q is not a command of make conformance", command)
	}
	variables := map[string]string{}
	for _, field := range fields[2:] {
		name, value, ok := strings.Cut(field, "=")
		if !ok {
			t.Fatalf("%q is not NAME=value", field)
		}
		variables[name] = value
	}
	return variables
}

func TestTheCommandsOfTheRunsAreThoseOfTheMakeTargetAndTheSuiteAcceptsThem(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	makefile := read(t, "Makefile")
	for name, want := range map[string]string{
		"run-read-write-once": facts.ReadWriteOnce, "run-read-write-many": facts.ReadWriteMany,
	} {
		command := strings.TrimSpace(block(t, page, name))
		variables := makeVariables(t, command)
		get := func(key string) string { return variables[key] }
		config, err := facts.ConfigFromEnv(get, "/repo")
		if err != nil {
			t.Errorf("%s: the suite does not take %q: %v", name, command, err)
			continue
		}
		if config.AccessMode != want {
			t.Errorf("%s: the access mode is %s, want %s", name, config.AccessMode, want)
		}
		for variable := range variables {
			if !strings.Contains(makefile, variable+`="$(`) {
				t.Errorf("%s: make conformance does not pass %s to the suite", name, variable)
			}
		}
	}
}

func TestTheVariablesOfTheTableAreTheOnesThatTheSuiteReadsAndTheMakeTargetPasses(t *testing.T) {
	asked := map[string]bool{}
	_, _ = facts.ConfigFromEnv(func(key string) string {
		asked[key] = true
		return "1"
	}, "/repo")
	// A run with a class reads the others too, which the first call stopped before.
	_, _ = facts.ConfigFromEnv(func(key string) string {
		asked[key] = true
		if key == "STORAGE_CLASS" {
			return "standard"
		}
		return ""
	}, "/repo")

	page := read(t, "docs", "conformance.md")
	table := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([A-Z_]+)` \\| ([^|]+) \\|").FindAllStringSubmatch(page, -1) {
		table[row[1]] = strings.TrimSpace(row[2])
	}
	makefile := read(t, "Makefile")
	for variable := range asked {
		if _, ok := table[variable]; !ok {
			t.Errorf("the suite reads %s and the table of docs/conformance.md has no row for it", variable)
		}
		if !strings.Contains(makefile, variable+`="$(`) {
			t.Errorf("the suite reads %s and make conformance does not pass it", variable)
		}
	}
	for variable := range table {
		if !asked[variable] {
			t.Errorf("the table of docs/conformance.md has %s, which the suite does not read", variable)
		}
	}
	for variable, want := range map[string]string{
		"ACCESS_MODE": "`" + facts.ReadWriteOnce + "`", "REPORT_DIR": "`" + facts.DefaultReportDir + "`", "TIMEOUT_SCALE": "`1`",
	} {
		if table[variable] != want {
			t.Errorf("the default of %s in the table is %s, want %s", variable, table[variable], want)
		}
	}
	if !strings.Contains(makefile, "ACCESS_MODE ?= "+facts.ReadWriteOnce) || !strings.Contains(makefile, "REPORT_DIR ?= "+facts.DefaultReportDir) {
		t.Error("the defaults of the Makefile are not the ones of the suite")
	}
}

func TestTheTimeOfARunIsTheOneThatTheMakeTargetGives(t *testing.T) {
	if !strings.Contains(read(t, "Makefile"), "CONFORMANCE_MINUTES ?= 140") {
		t.Error("the Makefile does not give a run 140 minutes")
	}
	page := squash(read(t, "docs", "conformance.md"))
	for _, want := range []string{"after 140 minutes", "`CONFORMANCE_MINUTES=280`", "122 minutes between them"} {
		if !strings.Contains(page, want) {
			t.Errorf("docs/conformance.md does not say %q", want)
		}
	}
	// The checks have the time that the Makefile and the page say between them.
	var total time.Duration
	for _, def := range Definitions() {
		total += def.Timeout
	}
	if want := 122 * time.Minute; total != want {
		t.Errorf("the checks have %s between them, and the Makefile and the page say %s", total, want)
	}
}

func TestTheMakeTargetSaysWhenItExitsWithAnError(t *testing.T) {
	makefile := read(t, "Makefile")
	line := regexp.MustCompile(`(?m)^conformance:.*## (.*)$`).FindStringSubmatch(makefile)
	if line == nil {
		t.Fatal("the Makefile has no help text for the target conformance")
	}
	if !strings.Contains(line[1], "exits 0 when it ran to the end, whatever the status, and non-zero when it did not") {
		t.Errorf("the help text of make conformance does not say what its exit status is for: %s", line[1])
	}
	page := read(t, "docs", "conformance.md")
	if !strings.Contains(squash(page), "`make conformance` exits 0 when the suite ran to the end, whatever the status of the report") {
		t.Error("docs/conformance.md does not say what the exit status is for")
	}
}

func TestTheCommandsToFindWhatARunLeftUseTheLabelOfItsNamespaces(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	commands := strings.Split(strings.TrimSpace(block(t, page, "find-what-a-run-left")), "\n")
	if len(commands) != 2 {
		t.Fatalf("the block has %d commands, want the one that lists and the one that removes", len(commands))
	}
	for i, verb := range []string{"get", "delete"} {
		want := fmt.Sprintf("kubectl %s namespace -l %s", verb, facts.RunLabel)
		if commands[i] != want {
			t.Errorf("command %d is %q, want %q", i+1, commands[i], want)
		}
	}
}

// commands are the commands of a block, a command that goes on over the end of a line made one line.
func commands(body string) []string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(body, "\\\n", " ")), "\n")
	for i := range lines {
		lines[i] = squash(lines[i])
	}
	return lines
}

func TestAContributorInstallsAndRemovesAReleaseAsTheQuickstartDoes(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	quickstart := read(t, "docs", "quickstart.md")

	if choose := commands(block(t, page, "choose-the-release")); !slices.Equal(choose, []string{"VERSION=x.y.z"}) {
		t.Errorf("the release is chosen with %q, want a VERSION that the reader fills in", choose)
	}
	// The install is the quickstart's, which its own test runs, with the release that the reader chose for its version.
	install := commands(block(t, page, "install-the-release"))
	theirs := commands(block(t, quickstart, "install"))
	version := regexp.MustCompile(`--version \S+`)
	want := []string{version.ReplaceAllString(theirs[0], `--version "$$VERSION"`)}
	if len(theirs) != 1 || !slices.Equal(install, want) {
		t.Errorf("the install of the page is %q, want %q", install, want)
	}

	for _, command := range commands(block(t, page, "remove-the-release")) {
		if !strings.Contains(quickstart, "\n"+command+"\n") {
			t.Errorf("the quickstart does not remove Treebind with %q", command)
		}
	}
}

func TestAContributorChecksOutTheTagOfTheReleaseAndOnlyReadsTheCluster(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	module := regexp.MustCompile(`(?m)^module (\S+)$`).FindStringSubmatch(read(t, "go.mod"))
	if module == nil {
		t.Fatal("go.mod names no module")
	}
	want := []string{`git clone --depth 1 --branch "v$VERSION" https://` + module[1] + ".git", "cd " + filepath.Base(module[1])}
	if got := commands(block(t, page, "check-out-the-release")); !slices.Equal(got, want) {
		t.Errorf("the checkout of the page is %q, want %q", got, want)
	}

	for _, command := range commands(block(t, page, "look-at-the-cluster")) {
		if !strings.HasPrefix(command, "kubectl get ") && command != "kubectl config current-context" {
			t.Errorf("%q does not only read the cluster", command)
		}
	}
}

func TestThePageNamesTheReleasesThatTheSuiteStopsAt(t *testing.T) {
	page := squash(read(t, "docs", "conformance.md"))
	const newer = "newer than 0.0.1-alpha.6"
	fault := facts.OperatorFault("True", "", false)
	if !strings.Contains(page, newer) || !strings.Contains(fault, newer) {
		t.Errorf("the page and the suite do not both ask for a release %s: the suite says %q", newer, fault)
	}
	// The suite sends the reader to the page, under a heading that it has.
	if !strings.Contains(fault, "docs/conformance.md#on-your-own-cluster") || !strings.Contains(page, "## On your own cluster") {
		t.Errorf("the suite sends the reader to a part of the page that is not there: %q", fault)
	}
}

func TestTheTableOfTheChecksIsMadeFromTheDefinitions(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	_, rest, found := strings.Cut(page, "<!-- checks -->\n")
	if !found {
		t.Fatal("docs/conformance.md has no table of the checks")
	}
	table, _, found := strings.Cut(rest, "<!-- /checks -->")
	if !found {
		t.Fatal("the table of the checks is not closed")
	}

	var want strings.Builder
	want.WriteString("| Check | Kind | Needs | What it proves |\n| :-- | :-- | :-- | :-- |\n")
	for _, def := range Definitions() {
		needs := make([]string, 0, len(def.Needs))
		for _, need := range def.Needs {
			needs = append(needs, "`"+need+"`")
		}
		fmt.Fprintf(&want, "| `%s` | %s | %s | %s |\n", def.Name, def.Kind, strings.Join(needs, ", "), def.Proves)
	}
	// A line break and the width of a column are not what the page says.
	if squash(table) != squash(want.String()) {
		t.Errorf("the table of the checks in docs/conformance.md is not the one that Definitions gives:\n%s\nwant\n%s", table, want.String())
	}
}

func TestThePageUsesTheWordsOfTheReport(t *testing.T) {
	page := read(t, "docs", "conformance.md")
	for _, word := range []string{
		string(report.Supported), string(report.Partial), string(report.Failed), string(report.NotTested),
		string(report.AllPassed), string(report.SomeFailed), string(report.DidNotRun),
		string(report.Pass), string(report.Fail), string(report.Skipped),
		string(report.Required), string(report.Informational),
		report.VolumeRefused, report.RunEndedBeforeCheck,
		"ObjectStoreVolume", "NoExclusiveCreate", "NoAtomicRename",
		report.JSONFile, report.MarkdownFile, facts.DefaultReportDir, report.ScopeLabel,
	} {
		if !strings.Contains(page, word) {
			t.Errorf("docs/conformance.md does not use %q", word)
		}
	}

	// The reason of a check that the access mode of the run does not ask for is the one that the recorder gives.
	recorder, err := report.NewRecorder(facts.ReadWriteOnce, []report.Definition{
		{Name: "x/many", Kind: report.Required, Timeout: 1, Modes: []string{facts.ReadWriteMany}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reason := recorder.Blocker("x/many"); !strings.Contains(page, "`"+reason+"`") {
		t.Errorf("docs/conformance.md does not give the reason %q of a check that is for another access mode", reason)
	}
	for _, reason := range []string{"`<check> failed`"} {
		if !strings.Contains(page, reason) {
			t.Errorf("docs/conformance.md does not give the reason %s", reason)
		}
	}
}
