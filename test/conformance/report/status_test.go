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

import "testing"

// c makes a check for a table: a required one unless the kind is given.
func c(name string, result Result, kind ...Kind) Check {
	check := Check{Name: name, Kind: Required, Result: result}
	if len(kind) > 0 {
		check.Kind = kind[0]
	}
	if result != Pass {
		check.Reason = "because"
	}
	return check
}

func refused(name, reason string) Check {
	check := c(name, Fail)
	check.Refusal = reason
	return check
}

func TestAssessGivesTheStatusOfTheMatrix(t *testing.T) {
	for name, tc := range map[string]struct {
		checks    []Check
		completed bool
		want      Verdict
	}{
		"every required check passed is Supported": {
			checks: []Check{c("a/one", Pass), c(nameTwo, Pass), c("b/three", Pass)}, completed: true,
			want: Verdict{Supported, "all 3 required checks passed"},
		},
		"an informational check that failed or was skipped does not change Supported": {
			checks: []Check{c("a/one", Pass), c(nameInfo, Fail, Informational), c("a/info2", Skipped, Informational)}, completed: true,
			want: Verdict{Supported, allOneRequired},
		},
		"a check that is not applicable to the run does not change Supported": {
			checks: []Check{c("a/one", Pass), c("b/rwx", Skipped, NotApplicable)}, completed: true,
			want: Verdict{Supported, allOneRequired},
		},
		"a run that did not run to the end is Not tested, whatever its checks say": {
			checks: []Check{c("a/one", Pass), c(nameTwo, Pass)}, completed: false,
			want: Verdict{NotTested, verdictDidNotRun},
		},
		"a run that did not run to the end is Not tested also when a check failed or the volume was refused": {
			checks: []Check{c("a/one", Pass), refused(nameTwo, refusalRename)}, completed: false,
			want: Verdict{NotTested, verdictDidNotRun},
		},
		"a required check that was skipped is never Supported: it is Partial and names it": {
			checks: []Check{c("a/one", Pass), c("b/rwx", Skipped), c("b/two", Pass)}, completed: true,
			want: Verdict{Partial, "skipped: b/rwx"},
		},
		"two skipped required checks are both named": {
			checks: []Check{c("a/one", Pass), c("b/x", Skipped), c("b/y", Skipped)}, completed: true,
			want: Verdict{Partial, "skipped: b/x, b/y"},
		},
		"some passed and some failed is Partial and names the failed ones": {
			checks: []Check{c("a/one", Pass), c(nameTwo, Fail), c("a/three", Fail), c("a/four", Pass)}, completed: true,
			want: Verdict{Partial, "failed: a/two, a/three"},
		},
		"some passed, one failed and one skipped is Partial and names both": {
			checks: []Check{c("a/one", Pass), c(nameTwo, Fail), c("b/rwx", Skipped)}, completed: true,
			want: Verdict{Partial, "failed: a/two; skipped: b/rwx"},
		},
		"a failed informational check is not named": {
			checks: []Check{c("a/one", Pass), c(nameTwo, Fail), c(nameInfo, Fail, Informational)}, completed: true,
			want: Verdict{Partial, "failed: a/two"},
		},
		"a required check that failed with none passed is Failed": {
			checks: []Check{c("a/one", Fail), c(nameTwo, Skipped)}, completed: true,
			want: Verdict{Failed, "no required check passed; failed: a/one; skipped: a/two"},
		},
		"every required check that failed is Failed": {
			checks: []Check{c("a/one", Fail), c(nameTwo, Fail)}, completed: true,
			want: Verdict{Failed, "no required check passed; failed: a/one, a/two"},
		},
		"a volume that was refused is Failed, with the reason of the agent": {
			checks:    []Check{c("a/claim", Pass), refused("a/volume", "NoExclusiveCreate"), c("b/one", Skipped), c("b/two", Skipped)},
			completed: true, want: Verdict{Failed, "the volume was refused: NoExclusiveCreate"},
		},
		"a volume that was refused is Failed also when other checks passed": {
			checks: []Check{c("a/claim", Pass), c("a/other", Pass), refused("a/volume", "ObjectStoreVolume")}, completed: true,
			want: Verdict{Failed, "the volume was refused: ObjectStoreVolume"},
		},
		"a refusal of an informational check decides nothing": {
			checks:    []Check{c("a/one", Pass), {Name: nameInfo, Kind: Informational, Result: Fail, Reason: "x", Refusal: refusalRename}},
			completed: true, want: Verdict{Supported, allOneRequired},
		},
		"all required checks skipped is Not tested, not Supported": {
			checks: []Check{c("a/one", Skipped), c(nameTwo, Skipped)}, completed: true,
			want: Verdict{NotTested, "no required check ran; skipped: a/one, a/two"},
		},
		"no check at all is Not tested, not Supported": {
			completed: true, want: Verdict{NotTested, "the run has no required check"},
		},
		"only informational checks is Not tested": {
			checks: []Check{c(nameInfo, Pass, Informational)}, completed: true,
			want: Verdict{NotTested, "the run has no required check"},
		},
		"a required check with a result that is none of the three is Not tested": {
			checks: []Check{c(nameAB, Pass), {Name: nameTwo, Kind: Required, Result: "Passed"}}, completed: true,
			want: Verdict{NotTested, "the check a/two has no result"},
		},
		"a required check with no result is Not tested": {
			checks: []Check{c("a/one", Pass), {Name: nameTwo, Kind: Required}}, completed: true,
			want: Verdict{NotTested, "the check a/two has no result"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Assess(tc.checks, tc.completed); got != tc.want {
				t.Errorf("Assess = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestOverallIsWordedAsTheIssueTemplateWordsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		report Report
		want   Overall
	}{
		"every check passed": {Report{Checks: []Check{c("a/one", Pass), c(nameInfo, Pass, Informational)}}, AllPassed},
		"a check that is not applicable is left out": {
			Report{Checks: []Check{c("a/one", Pass), c("b/rwx", Skipped, NotApplicable)}}, AllPassed,
		},
		"a required check failed":          {Report{Checks: []Check{c("a/one", Pass), c(nameTwo, Fail)}}, SomeFailed},
		"an informational check failed":    {Report{Checks: []Check{c("a/one", Pass), c("a/i", Fail, Informational)}}, SomeFailed},
		"a check was skipped":              {Report{Checks: []Check{c("a/one", Pass), c(nameTwo, Skipped)}}, SomeFailed},
		"a problem ends the run":           {Report{Checks: []Check{c("a/one", Pass)}, Problem: "the class is not there"}, DidNotRun},
		"a problem ends a run that failed": {Report{Checks: []Check{c("a/one", Fail)}, Problem: "interrupted"}, DidNotRun},
		"no check applies":                 {Report{Checks: []Check{c("b/rwx", Skipped, NotApplicable)}}, DidNotRun},
		"no check":                         {Report{}, DidNotRun},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.report.Overall(); got != tc.want {
				t.Errorf("Overall = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTheWordsOfTheOverallResultAreTheOptionsOfTheIssueTemplate(t *testing.T) {
	// The strings are the ones that the dropdown of .github/ISSUE_TEMPLATE/conformance_report.yml gives; write_test.go reads
	// the template itself and holds them to it.
	for got, want := range map[Overall]string{
		AllPassed: "All checks passed", SomeFailed: "Some checks failed", DidNotRun: wordsDidNotRun,
	} {
		if string(got) != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	for got, want := range map[Status]string{Supported: "Supported", Partial: "Partial", Failed: "Failed", NotTested: "Not tested"} {
		if string(got) != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestAKindIsNotApplicableToAnAccessModeThatTheCheckDoesNotList(t *testing.T) {
	readWriteMany := Definition{Name: "b/rwx", Kind: Required, Modes: []string{modeRWX}}
	all := Definition{Name: "a/one", Kind: Informational}
	for name, tc := range map[string]struct {
		def  Definition
		mode string
		want Kind
	}{
		"a check for ReadWriteMany on a ReadWriteMany run":    {readWriteMany, modeRWX, Required},
		"a check for ReadWriteMany on a ReadWriteOnce run":    {readWriteMany, modeRWO, NotApplicable},
		"a check of every mode on a ReadWriteOnce run":        {all, modeRWO, Informational},
		"a check of every mode on a ReadWriteMany run":        {all, modeRWX, Informational},
		"a check for a mode is not for another by its prefix": {readWriteMany, "ReadWriteManyX", NotApplicable},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.def.KindFor(tc.mode); got != tc.want {
				t.Errorf("KindFor(%q) = %q, want %q", tc.mode, got, tc.want)
			}
		})
	}
}
