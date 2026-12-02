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

// The words that the tests of the package repeat.
const (
	modeRWO = "ReadWriteOnce"
	modeRWX = "ReadWriteMany"

	nameClaim      = "volume/claim"
	nameReady      = "volume/ready"
	nameWrite      = "done/write"
	nameFacts      = "volume/facts"
	nameRename     = "across/rename"
	nameRWX        = "a/rwx"
	nameAB         = "a/b"
	nameXY         = "x/y"
	nameInfo       = "a/info"
	nameClaimBinds = "volume/claim-binds"
	nameTwo        = "a/two"
	testNamespace  = "treebind-conformance-ab12c"
	testNode       = "worker-1"
	testMinikube   = "minikube"
	testWorker     = "worker"

	reasonNotBound = "not bound"
	claimFailed    = "volume/claim failed"
	refusalRename  = "NoAtomicRename"
	reasonRWXOnly  = "the check is for ReadWriteMany only"
	wantNoReason   = "without a reason"

	allOneRequired = "all 1 required checks passed"
	// verdictDidNotRun is the reason of the status of a run that did not run to the end, and wordsDidNotRun the overall result of
	// it, as the dropdown of the issue template words it.
	verdictDidNotRun = "the suite did not run to the end"
	wordsDidNotRun   = "The suite did not run to the end"
)
