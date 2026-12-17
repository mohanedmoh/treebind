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
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The holders of the tests, as an agent names itself: the name of its pod and a token of its start.
const (
	holderOld     = "conformance-sync-0-029488ae"
	holderNew     = "conformance-sync-0-195833b5"
	holderStandby = "conformance-standby-sync-0-77aa01cc"
)

// slotLine is a line that SlotsScript prints for a slot, as the agent writes its record.
func slotLine(number, holder string, epoch string, released bool) string {
	record := `{"version":1,"epoch":` + epoch + `,"holder":"` + holder + `","time":"2026-12-02T21:03:53.97902911Z","released":false}`
	if released {
		record = strings.Replace(record, `"released":false`, `"released":true`, 1)
	}
	return number + " " + record + "\n"
}

func TestSlotsScriptListsTheDirectoryItIsGiven(t *testing.T) {
	script := SlotsScript("/vol/.treebind/lock")
	for _, want := range []string{"cd /vol/.treebind/lock && ", "for f in slot-*", `echo "${f#slot-} $r"`} {
		if !strings.Contains(script, want) {
			t.Errorf("SlotsScript = %q, want it to hold %q", script, want)
		}
	}
}

func TestSlotsScriptListsTheSlotsOfADirectory(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run the script with")
	}
	dir := t.TempDir()
	run := func() string {
		t.Helper()
		output, err := exec.Command(shell, "-c", SlotsScript(dir)).CombinedOutput()
		if err != nil {
			t.Fatalf("the script failed: %v: %s", err, output)
		}
		return string(output)
	}
	// A directory with no slot lists none, and not the pattern.
	if output := run(); output != "" {
		t.Errorf("the script lists %q in a directory with no slot", output)
	}
	record := `{"version":1,"epoch":36,"holder":"` + holderOld + `","time":"2026-12-02T21:03:53Z","released":false}`
	for name, content := range map[string]string{
		"slot-00000000000000000036": record, "slot-00000000000000000039": "", "other": "not a slot",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	slots, err := ParseSlots(run())
	want := []Slot{{Number: 36, Holder: holderOld, Epoch: 36}, {Number: 39}}
	if err != nil || !reflect.DeepEqual(slots, want) {
		t.Errorf("the script lists %+v (%v), want %+v", slots, err, want)
	}
	if output, err := exec.Command(shell, "-c", SlotsScript(filepath.Join(dir, "none"))).CombinedOutput(); err == nil {
		t.Errorf("the script lists %q in a directory that is not there, and does not fail", output)
	}
}

func TestParseSlotsReadsWhatTheScriptPrints(t *testing.T) {
	output := slotLine("00000000000000000036", holderOld, "36", false) + slotLine("00000000000000000039", holderOld, "36", true) +
		"00000000000000000040 \n" + "00000000000000000041 {\"epoch\":4\n"
	got, err := ParseSlots(output)
	if err != nil {
		t.Fatal(err)
	}
	want := []Slot{
		{Number: 36, Holder: holderOld, Epoch: 36},
		{Number: 39, Holder: holderOld, Epoch: 36, Released: true},
		// A slot whose record is not written yet, and one whose record is torn, are of a holder that is not known.
		{Number: 40},
		{Number: 41},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseSlots = %+v, want %+v", got, want)
	}
	for _, output := range []string{"sh: cd: can't cd to /vol/.treebind/lock: Permission denied\n", "slot-12 {}\n", "-1 {}\n"} {
		if got, err := ParseSlots(output); err == nil {
			t.Errorf("ParseSlots(%q) = %+v and no error", output, got)
		}
	}
}

