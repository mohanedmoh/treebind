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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// The page of the sidecar (docs/sidecar.md) says what the operator adds to a pod, what it calls, and what it reports. These
// tests hold the names, the numbers and the links on that page, and the tests that the threat model cites, to the code.

const sidecarPage = "sidecar.md"

func TestThePageOfTheSidecarNamesWhatTheCodeNames(t *testing.T) {
	page := readRepoFile(t, "docs", sidecarPage)
	resources := defaultAgentResources()

	for what, want := range map[string]string{
		"the label that asks for the agent":       sidecarLabel(),
		"the container of the agent":              sidecarContainerName,
		"the container that writes the passwd":    sidecarVolumePrefix + passwdContainerName,
		"the port of its status":                  fmt.Sprint(sidecarStatusPort),
		"the name of that port":                   sidecarPortName,
		"the annotation of a declined pod":        sidecarDeclinedAnnotation,
		"the prefix of its volumes":               sidecarVolumePrefix,
		"the port that the webhook serves":        "9443",
		"the default CPU request":                 resources.Requests.Cpu().String(),
		"the default memory request":              resources.Requests.Memory().String(),
		"the default ephemeral storage request":   resources.Requests.StorageEphemeral().String(),
		"the default memory limit":                resources.Limits.Memory().String(),
		treebindv1alpha1.ReasonNoAgentPod:         treebindv1alpha1.ReasonNoAgentPod,
		treebindv1alpha1.ReasonPodsWithoutSidecar: treebindv1alpha1.ReasonPodsWithoutSidecar,
		treebindv1alpha1.ReasonSyncPodNotReady:    treebindv1alpha1.ReasonSyncPodNotReady,
		treebindv1alpha1.ReasonNotSynced:          treebindv1alpha1.ReasonNotSynced,
		treebindv1alpha1.ReasonSyncPodReady:       treebindv1alpha1.ReasonSyncPodReady,
		treebindv1alpha1.ReasonAgentOutdated:      treebindv1alpha1.ReasonAgentOutdated,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("docs/%s does not say %s, %q", sidecarPage, what, want)
		}
	}
}

// The table of what Ready says has one row for each reason that the code gives a Treebind in this mode, with the status that the code
// gives it, and the row of a reason that the code does not give is a row that says nothing true.
func TestTheReadyTableOfThePageOfTheSidecarSaysWhatTheCodeSays(t *testing.T) {
	page := readRepoFile(t, "docs", sidecarPage)
	start := strings.Index(page, "## What you see")
	end := strings.Index(page, "## When a pod gets no agent")
	if start < 0 || end < start {
		t.Fatal("docs/sidecar.md has no section of what you see")
	}
	rows := map[string]string{}
	for _, match := range regexp.MustCompile("(?m)^\\| `(True|False)` \\| `([A-Za-z]+)` \\|").FindAllStringSubmatch(page[start:end], -1) {
		rows[match[2]] = match[1]
	}

	pod := corev1.Pod{}
	given := map[string]bool{}
	treebind := &treebindv1alpha1.Treebind{ObjectMeta: metav1.ObjectMeta{Name: appTeam, Generation: 1}}
	synced := func(status metav1.ConditionStatus, reason string) *metav1.Condition {
		return &metav1.Condition{Type: treebindv1alpha1.ConditionSynced, Status: status, Reason: reason, ObservedGeneration: 1}
	}
	for name, input := range map[string]struct {
		pods   sidecarPods
		synced *metav1.Condition
	}{
		"no pod that has the label":       {sidecarPods{}, nil},
		"a pod without the sidecar":       {sidecarPods{without: []string{"a"}, with: []string{"b"}, running: []corev1.Pod{pod}}, synced(metav1.ConditionTrue, "InSync")},
		"a sidecar that does not run":     {sidecarPods{with: []string{"a"}}, nil},
		"an agent that has not synced":    {sidecarPods{with: []string{"a"}, running: []corev1.Pod{pod}}, nil},
		"a sync that a person puts right": {sidecarPods{with: []string{"a"}, running: []corev1.Pod{pod}}, synced(metav1.ConditionFalse, treebindv1alpha1.ReasonAuthenticationFailed)},
		"an agent that has synced":        {sidecarPods{with: []string{"a"}, running: []corev1.Pod{pod}}, synced(metav1.ConditionTrue, "InSync")},
	} {
		got := sidecarReadyCondition(treebind, input.pods, input.synced)
		if want := string(got.Status); rows[got.Reason] != want {
			t.Errorf("for %s Ready is %s with %s, and the table of docs/%s says %q for that reason", name, got.Status, got.Reason, sidecarPage, rows[got.Reason])
		}
		given[got.Reason] = true
	}
	for reason := range rows {
		if !given[reason] {
			t.Errorf("the table of docs/%s has a row for %s, which the code does not give", sidecarPage, reason)
		}
	}
}

