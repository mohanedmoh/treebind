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
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

// testVersion is the Kubernetes version of the reports of the tests.
const testVersion = "v1.37.0"

var date = time.Date(2026, 12, 2, 16, 30, 0, 0, time.UTC)

// testScope is what the reports of the tests say that the suite has.
const testScope = "groups 1 and 2 of 4; the others are not in this version"

// supported is the report of a run that ended well.
func supported() Report {
	return Report{
		Version: "v0.0.1-alpha.6", OperatorImage: "ghcr.io/example/treebind-operator:v0.0.1-alpha.6",
		AgentImage: "ghcr.io/example/treebind-agent@sha256:" + strings.Repeat("a", 64), Class: "standard", Provisioner: "rancher.io/local-path",
		AccessMode: modeRWO, KubernetesVersion: testVersion, Nodes: 1, Date: date, Namespace: testNamespace,
		Duration: 3*time.Minute + 20*time.Second, Scope: testScope,
		Checks: []Check{
			{Name: nameClaimBinds, Kind: Required, Result: Pass, Duration: 3200 * time.Millisecond},
			{Name: "volume/class-facts", Kind: Informational, Result: Pass, Duration: 100 * time.Millisecond},
			{Name: nameRename, Kind: NotApplicable, Result: Skipped, Reason: reasonRWXOnly},
		},
		Measures: []Measure{{Name: "class.binding-mode", Value: "WaitForFirstConsumer"}, {Name: "sync.write-to-commit", Value: "2.4s"}},
	}
}

// refusedRun is the report of a run that was refused by the volume.
func refusedRun() Report {
	r := supported()
	r.Checks = []Check{
		{Name: nameClaimBinds, Kind: Required, Result: Pass, Duration: 3200 * time.Millisecond},
		{
			Name: "volume/volume-ready", Kind: Required, Result: Fail, Refusal: "NoExclusiveCreate",
			Reason: "the sync agent refused the volume: NoExclusiveCreate",
		},
		{Name: "done/first-pull", Kind: Required, Result: Skipped, Reason: VolumeRefused},
	}
	return r
}

func TestWriteJSONHasWhatTheIssueAsksForAndTheResultsOfTheRules(t *testing.T) {
	var out bytes.Buffer
	if err := WriteJSON(&out, refusedRun()); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("report.json is not JSON: %v\n%s", err, out.String())
	}
	for key, want := range map[string]any{
		"schemaVersion": 1.0, "treebindVersion": "v0.0.1-alpha.6", "storageClass": "standard", "provisioner": "rancher.io/local-path",
		"accessMode": modeRWO, "kubernetesVersion": "v1.37.0", "nodes": 1.0, "date": "2026-12-02T16:30:00Z",
		"namespace": testNamespace, "durationSeconds": 200.0, "overall": "Some checks failed", "status": "Failed", "scope": testScope,
		"statusReason":  "the volume was refused: NoExclusiveCreate",
		"operatorImage": "ghcr.io/example/treebind-operator:v0.0.1-alpha.6",
		"agentImage":    "ghcr.io/example/treebind-agent@sha256:" + strings.Repeat("a", 64),
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if _, ok := got["problem"]; ok {
		t.Error("a run that ended has a problem")
	}
	checks, _ := got["checks"].([]any)
	if len(checks) != 3 {
		t.Fatalf("checks %v, want 3", got["checks"])
	}
	if first, _ := checks[0].(map[string]any); first["durationSeconds"] != 3.2 {
		t.Errorf("checks[0].durationSeconds = %v, want 3.2", first["durationSeconds"])
	}
	second, _ := checks[1].(map[string]any)
	for key, want := range map[string]any{
		"name": "volume/volume-ready", "kind": "required", "result": "Fail", "refusal": "NoExclusiveCreate",
		"reason": "the sync agent refused the volume: NoExclusiveCreate", "durationSeconds": 0.0,
	} {
		if second[key] != want {
			t.Errorf("checks[1].%s = %v, want %v", key, second[key], want)
		}
	}
	if measures, _ := got["measures"].([]any); measures == nil {
		t.Error("measures is null, and a reader that loops over it fails")
	}
	if left, _ := got["left"].([]any); left == nil {
		t.Error("left is null, and a reader that loops over it fails")
	}
}