func TestLockSeenKeepsWhatOneListingShowedAndTheNextDidNot(t *testing.T) {
	var seen LockSeen
	seen.Add([]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 22}})
	// The holder removed its slot 22 after it wrote its record, and made 25.
	seen.Add([]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 25, Holder: holderOld, Epoch: 19}})
	// A slot that a later listing shows before its record is written keeps the record that an earlier one read.
	seen.Add([]Slot{{Number: 25}, {Number: 22, Holder: holderOld, Epoch: 19}})
	want := []Slot{
		{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 22, Holder: holderOld, Epoch: 19}, {Number: 25, Holder: holderOld, Epoch: 19},
	}
	if got := seen.Slots(); !reflect.DeepEqual(got, want) {
		t.Errorf("Slots = %+v, want %+v", got, want)
	}
	// Many slots come out in the order of their numbers, whatever the order they were seen in.
	var many LockSeen
	for _, number := range []uint64{90, 12, 55, 3, 77, 41, 18, 66, 29, 84} {
		many.Add([]Slot{{Number: number}})
	}
	numbers := make([]uint64, 0, 10)
	for _, slot := range many.Slots() {
		numbers = append(numbers, slot.Number)
	}
	if !slices.IsSorted(numbers) || len(numbers) != 10 {
		t.Errorf("Slots are in the order %v", numbers)
	}
}

func TestLockSeenNamesTheHoldersInTheOrderOfTheirEpochs(t *testing.T) {
	var seen LockSeen
	seen.Add([]Slot{{Number: 31, Holder: holderNew, Epoch: 31}, {Number: 19, Holder: holderOld, Epoch: 19}, {Number: 33}})
	seen.Add([]Slot{{Number: 40, Holder: "conformance-sync-0-0000aaaa", Epoch: 40}, {Number: 41, Holder: "a-holder", Epoch: 40}})
	want := []string{holderOld, holderNew, "a-holder", "conformance-sync-0-0000aaaa"}
	if got := seen.Holders(); !reflect.DeepEqual(got, want) {
		t.Errorf("Holders = %q, want %q", got, want)
	}
}

func TestHoldersFromLeavesOutTheSlotsOfTheTenuresBefore(t *testing.T) {
	var seen LockSeen
	// The release of the holder before, which the next holder removes at its first heartbeat, and two slots of the next.
	seen.Add([]Slot{{Number: 26, Holder: holderOld, Epoch: 19, Released: true}, {Number: 27, Holder: holderNew, Epoch: 27},
		{Number: 30, Holder: holderNew, Epoch: 27}})
	if got := seen.HoldersFrom(27); !reflect.DeepEqual(got, []string{holderNew}) {
		t.Errorf("HoldersFrom(27) = %q, want the holder from 27 on", got)
	}
	seen.Add([]Slot{{Number: 31, Holder: holderStandby, Epoch: 31}})
	if got := seen.HoldersFrom(27); !reflect.DeepEqual(got, []string{holderNew, holderStandby}) {
		t.Errorf("HoldersFrom(27) = %q, want the holder from 27 on and the one after it", got)
	}
	// A tenure that has made only its first slot, the one of its epoch, counts from it.
	if got := seen.HoldersFrom(31); !reflect.DeepEqual(got, []string{holderStandby}) {
		t.Errorf("HoldersFrom(31) = %q, want the holder whose first slot is 31", got)
	}
	if got := seen.HoldersFrom(32); len(got) != 0 {
		t.Errorf("HoldersFrom(32) = %q, want none", got)
	}
}

func TestTwoHoldersHoldsAHandOverWhereEachHolderStoppedBeforeTheNext(t *testing.T) {
	for name, slots := range map[string][]Slot{
		"one holder": {{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 22, Holder: holderOld, Epoch: 19}},
		"a release that the next holder followed": {
			{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 26, Holder: holderOld, Epoch: 19, Released: true},
			{Number: 27, Holder: holderNew, Epoch: 27}, {Number: 30, Holder: holderNew, Epoch: 27},
		},
		"a holder that was taken over after a TTL, which made no slot after it": {
			{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 22, Holder: holderOld, Epoch: 19},
			{Number: 23, Holder: holderNew, Epoch: 23},
		},
		"a slot of no holder above the epoch of another": {
			{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 23, Holder: holderNew, Epoch: 23}, {Number: 24},
		},
	} {
		var seen LockSeen
		seen.Add(slots)
		if problems := seen.TwoHolders(); len(problems) != 0 {
			t.Errorf("%s: TwoHolders = %q", name, problems)
		}
	}
}

