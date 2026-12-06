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
	"os"
	"path/filepath"
	"strings"
	"testing"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// The message of a resolved conflict is what a person reads to learn where the version that lost is, so the page that it sends
// the reader to has to be there, and the example that shows the message has to show what the code writes. The example is also run
// on a cluster by hack/test-quickstart.sh, which takes minutes and a kind cluster; this holds the same page to the code with none.

const dashboardsExample = "examples/dashboards-edited-in-the-application.md"

func docsPage(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAResolvedConflictSendsTheReaderToAPageThatIsThere(t *testing.T) {
	for _, policy := range []treebindv1alpha1.ConflictPolicy{
		treebindv1alpha1.ConflictPolicyFollowRemote, treebindv1alpha1.ConflictPolicyFollowLocal,
	} {
		message := conflictResolvedMessage(policy)
		if !strings.Contains(message, "docs/"+recoveryPage) {
			t.Errorf("the message for %s, %q, does not name docs/%s", policy, message, recoveryPage)
		}
		if len(message) > 1024 {
			t.Errorf("the message for %s is %d bytes, which is more than a condition's message should be", policy, len(message))
		}
	}
	// The message sends the reader to the page as a whole, and the pages that explain the message link to this section, which is
	// where the page says where each policy leaves the version that lost.
	if page := docsPage(t, recoveryPage); !strings.Contains(page, "### Where each policy leaves your version\n") {
		t.Errorf("docs/%s has no section on where each policy leaves your version", recoveryPage)
	}
}

func TestTheExampleShowsTheMessageOfAConflictThatFollowLocalResolved(t *testing.T) {
	page := docsPage(t, dashboardsExample)
	if !strings.Contains(page, "    conflictPolicy: followLocal\n") {
		t.Fatalf("docs/%s does not set followLocal, which its message is for", dashboardsExample)
	}
	_, rest, found := strings.Cut(page, "<!-- output: the-conflict-condition -->\n```\n")
	if !found {
		t.Fatalf("docs/%s has no output marked the-conflict-condition", dashboardsExample)
	}
	block, _, _ := strings.Cut(rest, "\n```")

	want := "    Message:               " + conflictResolvedMessage(treebindv1alpha1.ConflictPolicyFollowLocal) + "\n"
	if !strings.Contains(block+"\n", want) {
		t.Errorf("the example shows\n%s\nwant it to show the line\n%s", block, want)
	}
}
