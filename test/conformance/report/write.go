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
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The files that WriteFiles writes in the directory of the report.
const (
	JSONFile     = "report.json"
	MarkdownFile = "report.md"
)

// ScopeLabel is the label of the line of the report that says which groups of the suite the run had.
const ScopeLabel = "Suite covers"

// SchemaVersion is the version of the layout of report.json. It changes when a field is renamed or leaves, not when one is added.
const SchemaVersion = 1

// WriteFiles writes report.json and report.md in the directory, which it makes when it is not there. The report is written
// whatever it says, also for a run that did not run to the end.
func WriteFiles(dir string, r Report) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("make the directory of the report: %w", err)
	}
	for _, file := range []struct {
		name  string
		write func(io.Writer, Report) error
	}{{JSONFile, WriteJSON}, {MarkdownFile, WriteMarkdown}} {
		if err := writeFile(filepath.Join(dir, file.name), r, file.write); err != nil {
			return fmt.Errorf("write %s: %w", file.name, err)
		}
	}
	return nil
}

func writeFile(path string, r Report, write func(io.Writer, Report) error) error {
	file, err := os.Create(path) // #nosec G304 -- the directory is the one the person gave
	if err != nil {
		return err
	}
	err = write(file, r)
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// seconds is a duration as the report gives it, in seconds to a tenth.
func seconds(d time.Duration) float64 { return d.Round(100 * time.Millisecond).Seconds() }

type jsonCheck struct {
	Name            string  `json:"name"`
	Kind            Kind    `json:"kind"`
	Result          Result  `json:"result"`
	Reason          string  `json:"reason,omitempty"`
	Refusal         string  `json:"refusal,omitempty"`
	DurationSeconds float64 `json:"durationSeconds"`
}

type jsonMeasure struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type jsonReport struct {
	SchemaVersion     int           `json:"schemaVersion"`
	TreebindVersion   string        `json:"treebindVersion"`
	OperatorImage     string        `json:"operatorImage"`
	AgentImage        string        `json:"agentImage"`
	StorageClass      string        `json:"storageClass"`
	Provisioner       string        `json:"provisioner"`
	AccessMode        string        `json:"accessMode"`
	KubernetesVersion string        `json:"kubernetesVersion"`
	Nodes             int           `json:"nodes"`
	Date              string        `json:"date"`
	Namespace         string        `json:"namespace"`
	DurationSeconds   float64       `json:"durationSeconds"`
	Scope             string        `json:"scope"`
	Overall           Overall       `json:"overall"`
	Status            Status        `json:"status"`
	StatusReason      string        `json:"statusReason"`
	Problem           string        `json:"problem,omitempty"`
	Checks            []jsonCheck   `json:"checks"`
	Measures          []jsonMeasure `json:"measures"`
	Left              []string      `json:"left"`
}

// WriteJSON writes the report as JSON, with the overall result and the status that its rules give, so that a reader of the file
// does not have to apply them.
func WriteJSON(w io.Writer, r Report) error {
	shown := r.hidden()
	verdict := shown.Verdict()
	out := jsonReport{
		SchemaVersion: SchemaVersion, TreebindVersion: shown.Version, OperatorImage: shown.OperatorImage,
		AgentImage: shown.AgentImage, StorageClass: shown.Class, Provisioner: shown.Provisioner, AccessMode: shown.AccessMode,
		KubernetesVersion: shown.KubernetesVersion, Nodes: shown.Nodes, Date: shown.Date.UTC().Format(time.RFC3339),
		Namespace: shown.Namespace, DurationSeconds: seconds(shown.Duration), Scope: shown.Scope, Overall: shown.Overall(),
		Status:       verdict.Status,
		StatusReason: verdict.Reason, Problem: shown.Problem,
		Checks: make([]jsonCheck, 0, len(shown.Checks)), Measures: make([]jsonMeasure, 0, len(shown.Measures)),
		Left: append([]string{}, shown.Left...),
	}
	for _, check := range shown.Checks {
		out.Checks = append(out.Checks, jsonCheck{Name: check.Name, Kind: check.Kind, Result: check.Result, Reason: check.Reason,
			Refusal: check.Refusal, DurationSeconds: seconds(check.Duration)})
	}
	for _, measure := range shown.Measures {
		out.Measures = append(out.Measures, jsonMeasure(measure))
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	// The placeholders of a hidden word are <hidden> and <ip>, which a reader of the file takes as they are.
	encoder.SetEscapeHTML(false)
	return encoder.Encode(out)
}

// WriteText writes the report for the terminal: the run, every check with how it ended and why, the measures, what was left, and
// the two results.
func WriteText(w io.Writer, r Report) error {
	r = r.hidden()
	verdict := r.Verdict()
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	line("Treebind storage conformance")
	line("")
	line("Treebind version:   %s", orNone(r.Version))
	line("Operator image:     %s", orNone(r.OperatorImage))
	line("Agent image:        %s", orNone(r.AgentImage))
	line("Storage class:      %s", classAndProvisioner(r))
	line("Access mode:        %s", orNone(r.AccessMode))
	line("Kubernetes:         %s", cluster(r))
	line("Date:               %s", r.Date.UTC().Format(time.RFC3339))
	line("Namespace of run:   %s", orNone(r.Namespace))
	line("Run time:           %s", r.Duration.Round(time.Second))
	line("%-20s%s", ScopeLabel+":", orNone(r.Scope))
	line("")
	line("Checks")
	for _, check := range r.Checks {
		line("  %-4s  %-13s  %-45s  %6.1fs", outcome(check.Result), check.Kind, check.Name, seconds(check.Duration))
		if check.Reason != "" {
			line("        %s", check.Reason)
		}
	}
	if len(r.Measures) > 0 {
		line("")
		line("Measures (recorded, they decide nothing)")
		for _, measure := range r.Measures {
			line("  %-28s  %s", measure.Name, measure.Value)
		}
	}
	if len(r.Left) > 0 {
		line("")
		line("Left behind")
		for _, left := range r.Left {
			line("  %s", left)
		}
	}
	line("")
	if r.Problem != "" {
		line("The run did not run to the end: %s", r.Problem)
	}
	line("Overall result:        %s", r.Overall())
	line("Status for the matrix: %s (%s)", verdict.Status, verdict.Reason)
	line("The matrix of docs/storage-support.md changes only when a report is accepted into it.")
	_, err := io.WriteString(w, b.String())
	return err
}

// outcome is the word that a check line starts with.
func outcome(result Result) string {
	switch result {
	case Pass:
		return "PASS"
	case Fail:
		return "FAIL"
	case Skipped:
		return "SKIP"
	}
	return "????"
}

// classAndProvisioner is the class with its provisioner in brackets, as the form of the issue template shows its example, or what is
// known of them when the run ended before the provisioner was read.
func classAndProvisioner(r Report) string {
	if r.Provisioner == "" {
		return orNone(r.Class) + " (provisioner not read)"
	}
	return fmt.Sprintf("%s (%s)", orNone(r.Class), r.Provisioner)
}

// cluster is the Kubernetes version and the number of nodes, or what is known of them.
func cluster(r Report) string {
	if r.Nodes == 0 {
		return orNone(r.KubernetesVersion) + ", nodes not read"
	}
	return fmt.Sprintf("%s, %d node(s)", orNone(r.KubernetesVersion), r.Nodes)
}

func orNone(text string) string {
	if text == "" {
		return "(not read)"
	}
	return text
}

// WriteMarkdown writes the block that a person pastes into the issue template "Storage conformance report"
// (.github/ISSUE_TEMPLATE/conformance_report.yml): a heading for each field of the form, in the order of the form, with the value
// under it, and the output of WriteText as the last one.
func WriteMarkdown(w io.Writer, r Report) error {
	shown := r.hidden()
	var output strings.Builder
	if err := WriteText(&output, r); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "### Treebind version\n\n%s\n\n### Storage class and provisioner\n\n%s\n\n"+
		"### Access mode used for the PVC\n\n%s\n\n### Kubernetes version, distribution and cloud\n\n%s\n\n"+
		"### Overall result\n\n%s\n\n### Conformance output\n\n```text\n%s```\n",
		orNone(shown.Version), classAndProvisioner(shown), orNone(shown.AccessMode), cluster(shown), r.Overall(),
		fence(output.String()))
	return err
}

// fence keeps a text from ending the code block that it is written in: no line of the output is three backticks.
func fence(text string) string { return strings.ReplaceAll(text, "```", "'''") }