// The policy of the page lets the operator reach the port of the agent, on the pods that ask for it, from the pods that the
// operator's own manifests label.
func TestThePolicyOfThePageOfTheSidecarLetsTheOperatorReachTheAgent(t *testing.T) {
	page := readRepoFile(t, "docs", sidecarPage)
	block := regexp.MustCompile("(?s)```yaml\\n(apiVersion: networking.k8s.io/v1.*?)```").FindStringSubmatch(page)
	if block == nil {
		t.Fatal("docs/sidecar.md has no NetworkPolicy")
	}
	var policy networkingv1.NetworkPolicy
	if err := yaml.Unmarshal([]byte(block[1]), &policy); err != nil {
		t.Fatalf("the policy does not parse: %v", err)
	}

	selector := policy.Spec.PodSelector.MatchExpressions
	if len(selector) != 1 || selector[0].Key != sidecarLabel() || selector[0].Operator != "Exists" {
		t.Errorf("the policy is for %+v, want the pods that carry the label %s", policy.Spec.PodSelector, sidecarLabel())
	}
	if len(policy.Spec.Ingress) != 1 {
		t.Fatalf("the policy has %d ingress rules, want one", len(policy.Spec.Ingress))
	}
	rule := policy.Spec.Ingress[0]
	if len(rule.Ports) != 1 || rule.Ports[0].Port == nil || rule.Ports[0].Port.IntValue() != sidecarStatusPort {
		t.Errorf("the ingress opens %+v, want the port %d", rule.Ports, sidecarStatusPort)
	}
	if len(rule.From) != 1 {
		t.Fatalf("the policy has %d sources, want the operator only", len(rule.From))
	}
	from := rule.From[0]
	if from.PodSelector == nil || from.PodSelector.MatchLabels[controlPlane] != "controller-manager" ||
		from.NamespaceSelector == nil || from.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != releaseNamespace {
		t.Errorf("the policy lets in %+v, want the pods of the operator in %s", from, releaseNamespace)
	}
}

// The threat model cites a test for each row of the sidecar, and a test that is renamed leaves a row that holds nothing.
func TestTheTestsThatTheThreatsOfTheSidecarCiteExist(t *testing.T) {
	checkTheTestsThatTheThreatModelCites(t, "### A pod that asks for the agent, and the webhook (7)", "### A caller of the receiver (8)", 8)
}

// The same for the rows of the call after a pull.
func TestTheTestsThatTheThreatsOfTheCallAfterAPullCiteExist(t *testing.T) {
	checkTheTestsThatTheThreatModelCites(t, "### The call after a pull (1, 3 and 5)", "### A pod that asks for the agent, and the webhook (7)", 11)
}

// The same for the rows of the receiver of the webhook of the Git host.
func TestTheTestsThatTheThreatsOfTheReceiverCiteExist(t *testing.T) {
	checkTheTestsThatTheThreatModelCites(t, "### A caller of the receiver (8)", "### The supply chain (6)", 12)
}

