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
	"fmt"
	"strings"
)

// Assess is the status for the matrix of docs/storage-support.md that the checks of a run give, with the reason for it. It is
// the one place that decides, and it only reads what the checks say; only the required checks count, and a check that is not
// applicable to the run, or is informational, decides nothing.
//
// The rules, the first that holds:
//
//  1. A run that did not run to the end is Not tested: whatever its checks say, it is not a valid result.
//  2. A required check that failed because the sync agent refused the volume makes the status Failed: the class cannot hold a
//     checkout, and nothing else of the run says otherwise.
//  3. With no required check that passed or failed there is nothing to judge, and the status is Not tested. A required check that
//     was skipped is not a pass, so a run in which all of them were skipped cannot be Supported by an empty set of failures.
//  4. A required check that failed, and none passed, makes it Failed. When some passed and some failed it is Partial and names
//     the failed ones, and the skipped ones as well.
//  5. A required check that was skipped, with none failed, makes it Partial and names it: never Supported.
//  6. Otherwise every required check passed, and it is Supported.
func Assess(checks []Check, completed bool) Verdict {
	if !completed {
		return Verdict{NotTested, "the suite did not run to the end"}
	}
	var passed, failed, skipped []string
	for _, check := range checks {
		if check.Kind != Required {
			continue
		}
		switch check.Result {
		case Pass:
			passed = append(passed, check.Name)
		case Fail:
			failed = append(failed, check.Name)
			if check.Refusal != "" {
				return Verdict{Failed, "the volume was refused: " + check.Refusal}
			}
		case Skipped:
			skipped = append(skipped, check.Name)
		default:
			// A check with no result did not run, and a status cannot be given for a run that left one out.
			return Verdict{NotTested, fmt.Sprintf("the check %s has no result", check.Name)}
		}
	}
	switch {
	case len(passed)+len(failed) == 0:
		return Verdict{NotTested, noRequiredCheckRan(skipped)}
	case len(failed) > 0 && len(passed) == 0:
		return Verdict{Failed, "no required check passed; failed: " + strings.Join(failed, ", ") + skippedClause(skipped)}
	case len(failed) > 0:
		return Verdict{Partial, "failed: " + strings.Join(failed, ", ") + skippedClause(skipped)}
	case len(skipped) > 0:
		return Verdict{Partial, "skipped: " + strings.Join(skipped, ", ")}
	}
	return Verdict{Supported, fmt.Sprintf("all %d required checks passed", len(passed))}
}

// skippedClause is the end of a reason that names the required checks that were skipped as well, or nothing when none was.
func skippedClause(skipped []string) string {
	if len(skipped) == 0 {
		return ""
	}
	return "; skipped: " + strings.Join(skipped, ", ")
}

// noRequiredCheckRan is the reason of a run in which no required check passed or failed.
func noRequiredCheckRan(skipped []string) string {
	if len(skipped) == 0 {
		return "the run has no required check"
	}
	return "no required check ran; skipped: " + strings.Join(skipped, ", ")
}
