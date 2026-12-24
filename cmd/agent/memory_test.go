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

package main

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// Git runs in the container of the agent, and what the agent holds is what Git does not get.
func TestTheAgentKeepsItsOwnMemoryToAQuarterOfWhatItsContainerMayUse(t *testing.T) {
	before := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(before) })
	mounted := cgroupDir
	t.Cleanup(func() { cgroupDir = mounted })
	for _, tc := range []struct {
		limit string
		want  int64
	}{{"134217728\n", 32 << 20}, {"1073741824\n", 256 << 20}, {"max\n", math.MaxInt64}, {"", math.MaxInt64}} {
		dir := t.TempDir()
		if tc.limit != "" {
			if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(tc.limit), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		debug.SetMemoryLimit(math.MaxInt64)
		cgroupDir = dir

		// It has no configuration, and ends once it has said so.
		if code := run(context.Background(), func(string) string { return "" }, io.Discard); code != exitConfig {
			t.Fatalf("the agent ended with %d, want %d", code, exitConfig)
		}

		if got := debug.SetMemoryLimit(-1); got != tc.want {
			t.Errorf("in a container with the limit %q the agent keeps to %d bytes, want %d", tc.limit, got, tc.want)
		}
	}
}