func TestTwoHoldersSaysWhereTwoAgentsHeldTheLockAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		slots []Slot
		want  string
	}{
		"no slot": {nil, "no slot of the writer lock was seen"},
		"a heartbeat after the next holder took over": {
			[]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 23, Holder: holderNew, Epoch: 23},
				{Number: 25, Holder: holderOld, Epoch: 19}},
			"the holder " + holderOld + " made the slot 25 after " + holderNew + " took the lock at the epoch 23: two agents held it at once",
		},
		"a release after the next holder took over": {
			[]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 23, Holder: holderNew, Epoch: 23},
				{Number: 24, Holder: holderOld, Epoch: 19, Released: true}},
			"the holder " + holderOld + " made the slot 24 after " + holderNew,
		},
		"a second agent that took the lock": {
			[]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 20, Holder: holderStandby, Epoch: 20},
				{Number: 21, Holder: holderOld, Epoch: 19}},
			"the holder " + holderOld + " made the slot 21 after " + holderStandby,
		},
		"a holder that took the lock twice": {
			[]Slot{{Number: 19, Holder: holderOld, Epoch: 19}, {Number: 25, Holder: holderOld, Epoch: 25}},
			"the holder " + holderOld + " wrote the epochs 19 and 25",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen LockSeen
			seen.Add(tc.slots)
			problems := seen.TwoHolders()
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Errorf("TwoHolders = %q, want one that says %q", problems, tc.want)
			}
		})
	}
}

// agentLog is the log of an agent that took the lock, as it was on kind, and standbyLog the log of one that waits for it.
const (
	agentLog = `time=2026-12-02T21:01:36.680Z level=INFO msg="serving the status endpoint" address=[::]:8080 namespace=ns name=conformance
time=2026-12-02T21:01:36.693Z level=INFO msg="volume check" check=POSIX outcome=Passed reason="" message="/work/.treebind/probe-conformance-sync-0_1 refuses a second exclusive create of a name, and a rename replaces a file. A probe cannot prove that a rename is atomic"
time=2026-12-02T21:01:36.697Z level=INFO msg="writer lock" check=Lock outcome=Passed reason="" message="this agent holds the writer lock of the volume as conformance-sync-0-029488ae, from epoch 19"
time=2026-12-02T21:01:37.074Z level=INFO msg=checkout check=Checkout outcome=Passed reason="" message="reopened the checkout of the branch main (85fe62afbe7f) in /work/dashboards"
time=2026-12-02T21:01:37.113Z level=INFO msg=scan check=Changes outcome=Passed reason="" message="no local changes"
time=2026-12-02T21:01:41.921Z level=INFO msg=pull check=Pull outcome=Passed reason="" message="the checkout is at the tip of the branch main (85fe62afbe7f)"
`
	standbyLog = `time=2026-12-02T21:04:37.934Z level=INFO msg="serving the status endpoint" address=[::]:8080 namespace=ns name=conformance-standby
time=2026-12-02T21:04:37.953Z level=INFO msg="volume check" check=Mount outcome=Passed reason="" message="/work is on the volume mounted at /work (ext4, read-write)"
time=2026-12-02T21:04:37.954Z level=INFO msg="volume check" check=POSIX outcome=Passed reason="" message="/work/.treebind/probe-conformance-standby-sync-0_1 refuses a second exclusive create of a name, and a rename replaces a file. A probe cannot prove that a rename is atomic"
`
)