func TestWriteJSONOfARunThatDidNotRunToTheEndSaysSoAndIsNotTested(t *testing.T) {
	r := supported()
	r.Problem = "the storage class nope is not in the cluster"
	r.Left = []string{"the namespace x is still there"}
	var out bytes.Buffer
	if err := WriteJSON(&out, r); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"overall": wordsDidNotRun, "status": "Not tested", "problem": r.Problem,
		"statusReason": verdictDidNotRun,
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if left, _ := got["left"].([]any); len(left) != 1 || left[0] != r.Left[0] {
		t.Errorf("left = %v", got["left"])
	}
}

func TestWriteTextShowsEveryCheckWithItsKindResultAndReason(t *testing.T) {
	var out bytes.Buffer
	if err := WriteText(&out, refusedRun()); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Treebind version:   v0.0.1-alpha.6",
		"Storage class:      standard (rancher.io/local-path)",
		"Access mode:        ReadWriteOnce",
		"Kubernetes:         v1.37.0, 1 node(s)",
		"Date:               2026-12-02T16:30:00Z",
		"Namespace of run:   treebind-conformance-ab12c",
		"Suite covers:       " + testScope,
		"Measures (recorded, they decide nothing)",
		"class.binding-mode",
		"WaitForFirstConsumer",
		"Overall result:        Some checks failed",
		"Status for the matrix: Failed (the volume was refused: NoExclusiveCreate)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the output has no %q:\n%s", want, text)
		}
	}
	for pattern, why := range map[string]string{
		`(?m)^  PASS  required       volume/claim-binds +3\.2s$`:                           "a check that passed",
		`(?m)^  FAIL  required       volume/volume-ready +0\.0s\n +the sync agent refused`: "a check that failed, with its reason",
		`(?m)^  SKIP  required       done/first-pull +0\.0s\n +the volume was refused$`:    "a check that was skipped, with its reason",
	} {
		if !regexp.MustCompile(pattern).MatchString(text) {
			t.Errorf("the output has no line for %s (%s):\n%s", why, pattern, text)
		}
	}
	if strings.Contains(text, "did not run to the end") {
		t.Errorf("a run that ended says it did not:\n%s", text)
	}
}

func TestWriteTextOfARunThatDidNotRunToTheEndSaysWhyAndWhatWasLeft(t *testing.T) {
	r := supported()
	r.Problem = "the operator is not available"
	r.Left = []string{"the volume pvc-1 was kept (the class keeps it)"}
	var out bytes.Buffer
	if err := WriteText(&out, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"The run did not run to the end: the operator is not available",
		"Overall result:        The suite did not run to the end",
		"Status for the matrix: Not tested (the suite did not run to the end)",
		"Left behind\n  the volume pvc-1 was kept (the class keeps it)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, out.String())
		}
	}
}

func TestWritersShowWhatTheRunDidNotReadAsNotRead(t *testing.T) {
	r := Report{Date: date, Class: "nope", KubernetesVersion: testVersion, Problem: "the class is not there"}
	for name, write := range map[string]func(*bytes.Buffer) error{
		"text":     func(b *bytes.Buffer) error { return WriteText(b, r) },
		"markdown": func(b *bytes.Buffer) error { return WriteMarkdown(b, r) },
	} {
		var out bytes.Buffer
		if err := write(&out); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"(not read)", "nope (provisioner not read)", "v1.37.0, nodes not read"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the %s of a run that read little has no %q:\n%s", name, want, out.String())
			}
		}
		for _, bad := range []string{"0 node", "((not read))", "(none)"} {
			if strings.Contains(out.String(), bad) {
				t.Errorf("the %s of a run that read little says %q:\n%s", name, bad, out.String())
			}
		}
	}
}

// formField is a field of the form of the issue template that the report fills.
type formField struct {
	ID, Label string
	Options   []string
}

