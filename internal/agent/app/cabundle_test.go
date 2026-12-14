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

package app

import "testing"

func TestEveryRunnerOfTheAgentTrustsTheAuthoritiesItWasGiven(t *testing.T) {
	a := &agent{}
	withRepository(cloned)(&a.Options)
	a.Config.MountPath = claimOfTheTests
	a.Config.CABundleFile = "/etc/treebind/ca/ca.crt"

	options, err := a.checkoutOptions()

	if err != nil {
		t.Fatal(err)
	}
	if options.Git.CABundle != a.Config.CABundleFile {
		t.Errorf("the Runners are given the authorities %q, want %q", options.Git.CABundle, a.Config.CABundleFile)
	}
}