func TestHolderOfTellsTheAgentsOfAPodFromThoseOfAPodWhoseNameEndsTheSame(t *testing.T) {
	const first, second = "conformance-sync-0", "conformance-standby-sync-0"
	cases := []struct {
		holder, pod string
		want        bool
	}{
		{first + "-902b0316", first, true},
		{second + "-902b0316", second, true},
		{second + "-902b0316", first, false},
		{first + "-902b0316", second, false},
		{first + "-", first, false},
		{first, first, false},
		{first + "1-902b0316", first, false},
		{first + "-1-902b0316", first, false},
		{"", first, false},
		{"902b0316", first, false},
	}
	for _, c := range cases {
		if got := HolderOf(c.holder, c.pod); got != c.want {
			t.Errorf("HolderOf(%q, %q) = %t, want %t", c.holder, c.pod, got, c.want)
		}
	}
}

func TestLockTakenReadsTheHolderAndTheEpochOfTheLastLineThatSaysSo(t *testing.T) {
	holder, epoch, ok := LockTaken(agentLog)
	if !ok || holder != holderOld || epoch != 19 {
		t.Errorf("LockTaken = %q, %d, %t", holder, epoch, ok)
	}
	again := agentLog + `time=2026-12-02T21:05:00.000Z level=INFO msg="writer lock" check=Lock outcome=Passed reason="" message="this agent holds the writer lock of the volume as conformance-sync-0-195833b5, from epoch 27"` + "\n"
	if holder, epoch, ok := LockTaken(again); !ok || holder != holderNew || epoch != 27 {
		t.Errorf("LockTaken of a log with two lines = %q, %d, %t, want the last", holder, epoch, ok)
	}
	failed := `time=2026-12-02T21:05:00.000Z level=WARN msg="writer lock" check=Lock outcome=Failed reason=LockFailed message="the volume refused"` + "\n"
	for name, log := range map[string]string{"a waiting agent": standbyLog, "a lock that failed": failed, "no log": ""} {
		if holder, epoch, ok := LockTaken(log); ok {
			t.Errorf("%s: LockTaken = %q, %d, true", name, holder, epoch)
		}
	}
}

func TestStepsTakenAreTheLinesOfTheHolderOfTheLock(t *testing.T) {
	if steps := StepsTaken(standbyLog); len(steps) != 0 {
		t.Errorf("StepsTaken of an agent that waits = %q", steps)
	}
	steps := StepsTaken(agentLog)
	if len(steps) != 4 || !strings.Contains(steps[0], `msg="writer lock"`) || !strings.Contains(steps[3], "check=Pull") {
		t.Errorf("StepsTaken of an agent that took the lock = %q, want the lock, the checkout, the scan and the pull", steps)
	}
	for _, line := range []string{
		`time=t level=INFO msg=commit check=Commit outcome=Passed reason="" message="committed 16 files as 25e5b4ff303f"`,
		`time=t level=INFO msg=push check=Push outcome=Passed reason="" message="pushed 1 commit"`,
		`time=t level=WARN msg=pull check=Conflict outcome=Passed reason=ConflictResolved message="resolved"`,
	} {
		if steps := StepsTaken(line); len(steps) != 1 {
			t.Errorf("StepsTaken(%q) = %q", line, steps)
		}
	}
}