// templateFields reads the fields of the form of the issue template "Storage conformance report", in the order of the form.
func templateFields(t *testing.T) []formField {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "ISSUE_TEMPLATE", "conformance_report.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var form struct {
		Body []struct {
			Type       string `json:"type"`
			ID         string `json:"id"`
			Attributes struct {
				Label   string            `json:"label"`
				Options []json.RawMessage `json:"options"`
			} `json:"attributes"`
		} `json:"body"`
	}
	if err := yaml.Unmarshal(data, &form); err != nil {
		t.Fatal(err)
	}
	var fields []formField
	for _, item := range form.Body {
		if item.Type == "input" || item.Type == "dropdown" || item.Type == "textarea" {
			field := formField{ID: item.ID, Label: item.Attributes.Label}
			for _, raw := range item.Attributes.Options {
				var option string
				if err := json.Unmarshal(raw, &option); err != nil {
					t.Fatalf("option %s of %s is not a string: %v", raw, item.ID, err)
				}
				field.Options = append(field.Options, option)
			}
			fields = append(fields, field)
		}
	}
	return fields
}

func TestWriteMarkdownIsTheFieldsOfTheIssueTemplateInItsOrder(t *testing.T) {
	var out bytes.Buffer
	if err := WriteMarkdown(&out, supported()); err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`(?m)^### (.+)$`).FindAllStringSubmatch(out.String(), -1)
	headings := make([]string, 0, len(matches))
	for _, match := range matches {
		headings = append(headings, match[1])
	}
	// The form has a last field, "Anything else", which only a person can fill in: the suite does not know the mount options or the
	// network of the cluster.
	var want []string
	for _, field := range templateFields(t) {
		if field.ID != "notes" {
			want = append(want, field.Label)
		}
	}
	if !slices.Equal(headings, want) {
		t.Errorf("the headings of report.md are\n%q\nand the fields of the template, without the one for notes, are\n%q", headings, want)
	}

	// The value of each field is the one that the form accepts: the access mode and the overall result are options of dropdowns.
	for _, field := range templateFields(t) {
		switch field.ID {
		case "access-modes":
			if !slices.Contains(field.Options, supported().AccessMode) {
				t.Errorf("the access mode %q is not an option of the template: %v", supported().AccessMode, field.Options)
			}
		case "result":
			for _, overall := range []Overall{AllPassed, SomeFailed, DidNotRun} {
				if !slices.Contains(field.Options, string(overall)) {
					t.Errorf("the overall result %q is not an option of the template: %v", overall, field.Options)
				}
			}
			if len(field.Options) != 3 {
				t.Errorf("the template has %d overall results, and the report words 3: %v", len(field.Options), field.Options)
			}
		}
	}

	for _, want := range []string{
		"### Treebind version\n\nv0.0.1-alpha.6\n",
		"### Storage class and provisioner\n\nstandard (rancher.io/local-path)\n",
		"### Access mode used for the PVC\n\nReadWriteOnce\n",
		"### Kubernetes version, distribution and cloud\n\nv1.37.0, 1 node(s)\n",
		"### Overall result\n\nAll checks passed\n",
		"### Conformance output\n\n```text\nTreebind storage conformance\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report.md has no %q:\n%s", want, out.String())
		}
	}
	if !strings.HasSuffix(out.String(), "```\n") {
		t.Errorf("the last block is not closed:\n%s", out.String())
	}
}

func TestWriteMarkdownOfARunThatDidNotRunToTheEndSaysSo(t *testing.T) {
	r := supported()
	r.Problem = "no cluster"
	var out bytes.Buffer
	if err := WriteMarkdown(&out, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "### Overall result\n\nThe suite did not run to the end\n") {
		t.Errorf("report.md:\n%s", out.String())
	}
}

func TestWriteMarkdownKeepsTheOutputInsideItsBlock(t *testing.T) {
	r := supported()
	r.Checks[0].Result, r.Checks[0].Reason = Fail, "the message has a fence ```sh and goes on"
	var out bytes.Buffer
	if err := WriteMarkdown(&out, r); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), "```"); got != 2 {
		t.Errorf("report.md has %d fences, want the 2 of the output block:\n%s", got, out.String())
	}
}

