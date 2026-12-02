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

package conformance

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/utils"
)

// pollEvery is how often a wait looks again. A look is one kubectl, which takes a fraction of a second.
const pollEvery = time.Second

// checkFailure is how a check fails: what it looked for did not hold, or did not come in time. Its reason is what the report says,
// in words, and refusal is the reason that the sync agent gave when it refused the volume. Any other error that a check returns
// is the suite's own: the cluster did not answer, the remote is broken, the run was interrupted, and the run did not run to the
// end. A class is never failed for what the suite could not do.
type checkFailure struct {
	reason, refusal string
}

func (f *checkFailure) Error() string { return f.reason }

// fail is a failure of the check, with the reason in words.
func fail(format string, args ...any) error {
	return &checkFailure{reason: fmt.Sprintf(format, args...)}
}

// kubectl runs kubectl with the arguments, ended by the context, and returns what it printed. An error says what failed and
// what kubectl said, to a line: a person reads it to learn why a step of the run did not work.
func kubectl(ctx context.Context, args ...string) (string, error) {
	return kubectlStdin(ctx, "", args...)
}

// kubectlStdin is kubectl with a text on its standard input.
func kubectlStdin(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	// A kubectl that the end of the context killed can leave a child that holds its pipes, and the wait for them has no end.
	cmd.WaitDelay = 5 * time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	output, err := utils.Run(cmd)
	if err != nil {
		if ctx.Err() != nil {
			return output, ctx.Err()
		}
		return output, fmt.Errorf("kubectl %s failed: %s", strings.Join(args[:min(len(args), 4)], " "), oneLine(output, err))
	}
	return output, nil
}

// oneLine is what a failed command said, cut to what fits in a line of a report: kubectl says it in the last lines.
func oneLine(output string, err error) string {
	lines := utils.GetNonEmptyLines(strings.TrimSpace(output))
	if len(lines) == 0 {
		return err.Error()
	}
	text := strings.Join(lines[max(0, len(lines)-3):], " ")
	if len(text) > 300 {
		text = text[:300] + "..."
	}
	return text
}

// get reads a field of an object with a jsonpath, and returns it without the white space around it. An object that is not there is
// an error for the caller to tell from one that has no such field, which is an empty string.
func get(ctx context.Context, namespace, resource, jsonpath string) (string, error) {
	args := []string{"get", resource, "-o", "jsonpath=" + jsonpath}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	output, err := kubectl(ctx, args...)
	return strings.TrimSpace(output), err
}

// answerWithin is how long kubectlUntilItAnswers tries.
const answerWithin = 30 * time.Second

// kubectlUntilItAnswers runs kubectl until it succeeds, for up to answerWithin: a look that fails once is the cluster being slow or the
// network dropping a stream, and not an answer about the class. A look that still fails at the end is a failure of the check that
// needed it, which says what it saw last.
func kubectlUntilItAnswers(ctx context.Context, what string, args ...string) (string, error) {
	var output string
	err := waitFor(ctx, what, answerWithin, func(ctx context.Context) (bool, string, error) {
		answer, err := kubectl(ctx, args...)
		if err != nil {
			return false, err.Error(), nil
		}
		output = answer
		return true, "", nil
	})
	return output, err
}

// notFound says that an error is kubectl's answer for an object that is not there.
func notFound(err error) bool { return err != nil && strings.Contains(err.Error(), "NotFound") }

// scaled is a wait as the person who runs the suite wants it: TIMEOUT_SCALE times what the check says.
func scaled(d time.Duration) time.Duration {
	return time.Duration(float64(d) * run.config.TimeoutScale)
}

// waitFor calls step every second until it says it is done, or the limit (as scaled) has passed, which is a failure of the check
// that says what it waited for and what it saw last. A step returns what it sees in words, whether it is done, and an error only for
// what the suite cannot go on after: a step that kubectl fails is a look that tells nothing and is tried again, so it says it.
func waitFor(ctx context.Context, what string, limit time.Duration, step func(context.Context) (done bool, seen string, err error)) error {
	limit = scaled(limit)
	deadline := time.Now().Add(limit)
	seen := "nothing yet"
	for {
		done, now, err := step(ctx)
		if err != nil {
			return err
		}
		if now != "" {
			seen = now
		}
		if done {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fail("timed out after %s waiting for %s; last seen: %s", limit.Round(time.Second), what, seen)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// errInterrupted says that the run was interrupted, which is the end of every check that is running and of the run.
var errInterrupted = errors.New("the run was interrupted")

// timedOut turns the end of the context of a check into what it is: the check ran out of time, which fails it, or the run was
// interrupted, which is not the class's doing. Any other error is returned as it is. interrupted is read by the caller after
// the check has returned.
func timedOut(limit time.Duration, interrupted bool, err error) error {
	switch facts.EndOf(err, interrupted) {
	case facts.RunInterrupted:
		return errInterrupted
	case facts.CheckTimedOut:
		return fail("timed out after %s: the check did not end in time", scaled(limit).Round(time.Second))
	}
	return err
}
