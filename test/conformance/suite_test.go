//go:build conformance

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

// Package conformance is the storage conformance suite: it runs the sync guarantees of Treebind against one storage class and one
// access mode in the cluster of the current kubeconfig, and says in a report what held (docs/conformance.md, `make conformance`).
// It builds no image and makes no cluster: the operator has to be installed. It uses only what every conformant cluster has, no
// privileged pod and no access to a node, and removes everything that it made, also after a check that failed and after an
// interrupt.
//
// A check that fails is a result and not an error of the suite: the check ends, the report says how, and the run goes on. A Ginkgo
// spec fails only when the suite itself cannot go on, and then the run did not run to the end.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"

	"github.com/mohanedmoh/treebind/test/conformance/checks"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// TestConformance runs the suite. The report is written by ReportAfterSuite, and here as well for a run that ended in a way that
// Ginkgo does not report on, so that there is a report whenever the process lives to write one.
func TestConformance(t *testing.T) {
	defer writeReport()
	RunSpecs(t, "Treebind storage conformance")
}

var _ = BeforeSuite(func(ctx SpecContext) {
	if err := setup(ctx); err != nil {
		run.stop(err.Error())
		Fail(err.Error())
	}
}, NodeTimeout(20*time.Minute))

// The cleanup is the AfterSuite, which Ginkgo runs after a BeforeSuite that failed and after an interrupt as well. A second
// interrupt ends it, and what a run leaves then is found by the label of its namespaces.
var _ = AfterSuite(func(SpecContext) { cleanup() }, NodeTimeout(15*time.Minute))

var _ = ReportAfterSuite("the report of the run", func(suite types.Report) {
	// Ginkgo knows of the runs that were interrupted or aborted, and of a spec that panicked or timed out, which no check recorded.
	for _, spec := range suite.SpecReports {
		switch spec.State {
		case types.SpecStateInterrupted, types.SpecStateAborted:
			run.stop("the run was interrupted")
		case types.SpecStatePanicked, types.SpecStateTimedout:
			run.stop(fmt.Sprintf("%s ended in an error of the suite: %s", specName(spec), spec.Failure.Message))
		}
	}
	if suite.SuiteConfig.DryRun {
		return
	}
	writeReport()
	if problem := run.snapshot().Problem; problem != "" && suite.SuiteSucceeded {
		// A report that says the run did not run to the end is a run that did not, and its exit status says so.
		Fail("the suite did not run to the end: " + problem)
	}
})

func specName(spec types.SpecReport) string {
	if spec.LeafNodeText != "" {
		return spec.LeafNodeText
	}
	return spec.LeafNodeType.String()
}

var writeOnce sync.Once

// writeReport writes report.json and report.md and prints the report, once. A report that cannot be written does not end the run.
func writeReport() {
	writeOnce.Do(func() {
		snapshot := run.snapshot()
		if err := report.WriteText(os.Stdout, snapshot); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "the report could not be printed: %v\n", err)
		}
		if err := report.WriteFiles(run.config.ReportDir, snapshot); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "the report could not be written to %s: %v\n", run.config.ReportDir, err)
			return
		}
		_, _ = fmt.Fprintf(os.Stdout, "\nThe report is in %s: %s and %s. %s is the block for the issue template "+
			"\"Storage conformance report\".\n", run.config.ReportDir, report.JSONFile, report.MarkdownFile, report.MarkdownFile)
	})
}

// The checks, in the order they run in. A check that cannot run is skipped, and says why; one that fails ends, and the next goes on.
var _ = Describe("storage conformance", Ordered, func() {
	check(checks.ClaimBinds, claimBinds)
	check(checks.PodMountsClaim, podMountsClaim)
	check(checks.ClassFacts, classFacts)
	check(checks.VolumeReady, volumeReady)
	check(checks.AgentProbe, agentProbe)
	check(checks.FirstPull, firstPull)
	check(checks.ApplicationWrite, applicationWrite)
	check(checks.GitPush, gitPush)
	check(checks.BothSidesChanged, bothSidesChanged)
	check(checks.DeleteKeepsData, deleteKeepsData)
	check(checks.SyncPodDeleted, syncPodDeletedInABurst)
	check(checks.RolloutOneWriter, rolloutInABurst)
	check(checks.SecondAgentWaits, secondAgentWaits)
	check(checks.ClientsMountTheClaim, clientsMountTheClaim)
	check(checks.ExclusiveCreate, exclusiveCreate)
	check(checks.RenameIsWhole, renameIsWhole)
	check(checks.ListingDelay, listingDelay)
	check(checks.FileEvents, fileEvents)
})

// check registers the spec of a check. The spec asks the recorder whether the check may run; if it may not, the check is skipped and
// says why. Otherwise it runs with its timeout, and ends as Pass, as Fail with the reason when it returns a checkFailure, or as Skipped
// with the reason when it returns a report.Skip. Any other error is the suite's own, and the run did not run to the end: the check is
// recorded as skipped with that cause, and the spec fails, which skips the checks after it.
func check(name string, body func(context.Context) error) {
	definition := findDefinition(name)
	registered = append(registered, name)
	It(name, func(specCtx SpecContext) {
		ended := report.Check{Name: name}
		if blocker := run.recorder.Blocker(name); blocker != "" {
			ended.Result, ended.Reason = report.Skipped, blocker
			recordCheck(ended)
			return
		}

		started := time.Now()
		ctx, cancel := context.WithTimeout(specCtx, scaled(definition.Timeout))
		defer cancel()
		err := body(ctx)
		// The context of the run is read after the check has returned: it is what says that the end of the check was an interrupt.
		err = timedOut(definition.Timeout, specCtx.Err() != nil, err)
		ended.Duration = time.Since(started)

		var failure *checkFailure
		skip, skipped := report.SkipReason(err)
		switch {
		case err == nil:
			ended.Result = report.Pass
		case skipped:
			ended.Result, ended.Reason = report.Skipped, skip
		case errors.As(err, &failure):
			ended.Result, ended.Reason, ended.Refusal = report.Fail, failure.reason, failure.refusal
		case errors.Is(err, errInterrupted):
			ended.Result, ended.Reason = report.Skipped, "the run was interrupted during this check"
			recordCheck(ended)
			run.stop(errInterrupted.Error())
			Fail(errInterrupted.Error())
			return
		default:
			ended.Result, ended.Reason = report.Skipped, "the suite could not run the check: "+err.Error()
			recordCheck(ended)
			run.stop(fmt.Sprintf("%s could not be run: %v", name, err))
			Fail(fmt.Sprintf("%s could not be run: %v", name, err))
			return
		}
		recordCheck(ended)
	})
}

// registered are the checks that have a spec, which setup holds to the definitions: a check that is defined and has no spec would
// never run, and a report that says so is worse than a suite that does not start.
var registered []string

// recordCheck gives the recorder how a check ended, and says it in the log of the spec.
func recordCheck(ended report.Check) {
	if err := run.recorder.Record(ended); err != nil {
		run.stop(err.Error())
		Fail("the suite recorded a result that it cannot: " + err.Error())
	}
	GinkgoWriter.Printf("check %s: %s %s\n", ended.Name, ended.Result, ended.Reason)
	progress("%-4s %s (%.1fs) %s", strings.ToUpper(string(ended.Result))[:4], ended.Name, ended.Duration.Seconds(), ended.Reason)
}

func findDefinition(name string) report.Definition {
	for _, definition := range checks.Definitions() {
		if definition.Name == name {
			return definition
		}
	}
	panic(fmt.Sprintf("the check %s is not one of checks.Definitions", name))
}