func TestWritersLeaveOutWhatAReportThatIsPostedInPublicDoesNotCarry(t *testing.T) {
	r := supported()
	// The shorter name comes first: the longer one has to be hidden whole, and not by its first part.
	r.Hide = []string{testNode, "worker-1.internal", "", "git-remote-ssh.treebind-conformance-ab12c-remote.svc.cluster.local"}
	r.Checks[0] = Check{
		Name: nameClaimBinds, Kind: Required, Result: Fail,
		Reason: "scheduled on worker-1.internal at 10.0.12.7, from ssh://git:s3cret@git-remote-ssh.treebind-conformance-ab12c-remote.svc.cluster.local/x",
	}
	r.Problem = "worker-1 is not ready"
	r.Left = []string{"worker-1 holds volume pvc-1"}
	r.Measures = append(r.Measures, Measure{Name: "volume.filesystem-type", Value: "nfs4 from 192.168.1.20"})

	files := t.TempDir()
	if err := WriteFiles(files, r); err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	if err := WriteText(&text, r); err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{"text": text.String()}
	for _, name := range []string{JSONFile, MarkdownFile} {
		data, err := os.ReadFile(filepath.Join(files, name))
		if err != nil {
			t.Fatal(err)
		}
		outputs[name] = string(data)
	}
	for name, output := range outputs {
		for _, secret := range []string{testNode, ".internal", "10.0.12.7", "s3cret", "192.168.1.20", "git-remote-ssh"} {
			if strings.Contains(output, secret) {
				t.Errorf("%s has %q:\n%s", name, secret, output)
			}
		}
		if !strings.Contains(output, "<hidden>") || !strings.Contains(output, "<ip>") {
			t.Errorf("%s has no placeholder where it hid something:\n%s", name, output)
		}
	}
	if len(r.Hide) != 4 || r.Checks[0].Reason == "" || !strings.Contains(r.Checks[0].Reason, testNode) {
		t.Error("writing the report changed it")
	}
}

func TestWriteFilesWritesBothFilesAlsoForARunThatEndedEarly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not", "there", "yet")
	r := Report{Date: date, Problem: "the kubeconfig does not reach a cluster"}
	if err := WriteFiles(dir, r); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		JSONFile: `"overall": "` + wordsDidNotRun + `"`, MarkdownFile: wordsDidNotRun,
	} {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), want) {
			t.Errorf("%s:\n%s", file, data)
		}
	}
}

func TestWriteFilesSaysWhenItCannotWrite(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(filepath.Join(blocker, "inside"), Report{}); err == nil {
		t.Error("a directory that cannot be made did not give an error")
	}
}

