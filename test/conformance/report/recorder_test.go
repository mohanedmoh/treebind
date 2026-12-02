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

package report

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// definitions are five checks as a run defines them: the claim, what needs it, a check for ReadWriteMany only that needs it too,
// and an informational one.
func definitions() []Definition {
	return []Definition{
		{Name: nameClaim, Kind: Required, Timeout: time.Minute},
		{Name: nameReady, Kind: Required, Timeout: time.Minute, Needs: []string{nameClaim}},
		{Name: nameWrite, Kind: Required, Timeout: time.Minute, Needs: []string{nameReady}},
		{Name: nameRename, Kind: Required, Timeout: time.Minute, Needs: []string{nameReady}, Modes: []string{modeRWX}},
		{Name: nameFacts, Kind: Informational, Timeout: time.Minute, Needs: []string{nameClaim}},
	}
}

func recorder(t *testing.T, mode string) *Recorder {
	t.Helper()
	r, err := NewRecorder(mode, definitions())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func record(t *testing.T, r *Recorder, check Check) {
	t.Helper()
	if err := r.Record(check); err != nil {
		t.Fatal(err)
	}
}

func TestNewRecorderRefusesDefinitionsThatCannotBeRun(t *testing.T) {
	const minute = time.Minute
	readWriteMany := Definition{Name: nameRWX, Kind: Required, Timeout: minute, Modes: []string{modeRWX}}
	for name, tc := range map[string]struct {
		defs []Definition
		want string
	}{
		"no group":            {[]Definition{{Name: "claim", Kind: Required, Timeout: minute}}, "group/name"},
		"no name":             {[]Definition{{Kind: Required, Timeout: minute}}, "group/name"},
		"not applicable kind": {[]Definition{{Name: nameAB, Kind: NotApplicable, Timeout: minute}}, "required or informational"},
		"no kind":             {[]Definition{{Name: nameAB, Timeout: minute}}, "required or informational"},
		"twice": {[]Definition{
			{Name: nameAB, Kind: Required, Timeout: minute}, {Name: nameAB, Kind: Required, Timeout: minute},
		}, "twice"},
		"no timeout": {[]Definition{{Name: nameAB, Kind: Required}}, "no timeout"},
		"a need that comes after": {[]Definition{
			{Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{"a/c"}}, {Name: "a/c", Kind: Required, Timeout: minute},
		}, "not defined before"},
		"a need that is unknown": {[]Definition{{Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{nameXY}}}, "not defined before"},
		"a required check needs an informational one": {[]Definition{
			{Name: nameInfo, Kind: Informational, Timeout: minute},
			{Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{nameInfo}},
		}, "informational"},
		"a check of every mode needs one of ReadWriteMany": {[]Definition{
			readWriteMany, {Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{nameRWX}},
		}, "ReadWriteMany only"},
		"a check for another mode needs one of ReadWriteMany": {[]Definition{
			readWriteMany, {Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{nameRWX}, Modes: []string{modeRWO}},
		}, "which is not"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRecorder(modeRWO, tc.defs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one that says %q", err, tc.want)
			}
		})
	}

	if _, err := NewRecorder(modeRWX, []Definition{
		{Name: "a/both", Kind: Required, Timeout: minute, Modes: []string{modeRWX, modeRWO}},
		{Name: nameAB, Kind: Required, Timeout: minute, Needs: []string{"a/both"}, Modes: []string{modeRWX}},
	}); err != nil {
		t.Errorf("a check for ReadWriteMany that needs one for both modes: %v", err)
	}
}

