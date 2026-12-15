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

package controller

import (
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

const (
	leftOutUnsaidMessage = "The sync agent has not said which changed files it leaves out since it started"
	leftOutNoneMessage   = "No changed file is left out of the commits for a reason that the spec does not give"
	leftOutPullMessage   = "The Treebind only pulls, so it commits no file"
	// mostLeftOut bounds a count of the report and their sum, which no volume comes near: a number that wrapped around
	// would make a condition that the API refuses, and the whole status with it.
	mostLeftOut = 1_000_000_000
)

// leftOutReasons are the reasons of the report that the operator knows, those that a person has to act on first, each
// with the reason of the condition and with what a message says of a number of such files.
var leftOutReasons = []struct {
	reported, reason string
	says             func(count int) string
}{
	{status.LeftOutSecret, treebindv1alpha1.ReasonSecretFound, func(count int) string {
		if count == 1 {
			return "1 that holds what looks like a secret"
		}
		return fmt.Sprintf("%d that hold what looks like a secret", count)
	}},
	{status.LeftOutLarge, treebindv1alpha1.ReasonFileTooLarge, func(count int) string {
		if count == 1 {
			return "1 that is larger than the limit of spec.commit.largeFiles"
		}
		return fmt.Sprintf("%d that are larger than the limit of spec.commit.largeFiles", count)
	}},
	{status.LeftOutUnreadable, treebindv1alpha1.ReasonFileUnreadable, func(count int) string {
		return fmt.Sprintf("%d that the sync agent may not read", count)
	}},
	{status.LeftOutBlocked, treebindv1alpha1.ReasonFileBlocked, func(count int) string {
		return fmt.Sprintf("%d that took the name of a directory in which the repository holds a file that is not synced", count)
	}},
	{status.LeftOutDatabaseInUse, treebindv1alpha1.ReasonDatabaseInUse, func(count int) string {
		if count == 1 {
			return "1 SQLite database that has been in use for minutes"
		}
		return fmt.Sprintf("%d SQLite databases that have been in use for minutes", count)
	}},
}

// filesLeftOutConditionOf is the FilesLeftOut condition for a report of the current template. The message is made of
// fixed sentences and numbers: it names no file and holds nothing that the agent wrote, because everyone who can read the
// Treebind reads it (docs/adr/0037, docs/adr/0054).
func filesLeftOutConditionOf(
	report *status.Report, direction treebindv1alpha1.SyncDirection, generation int64,
) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionFilesLeftOut, ObservedGeneration: generation}
	set := func(value metav1.ConditionStatus, reason, message string) metav1.Condition {
		condition.Status, condition.Reason, condition.Message = value, reason, message
		return condition
	}
	if direction != treebindv1alpha1.SyncDirectionBidirectional {
		return set(metav1.ConditionFalse, treebindv1alpha1.ReasonNoFilesLeftOut, leftOutPullMessage)
	}
	if report.LeftOut == nil {
		return set(metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, leftOutUnsaidMessage)
	}

	counts := map[string]int{}
	total := 0
	for _, entry := range report.LeftOut {
		if count := min(entry.Count, mostLeftOut); count > 0 {
			counts[entry.Reason] = min(counts[entry.Reason]+count, mostLeftOut)
			total = min(total+count, mostLeftOut)
		}
	}
	if total == 0 {
		return set(metav1.ConditionFalse, treebindv1alpha1.ReasonNoFilesLeftOut, leftOutNoneMessage)
	}

	var reason string
	var parts []string
	others := total
	for _, known := range leftOutReasons {
		count := counts[known.reported]
		if count == 0 {
			continue
		}
		if reason == "" {
			reason = known.reason
		}
		others -= count
		parts = append(parts, known.says(count))
	}
	if others > 0 {
		if reason == "" {
			reason = treebindv1alpha1.ReasonOtherReason
		}
		parts = append(parts, fmt.Sprintf("%d for a reason that this release of the operator does not know", others))
	}
	files := "changed files are"
	if total == 1 {
		files = "changed file is"
	}
	return set(metav1.ConditionTrue, reason,
		fmt.Sprintf("%d %s not committed: %s. %s", total, files, strings.Join(parts, ", "), readMoreSentence))
}
