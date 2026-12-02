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

// Package report holds what the storage conformance suite (test/conformance) says of a run: the checks and what each
// ended as, the measures, the overall result of the issue template "Storage conformance report" and the status for the
// matrix of docs/storage-support.md, and the writers of report.json and report.md. It has no build tag and needs no
// cluster, so that `make test` holds its rules.
package report

import (
	"slices"
	"time"
)

// Kind says what a check decides for a run.
type Kind string

const (
	// Required checks decide the status for the matrix: a class is Supported only when all of them pass.
	Required Kind = "required"
	// Informational checks are recorded and decide nothing.
	Informational Kind = "informational"
	// NotApplicable is a check that the access mode of the run does not ask for, such as one that is for ReadWriteMany
	// only on a ReadWriteOnce run. It is not required of that run, and it is not a check that was skipped.
	NotApplicable Kind = "not applicable"
)

// Result is how a check ended.
type Result string

const (
	// Pass means the check ran and what it looks for held.
	Pass Result = "Pass"
	// Fail means the check ran and what it looks for did not hold, or it did not end in time. Its reason says which.
	Fail Result = "Fail"
	// Skipped means the check did not run, and its reason says why.
	Skipped Result = "Skipped"
)

// Definition is a check as the suite defines it, whatever the run.
type Definition struct {
	// Name is the stable name of the check, a group and a name with a slash between them, such as volume/claim-binds. A report
	// is compared with another by it, so it is never reused for another thing.
	Name string
	// Kind is what the check decides for the access modes it applies to.
	Kind Kind
	// Modes are the access modes that the check applies to, such as ReadWriteMany. A run with another mode does not ask for the
	// check, so it is NotApplicable to that run. It is empty for a check that every mode asks for.
	Modes []string
	// Needs are the names of the checks that have to pass before this one can run: when one did not, this one is skipped and says
	// so, and does not fail a second time for the same cause. Each comes before this one in the list of definitions.
	Needs []string
	// Timeout is how long the check has, all of its waits together and the steps between them. A check that has not ended by then
	// failed, and says that it timed out. Its waits have limits of their own, which end first and say what they waited for.
	Timeout time.Duration
	// Proves is what the check shows, in a sentence that docs/conformance.md and the output can quote.
	Proves string
}

// KindFor is the kind of the check for a run with the access mode: NotApplicable when the check is for other modes only.
func (d Definition) KindFor(mode string) Kind {
	if len(d.Modes) > 0 && !slices.Contains(d.Modes, mode) {
		return NotApplicable
	}
	return d.Kind
}

// Check is a check as a run ended it.
type Check struct {
	Name string
	Kind Kind
	// Result is how the check ended.
	Result Result
	// Reason says why in words. It is empty for a check that passed, and never for one that did not.
	Reason string
	// Refusal is the reason that the sync agent gave for refusing the volume, such as NoExclusiveCreate, when the check failed
	// because it did. The status of a run with a refusal is Failed, and the checks that need the volume are skipped as
	// "the volume was refused".
	Refusal  string
	Duration time.Duration
}

// Measure is something the run took that decides nothing: a fact about the class or the volume, or a time.
type Measure struct {
	// Name is stable, a group and a name with a dot between them, such as class.binding-mode.
	Name  string
	Value string
}

// Status is the status for the matrix of docs/storage-support.md that a run gives. Only an accepted report changes a row.
type Status string

const (
	// Supported means every required check passed.
	Supported Status = "Supported"
	// Partial means some required checks passed and others failed or were skipped, and it names them.
	Partial Status = "Partial"
	// Failed means the volume was refused, or no required check passed and one failed.
	Failed Status = "Failed"
	// NotTested means there is no valid result: the run did not run to the end, or no required check ran.
	NotTested Status = "Not tested"
)

// Verdict is a status with the reason for it in words, which names the checks that decided it.
type Verdict struct {
	Status Status
	Reason string
}

// Overall is the overall result as the issue template "Storage conformance report" words it.
type Overall string

const (
	// AllPassed means the run ended and every check that applies to it passed.
	AllPassed Overall = "All checks passed"
	// SomeFailed means the run ended and a check that applies to it did not pass, whether it failed or was skipped. The status for
	// the matrix says which, and which of them were required.
	SomeFailed Overall = "Some checks failed"
	// DidNotRun means the run did not end: the cluster was not as the suite needs it, a step of the setup failed, or the run was
	// interrupted.
	DidNotRun Overall = "The suite did not run to the end"
)

// Report is what one run says of a class and an access mode.
type Report struct {
	// Version is the version of Treebind that the run found: the tag or the digest of the operator image.
	Version string
	// OperatorImage and AgentImage are the images that the operator and the sync pods run, as the Deployment of the operator names
	// them.
	OperatorImage, AgentImage string
	// Class and Provisioner are the storage class, and the provisioner that its StorageClass names.
	Class, Provisioner string
	// AccessMode is the access mode of the claim that the run made.
	AccessMode        string
	KubernetesVersion string
	Nodes             int
	Date              time.Time
	// Namespace is the namespace that the run made. It holds no secret.
	Namespace string
	// Duration is how long the run took.
	Duration time.Duration
	// Scope says which groups of the suite this version of it has, in a line. A report carries it, so that a report that is accepted
	// into the matrix says what it was measured against, and a status of Supported is read for those groups.
	Scope    string
	Checks   []Check
	Measures []Measure
	// Problem is why the run did not run to the end, in words, and is empty when it did.
	Problem string
	// Left names what the run made and did not remove, each with what to do about it. A run that ended well leaves nothing, except
	// the volume of a class whose reclaim policy is Retain, and what KEEP=1 asked to keep.
	Left []string
	// Hide are words that the writers replace, in every text of the report, with a placeholder: the names of the nodes and of the
	// remote, which a report that is posted in public does not carry. They are not part of the report.
	Hide []string
}

// Completed says that the run ran to the end.
func (r Report) Completed() bool { return r.Problem == "" }

// Verdict is the status for the matrix that the run gives, by the rules of Assess.
func (r Report) Verdict() Verdict { return Assess(r.Checks, r.Completed()) }

// Overall is the overall result of the run: DidNotRun when it did not run to the end, AllPassed when every check that applies
// to it passed, and SomeFailed otherwise. A run with no check that applies to it did not run to the end either: nothing passed.
func (r Report) Overall() Overall {
	if !r.Completed() {
		return DidNotRun
	}
	applicable := 0
	for _, check := range r.Checks {
		if check.Kind == NotApplicable {
			continue
		}
		applicable++
		if check.Result != Pass {
			return SomeFailed
		}
	}
	if applicable == 0 {
		return DidNotRun
	}
	return AllPassed
}
