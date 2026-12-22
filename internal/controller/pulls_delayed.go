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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// The messages of PullsDelayed (docs/adr/0091). The one of True is made of the two times, which change only when the
// operator writes another floor or the spec another interval, so that the status is not written at every poll.
const (
	delayedMessage      = "The sync agent pulls every %s and not every %s, to stay within the budget of polls for the Git host"
	withinBudgetMessage = "The sync agent pulls at spec.sync.interval: the budget of polls for the Git host does not slow it"
	floorUnsaidMessage  = "The sync agent reports no floor under its pull interval, as one of an earlier release does"
)

// pullsDelayedConditionOf is the PullsDelayed condition for a report of the current template. interval is the one of the
// spec, and the floor is the one that the agent says it holds its pulls to.
func pullsDelayedConditionOf(report *status.Report, interval time.Duration, generation int64) metav1.Condition {
	condition := metav1.Condition{Type: treebindv1alpha1.ConditionPullsDelayed, ObservedGeneration: generation}
	if report.PullFloorSeconds == nil {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionUnknown, treebindv1alpha1.ReasonSyncPending, floorUnsaidMessage
		return condition
	}
	if floored := flooredInterval(interval, report); floored > interval {
		condition.Status, condition.Reason = metav1.ConditionTrue, treebindv1alpha1.ReasonGitHostBudget
		condition.Message = fmt.Sprintf(delayedMessage, floored, interval)
		return condition
	}
	condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, treebindv1alpha1.ReasonWithinBudget, withinBudgetMessage
	return condition
}