func TestParsePodsReadsTheListingOfTheSyncPods(t *testing.T) {
	got, err := ParsePods("5dd0e97d|true\n864ea0cd|false\n23c8cdfc|\n")
	want := []Pod{{UID: "5dd0e97d", Ready: true}, {UID: "864ea0cd"}, {UID: "23c8cdfc"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ParsePods = %+v, %v, want %+v", got, err, want)
	}
	if got, err := ParsePods(""); err != nil || len(got) != 0 {
		t.Errorf("ParsePods of no pod = %+v, %v", got, err)
	}
	for _, output := range []string{"5dd0e97d\n", "|true\n"} {
		if got, err := ParsePods(output); err == nil {
			t.Errorf("ParsePods(%q) = %+v and no error", output, got)
		}
	}
}

func TestReadyTogetherSaysWhenTwoSyncPodsWereReadyAtOnce(t *testing.T) {
	const old, new = "old", "new"
	rollout := [][]Pod{{{UID: old, Ready: true}}, {{UID: old}}, {}, {{UID: new}}, {{UID: new, Ready: true}}}
	if problems := ReadyTogether(rollout); len(problems) != 0 {
		t.Errorf("ReadyTogether of a rollout with one ready pod at a time = %q", problems)
	}
	twice := [][]Pod{{{UID: old, Ready: true}}, {{UID: old}}, {}, {{UID: new}}, {{UID: new, Ready: true}},
		{{UID: old, Ready: true}, {UID: new, Ready: true}}}
	problems := ReadyTogether(twice)
	if len(problems) != 1 || !strings.Contains(problems[0], "the sync pods old and new were ready at once, in the listing 6 of 6") {
		t.Errorf("ReadyTogether = %q", problems)
	}
	both, oldAndThird := []Pod{{UID: old, Ready: true}, {UID: new, Ready: true}}, []Pod{{UID: old, Ready: true}, {UID: "third", Ready: true}}
	runs := [][]Pod{both, both, both, {{UID: old, Ready: true}}, both, oldAndThird, oldAndThird}
	want := []string{
		"the sync pods old and new were ready at once, in the listings 1 to 3 of 7",
		"the sync pods old and new were ready at once, in the listing 5 of 7",
		"the sync pods old and third were ready at once, in the listings 6 to 7 of 7",
	}
	if problems := ReadyTogether(runs); !slices.Equal(problems, want) {
		t.Errorf("ReadyTogether of runs of listings = %q, want %q", problems, want)
	}
	if problems := ReadyTogether(nil); len(problems) != 1 || !strings.Contains(problems[0], "not listed") {
		t.Errorf("ReadyTogether of no listing = %q", problems)
	}
}

func TestVolumeCheckedIsTheLineOfTheProbeThatPassed(t *testing.T) {
	if !VolumeChecked(standbyLog) || !VolumeChecked(agentLog) {
		t.Error("VolumeChecked does not find the probe that passed")
	}
	failed := `time=2026-12-02T21:04:37.954Z level=WARN msg="volume check" check=POSIX outcome=Failed reason=NoExclusiveCreate message="x"`
	mount := `time=2026-12-02T21:04:37.953Z level=INFO msg="volume check" check=Mount outcome=Passed reason="" message="x"`
	for _, log := range []string{failed, mount, ""} {
		if VolumeChecked(log) {
			t.Errorf("VolumeChecked(%q) is true", log)
		}
	}
}

func TestVolumeProbeIsWhatTheAgentSaidItMeasured(t *testing.T) {
	const prefix = `time=2026-12-02T21:04:37.955Z level=INFO msg="volume probe" `
	first := prefix + "symlinks=yes executableBit=yes case=keeps ownEvents=yes otherClientsEvents=complete"
	last := prefix + "symlinks=no executableBit=unknown case=folds ownEvents=no otherClientsEvents=thisNodeOnly"
	// The last start of the log is the one that counts, and only the five answers are taken from the line.
	got, ok := VolumeProbe(standbyLog + "\n" + first + "\n" + last + "\n")
	want := "symlinks=no executableBit=unknown case=folds ownEvents=no otherClientsEvents=thisNodeOnly"
	if !ok || got != want {
		t.Errorf("VolumeProbe = %q, %t, want %q, true", got, ok, want)
	}
	// A line without one of the answers, and one that only quotes the message, are not read.
	for _, log := range []string{
		"", standbyLog, prefix + "symlinks=yes executableBit=yes case=keeps ownEvents=yes",
		`time=2026-12-02T21:04:37.955Z level=ERROR msg="run failed" error="msg=\\\"volume probe\\\" symlinks=yes"`,
	} {
		if got, ok := VolumeProbe(log); ok {
			t.Errorf("VolumeProbe(%q) = %q, true, want nothing", log, got)
		}
	}
}

func TestNotBackInSyncNamesTheCheckThatFailed(t *testing.T) {
	if got := NotBackInSync("failure/x"); got != "failure/x failed, and the Treebind did not come back in sync after it" {
		t.Errorf("NotBackInSync = %q", got)
	}
}