// checkTheTestsThatTheThreatModelCites reads the section of the threat model from its heading to the next, and holds each test that a row
// names to be defined in the file that the row names after it, at least atLeast of them.
func checkTheTestsThatTheThreatModelCites(t *testing.T, from, to string, atLeast int) {
	t.Helper()
	model := readRepoFile(t, "docs", "threat-model.md")
	start := strings.Index(model, from)
	end := strings.Index(model, to)
	if start < 0 || end < start {
		t.Fatalf("the threat model has no section from %q to %q", from, to)
	}
	// A row names its tests and then the file that holds them, `TestA`, `TestB` (`path_test.go`), and each test has to be defined in the
	// file that follows it.
	var pending []string
	cited := 0
	for _, match := range regexp.MustCompile("`(Test[A-Za-z0-9]+)`|\\(`([^`]+_test\\.go)`\\)").FindAllStringSubmatch(model[start:end], -1) {
		if match[1] != "" {
			pending = append(pending, match[1])
			continue
		}
		data, err := os.ReadFile(filepath.Join("..", "..", match[2]))
		if err != nil {
			t.Errorf("the threat model cites the file %s, which is not there", match[2])
			continue
		}
		for _, name := range pending {
			cited++
			if !regexp.MustCompile(`(?m)^func ` + name + `\(`).Match(data) {
				t.Errorf("the threat model cites %s in %s, which does not define it", name, match[2])
			}
		}
		pending = nil
	}
	if len(pending) > 0 {
		t.Errorf("the threat model cites %v with no file after them", pending)
	}
	if cited < atLeast {
		t.Fatalf("the section cites %d tests, want at least %d", cited, atLeast)
	}
}

// headingSlugs are the anchors that GitHub makes for the headings of a page: lower case, the punctuation but dashes dropped,
// spaces made dashes.
func headingSlugs(page string) map[string]bool {
	slugs := map[string]bool{}
	drop := regexp.MustCompile("[^a-z0-9 _-]")
	fenced := false
	for line := range strings.SplitSeq(page, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if fenced || !strings.HasPrefix(line, "#") {
			continue
		}
		title := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "#")))
		slugs[strings.ReplaceAll(drop.ReplaceAllString(title, ""), " ", "-")] = true
	}
	return slugs
}

// The links of the new pages, and the links of the other pages to the sidecar page, name a file and a heading that are there.
func TestTheLinksOfTheSidecarPagesPointAtHeadingsThatExist(t *testing.T) {
	link := regexp.MustCompile(`\]\(([A-Za-z0-9_./-]+\.md)?(?:#([A-Za-z0-9_-]+))?\)`)
	// Every other page that links to the sidecar page is held to its headings.
	others, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	pages := make([]string, 0, len(others)+4)
	pages = append(pages,
		filepath.Join("docs", sidecarPage),
		filepath.Join("docs", "adr", "0084-the-agent-runs-in-the-pods-of-an-application-that-asks-for-it-with-a-label.md"),
		filepath.Join("docs", "adr", "0085-the-operator-makes-the-certificate-of-its-webhook-in-memory-and-may-update-one-configuration.md"),
	)
	for _, other := range append(others, filepath.Join("..", "..", "README.md")) {
		pages = append(pages, strings.TrimPrefix(other, filepath.Join("..", "..")+string(filepath.Separator)))
	}
	for _, page := range pages {
		data, err := os.ReadFile(filepath.Join("..", "..", page))
		if err != nil {
			t.Fatal(err)
		}
		own := strings.Contains(filepath.Base(page), "0084") || strings.Contains(filepath.Base(page), "0085") || filepath.Base(page) == sidecarPage
		for _, match := range link.FindAllStringSubmatch(string(data), -1) {
			target, anchor := match[1], match[2]
			if target == "" && anchor == "" {
				continue
			}
			if !own && !strings.HasSuffix(target, sidecarPage) {
				continue
			}
			resolved := filepath.Join("..", "..", page)
			if target != "" {
				resolved = filepath.Join("..", "..", filepath.Dir(page), target)
			}
			targetData, err := os.ReadFile(resolved)
			if err != nil {
				t.Errorf("%s links to %s, which is not there", page, target)
				continue
			}
			if anchor != "" && !headingSlugs(string(targetData))[anchor] {
				t.Errorf("%s links to %s#%s, which is no heading of it", page, target, anchor)
			}
		}
	}
}
