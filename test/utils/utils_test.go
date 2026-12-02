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

package utils

import (
	"errors"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestRetryTriesAgainWithALongerWaitUntilItWorks(t *testing.T) {
	for name, c := range map[string]struct {
		failures int
		calls    int
		waits    []time.Duration
		fails    bool
	}{
		"at once":            {failures: 0, calls: 1},
		"after two failures": {failures: 2, calls: 3, waits: []time.Duration{time.Second, 2 * time.Second}},
		"never":              {failures: 5, calls: 3, waits: []time.Duration{time.Second, 2 * time.Second}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			var waits []time.Duration
			err := retry(3, time.Second, func(d time.Duration) { waits = append(waits, d) }, func() error {
				calls++
				if calls <= c.failures {
					return errors.New("unable to read URL")
				}
				return nil
			})
			if calls != c.calls || !slices.Equal(waits, c.waits) || (err != nil) != c.fails {
				t.Errorf("calls %d, waits %v, error %v; want %d, %v, an error: %t", calls, waits, err, c.calls, c.waits, c.fails)
			}
		})
	}
}

func TestShellQuoteGivesTheShellTheStringWhateverItHolds(t *testing.T) {
	for _, text := range []string{"plain", "two words", "it's", `a "quoted" word`, "$HOME and `date`", "line\nbreak", "a;b|c&d", "", "'"} {
		got, err := exec.Command("sh", "-c", "printf %s "+ShellQuote(text)).Output()
		if err != nil || string(got) != text {
			t.Errorf("the shell read %q from ShellQuote(%q), %v", got, text, err)
		}
	}
}
