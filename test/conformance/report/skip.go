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
	"errors"
	"strings"
)

// skipError is the error of a check that found, once it ran, that it cannot be done on this cluster.
type skipError struct{ reason string }

func (s *skipError) Error() string { return s.reason }

// Skip is what a check returns when it finds, once it runs, that it cannot be done on this cluster, such as a check that needs two
// nodes on a cluster of one. The check is recorded as Skipped with the reason, which says why in words: it is not a failure of the
// class, and not a problem of the run, which goes on. A required check that is skipped keeps the status from Supported (Assess),
// and the checks that need it are skipped with the same reason (Blocker).
func Skip(reason string) error { return &skipError{reason: reason} }

// SkipReason says whether the error that a check ended with, or one that it wraps, is a Skip, and its reason. A Skip without a reason
// is not one, so that a check cannot end as Skipped without saying why: the suite reads it as an error of its own.
func SkipReason(err error) (string, bool) {
	var skip *skipError
	if !errors.As(err, &skip) || strings.TrimSpace(skip.reason) == "" {
		return "", false
	}
	return skip.reason, true
}