func TestBlockerSaysWhyACheckCannotRun(t *testing.T) {
	for name, tc := range map[string]struct {
		mode    string
		results []Check
		check   string
		want    string
	}{
		"a check with no need can run": {modeRWO, nil, nameClaim, ""},
		"a check whose need passed can run": {
			modeRWO, []Check{{Name: nameClaim, Result: Pass}}, nameReady, "",
		},
		"a check whose need failed is skipped, naming it": {
			modeRWO, []Check{{Name: nameClaim, Result: Fail, Reason: reasonNotBound}}, nameReady, claimFailed,
		},
		"the cause is told as the first check that failed, down the chain": {
			modeRWO, []Check{
				{Name: nameClaim, Result: Fail, Reason: reasonNotBound},
				{Name: nameReady, Result: Skipped, Reason: claimFailed},
			}, nameWrite, claimFailed,
		},
		"a volume that was refused is told as that, and not as a failed check": {
			modeRWO, []Check{
				{Name: nameClaim, Result: Pass},
				{Name: nameReady, Result: Fail, Reason: "refused", Refusal: refusalRename},
			}, nameWrite, VolumeRefused,
		},
		"and down the chain of a volume that was refused": {
			modeRWX, []Check{
				{Name: nameClaim, Result: Pass},
				{Name: nameReady, Result: Fail, Reason: "refused", Refusal: refusalRename},
				{Name: nameWrite, Result: Skipped, Reason: VolumeRefused},
			}, nameRename, VolumeRefused,
		},
		"a skipped need passes its reason on": {
			modeRWO, []Check{{Name: nameClaim, Result: Skipped, Reason: "something else"}}, nameReady, "something else",
		},
		"a need that has not run": {modeRWO, nil, nameReady, "volume/claim has not run"},
		"a check for ReadWriteMany does not run on ReadWriteOnce": {
			modeRWO, []Check{{Name: nameClaim, Result: Pass}, {Name: nameReady, Result: Pass}},
			nameRename, reasonRWXOnly,
		},
		"a check for ReadWriteMany runs on ReadWriteMany": {
			modeRWX, []Check{{Name: nameClaim, Result: Pass}, {Name: nameReady, Result: Pass}}, nameRename, "",
		},
		"a check that is not defined": {modeRWO, nil, nameXY, "the check x/y is not defined"},
	} {
		t.Run(name, func(t *testing.T) {
			r := recorder(t, tc.mode)
			for _, check := range tc.results {
				record(t, r, check)
			}
			if got := r.Blocker(tc.check); got != tc.want {
				t.Errorf("Blocker(%s) = %q, want %q", tc.check, got, tc.want)
			}
		})
	}
}

func TestRecordRefusesAResultThatDoesNotSayWhatItMeans(t *testing.T) {
	for name, tc := range map[string]struct {
		check Check
		want  string
	}{
		"a check that is not defined":        {Check{Name: nameXY, Result: Pass}, "not defined"},
		"a result that is none of the three": {Check{Name: nameClaim, Result: "Passed"}, "not Pass, Fail or Skipped"},
		"no result":                          {Check{Name: nameClaim}, "not Pass, Fail or Skipped"},
		"a pass with a reason":               {Check{Name: nameClaim, Result: Pass, Reason: "fine"}, "passed and gives the reason"},
		"a failure with no reason":           {Check{Name: nameClaim, Result: Fail}, wantNoReason},
		"a failure with a reason of spaces":  {Check{Name: nameClaim, Result: Fail, Reason: "  "}, wantNoReason},
		"a skip with no reason":              {Check{Name: nameClaim, Result: Skipped}, wantNoReason},
		"a refusal of a check that was skipped": {
			Check{Name: nameClaim, Result: Skipped, Reason: "x", Refusal: refusalRename}, "did not fail",
		},
		"a refusal of a check that passed": {Check{Name: nameClaim, Result: Pass, Refusal: refusalRename}, "did not fail"},
	} {
		t.Run(name, func(t *testing.T) {
			err := recorder(t, modeRWO).Record(tc.check)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one that says %q", err, tc.want)
			}
		})
	}

	r := recorder(t, modeRWO)
	record(t, r, Check{Name: nameClaim, Result: Pass})
	if err := r.Record(Check{Name: nameClaim, Result: Fail, Reason: "again"}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("a check that ended twice: %v", err)
	}
	if got := r.Checks()[0]; got.Result != Pass {
		t.Errorf("the second result replaced the first: %+v", got)
	}
}

