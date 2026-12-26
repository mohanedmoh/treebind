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

package git

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// A host can take a request and never answer it, as when a connection is lost on the way. The command ends then, and does not wait for the
// half hour that a fetch and a push have.
func TestAHostThatGoesSilentEndsAnHTTPSCommand(t *testing.T) {
	for name, tc := range map[string]struct {
		// at is the request that gets no answer.
		at   string
		args []string
	}{
		"the refs of a fetch": {"/info/refs", []string{subcommandFetch, flagQuiet}},
		"a fetch":             {"/git-upload-pack", []string{subcommandFetch, flagQuiet}},
		"a push":              {"/git-receive-pack", []string{cmdPush, flagQuiet}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newTokenFixture(t)
			over := make(chan struct{})
			t.Cleanup(func() { close(over) })
			f.server.redirectWith(func(req *http.Request) string {
				if strings.HasSuffix(req.URL.Path, tc.at) {
					<-over
				}
				return ""
			}, false)
			runner := f.runner(func(o *Options) { o.Timeout = time.Minute })
			quick := slices.Index(runner.settings, "http.lowSpeedTime=300")
			if quick < 0 {
				t.Fatalf("the settings have no time for a host that is silent: %q", runner.settings)
			}
			runner.settings[quick] = "http.lowSpeedTime=2"

			began := time.Now()
			err := f.run(runner, append(tc.args, "--", f.url(), "refs/heads/main:refs/heads/other")...)

			if took := time.Since(began); err == nil || took > 30*time.Second {
				t.Errorf("the command ended after %v with %v", took, err)
			}
			f.wantNoToken(tokenRight, runner)
		})
	}
}