func TestWriteJSONRoundsADurationToATenthOfASecond(t *testing.T) {
	r := Report{Date: date, Duration: 61*time.Second + 349*time.Millisecond, Checks: []Check{
		{Name: nameAB, Kind: Required, Result: Pass, Duration: 3234 * time.Millisecond},
		{Name: nameTwo, Kind: Required, Result: Pass, Duration: 3250 * time.Millisecond},
	}}
	var out bytes.Buffer
	if err := WriteJSON(&out, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"durationSeconds": 61.3,`, `"durationSeconds": 3.2`, `"durationSeconds": 3.3`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report.json has no %s:\n%s", want, out.String())
		}
	}
}

func TestWriteJSONOfAReportWithNothingInItHasEmptyListsAndNoNull(t *testing.T) {
	var out bytes.Buffer
	if err := WriteJSON(&out, Report{Date: date}); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"checks", "measures", "left"} {
		if !strings.Contains(out.String(), `"`+list+`": []`) {
			t.Errorf("report.json has no empty %s:\n%s", list, out.String())
		}
	}
}

func TestWriteTextHasNoSectionForWhatThereIsNoneOf(t *testing.T) {
	var out bytes.Buffer
	if err := WriteText(&out, Report{Date: date}); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"Measures", "Left behind", "The run did not run to the end"} {
		if strings.Contains(out.String(), section) {
			t.Errorf("the output of a report with none of it has %q:\n%s", section, out.String())
		}
	}
}

func TestWriteFilesSaysWhichStepFailed(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteFiles(filepath.Join(blocker, "inside"), Report{})
	if err == nil || !strings.Contains(err.Error(), "make the directory of the report") {
		t.Errorf("error %v, want one that says the directory could not be made", err)
	}
}

func TestHiddenReportsAreHiddenInEveryTextOfThem(t *testing.T) {
	r := Report{
		Hide: []string{testNode}, Version: testNode, OperatorImage: "worker-1/op", AgentImage: "worker-1/agent",
		KubernetesVersion: testNode, Problem: testNode, Left: []string{testNode},
		Checks:   []Check{{Name: nameAB, Kind: Required, Result: Fail, Reason: testNode, Refusal: testNode}},
		Measures: []Measure{{Name: "m.n", Value: testNode}},
	}
	shown := r.hidden()
	if shown.Hide != nil {
		t.Errorf("a hidden report keeps the words that it hid: %v", shown.Hide)
	}
	var out bytes.Buffer
	if err := WriteJSON(&out, r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), testNode) {
		t.Errorf("report.json has the word that was to be hidden:\n%s", out.String())
	}
	if got := strings.Count(out.String(), hiddenName); got != 9 {
		t.Errorf("report.json hides %d texts, want 9 (5 fields, the reason, the refusal, the measure and the left):\n%s", got, out.String())
	}
}

func TestHideReplacesAWordWhereItStandsAlone(t *testing.T) {
	r := Report{}
	for name, tc := range map[string]struct{ word, text, want string }{
		"alone":                  {testNode, testNode, "<hidden>"},
		"in a sentence":          {testNode, "scheduled on worker-1, and then on worker-1.", "scheduled on <hidden>, and then on <hidden>."},
		"in a path":              {testMinikube, "k8s.io/minikube-hostpath on minikube", "k8s.io/minikube-hostpath on <hidden>"},
		"as the start of a name": {testWorker, "worker-1 and worker", "worker-1 and <hidden>"},
		"as the end of a name":   {testWorker, "my_worker and worker", "my_worker and <hidden>"},
		"inside a longer word":   {"a", "banana", "banana"},
		"twice in a row":         {"a", "a a", "<hidden> <hidden>"},
		"after a miss":           {"a", "aa a", "aa <hidden>"},
		"in a url":               {"git-host", "ssh://git-host/repo", "ssh://<hidden>/repo"},
		"in quotes":              {testNode, `node "` + testNode + `"`, `node "<hidden>"`},
		"a digit next to it":     {testNode, "worker-12", "worker-12"},
		"a capital next to it":   {testWorker, "Aworker and workerB", "Aworker and workerB"},
		"a word with dots, after a miss that overlaps it": {"w.w", "xw.w.w", "xw.<hidden>"},
		"the user and the password of a url":              {"host", "ssh://git:s3cret@host/x", "ssh://<hidden>@<hidden>/x"},
		"an address":                                      {"nothing", "node 10.0.12.7 and 255.255.255.255 and 1.2.3", "node <ip> and <ip> and 1.2.3"},
	} {
		t.Run(name, func(t *testing.T) {
			r.Hide = []string{tc.word}
			if got := r.hide(tc.text); got != tc.want {
				t.Errorf("hide(%q) with %q = %q, want %q", tc.text, tc.word, got, tc.want)
			}
		})
	}
}

func TestWritersKeepTheClassTheProvisionerAndTheNamespaceWhateverANodeIsCalled(t *testing.T) {
	r := supported()
	r.Class, r.Provisioner = testMinikube, "k8s.io/minikube-hostpath"
	r.Hide = []string{testMinikube, testNamespace}
	var out bytes.Buffer
	if err := WriteJSON(&out, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"storageClass": "` + testMinikube + `"`, `"provisioner": "k8s.io/minikube-hostpath"`, `"namespace": "` + testNamespace + `"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report.json has no %s:\n%s", want, out.String())
		}
	}
}