func TestChecksAreAllThereInTheOrderOfTheDefinitionsWithTheKindOfTheRun(t *testing.T) {
	r := recorder(t, modeRWO)
	record(t, r, Check{Name: nameReady, Result: Skipped, Reason: claimFailed, Kind: Informational, Duration: time.Second})
	record(t, r, Check{Name: nameClaim, Result: Fail, Reason: reasonNotBound, Duration: 3 * time.Second})

	got := r.Checks()
	names := make([]string, 0, len(got))
	for _, check := range got {
		names = append(names, check.Name)
	}
	if want := []string{nameClaim, nameReady, nameWrite, nameRename, nameFacts}; !slices.Equal(names, want) {
		t.Fatalf("checks %v, want %v", names, want)
	}
	for _, want := range []Check{
		// The kind is the definition's, and not what the check said.
		{Name: nameClaim, Kind: Required, Result: Fail, Reason: reasonNotBound, Duration: 3 * time.Second},
		{Name: nameReady, Kind: Required, Result: Skipped, Reason: claimFailed, Duration: time.Second},
		{Name: nameWrite, Kind: Required, Result: Skipped, Reason: RunEndedBeforeCheck},
		{Name: nameRename, Kind: NotApplicable, Result: Skipped, Reason: reasonRWXOnly},
		{Name: nameFacts, Kind: Informational, Result: Skipped, Reason: RunEndedBeforeCheck},
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no check %+v in %+v", want, got)
		}
	}
}

func TestACheckThatTheModeDoesNotAskForIsRecordedAsNotApplicableAndDecidesNothing(t *testing.T) {
	r := recorder(t, modeRWO)
	record(t, r, Check{Name: nameClaim, Result: Pass})
	record(t, r, Check{Name: nameReady, Result: Pass})
	record(t, r, Check{Name: nameWrite, Result: Pass})
	record(t, r, Check{Name: nameFacts, Result: Pass})
	// The suite records what Blocker says of a check, as the spec of a check does, and the kind is the run's.
	record(t, r, Check{Name: nameRename, Result: Skipped, Reason: r.Blocker(nameRename)})

	checks := r.Checks()
	var rename Check
	for _, check := range checks {
		if check.Name == nameRename {
			rename = check
		}
	}
	if rename.Kind != NotApplicable || rename.Result != Skipped || rename.Reason != reasonRWXOnly {
		t.Errorf("the check that the mode does not ask for is %+v", rename)
	}
	if unrun := r.Unrun(); len(unrun) != 0 {
		t.Errorf("a run that recorded every check has unrun checks: %v", unrun)
	}
	if got := Assess(checks, true); got.Status != Supported {
		t.Errorf("the status is %+v, and the check that the run does not ask for decides nothing", got)
	}
	if got := (Report{Checks: checks}).Overall(); got != AllPassed {
		t.Errorf("the overall result is %q", got)
	}
}

func TestUnrunNamesTheChecksThatTheRunDidNotGetTo(t *testing.T) {
	r := recorder(t, modeRWO)
	if got, want := r.Unrun(), []string{nameClaim, nameReady, nameWrite, nameFacts}; !slices.Equal(got, want) {
		t.Errorf("Unrun = %v, want %v: a check for ReadWriteMany is not one that the run did not get to", got, want)
	}
	record(t, r, Check{Name: nameClaim, Result: Pass})
	record(t, r, Check{Name: nameReady, Result: Skipped, Reason: "x"})
	if got, want := r.Unrun(), []string{nameWrite, nameFacts}; !slices.Equal(got, want) {
		t.Errorf("Unrun = %v, want %v", got, want)
	}
	if got := recorder(t, modeRWX).Unrun(); !slices.Contains(got, nameRename) {
		t.Errorf("Unrun = %v, want across/rename in it for a ReadWriteMany run", got)
	}
}

func TestTheRecorderKeepsTheDefinitionsItWasGiven(t *testing.T) {
	defs := definitions()
	r, err := NewRecorder(modeRWO, defs)
	if err != nil {
		t.Fatal(err)
	}
	defs[0].Name = "changed/name"
	if got := r.Definitions()[0].Name; got != nameClaim {
		t.Errorf("the caller changed the definitions of the recorder: %s", got)
	}
}

func TestDefinitionsAreACopy(t *testing.T) {
	r := recorder(t, modeRWO)
	r.Definitions()[0].Name = "changed/name"
	if got := r.Definitions()[0].Name; got != nameClaim {
		t.Errorf("a caller changed the definitions of the recorder: %s", got)
	}
	if _, ok := r.Definition(nameClaim); !ok {
		t.Error("the definition is gone")
	}
}
