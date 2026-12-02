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
	"regexp"
	"slices"
	"strings"
)

// The placeholders of what a report that is posted in public does not carry.
const (
	hiddenName = "<hidden>"
	hiddenIP   = "<ip>"
)

var (
	// ipv4 is an address of four numbers. A version has three, and an image tag one or two.
	ipv4 = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	// userinfo is the user and the password of a URL.
	userinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)
)

// hide replaces in a text what a report does not carry: the words of Hide (the names of the nodes and of the remote), an
// address, and the user and the password of a URL. An event or a message that the cluster gave can hold any of them, and the
// suite cannot tell which of its words do, so the writers hide them all.
func (r Report) hide(text string) string {
	words := slices.SortedFunc(slices.Values(r.Hide), func(a, b string) int { return len(b) - len(a) })
	for _, word := range words {
		if word != "" {
			text = hideWord(text, word)
		}
	}
	text = userinfo.ReplaceAllString(text, "${1}"+hiddenName+"@")
	return ipv4.ReplaceAllString(text, hiddenIP)
}

// hideWord replaces the word where it stands alone: a node that is called minikube is not the minikube in the name of the provisioner
// k8s.io/minikube-hostpath. What is on each side of it is not a letter, a digit, a dash or an underscore, which the names of nodes and
// of hosts are made of.
func hideWord(text, word string) string {
	var out strings.Builder
	cursor := 0
	for from := 0; ; {
		found := strings.Index(text[from:], word)
		if found < 0 {
			break
		}
		start := from + found
		end := start + len(word)
		if (start == 0 || !nameChar(text[start-1])) && (end == len(text) || !nameChar(text[end])) {
			out.WriteString(text[cursor:start])
			out.WriteString(hiddenName)
			cursor, from = end, end
		} else {
			from = start + 1
		}
	}
	out.WriteString(text[cursor:])
	return out.String()
}

func nameChar(c byte) bool {
	return c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// hidden is the report with every text of it hidden, which is what the writers write.
func (r Report) hidden() Report {
	shown := r
	// The class, its provisioner, the access mode and the namespace are what the person asked for or the suite made, and are what the
	// report is of: they stay as they are, so that a node with the name of one of them does not take it out of the report.
	for _, field := range []*string{&shown.Version, &shown.OperatorImage, &shown.AgentImage, &shown.KubernetesVersion, &shown.Problem} {
		*field = r.hide(*field)
	}
	shown.Checks = slices.Clone(r.Checks)
	for i := range shown.Checks {
		shown.Checks[i].Reason = r.hide(shown.Checks[i].Reason)
		shown.Checks[i].Refusal = r.hide(shown.Checks[i].Refusal)
	}
	shown.Measures = slices.Clone(r.Measures)
	for i := range shown.Measures {
		shown.Measures[i].Value = r.hide(shown.Measures[i].Value)
	}
	shown.Left = slices.Clone(r.Left)
	for i := range shown.Left {
		shown.Left[i] = r.hide(shown.Left[i])
	}
	shown.Hide = nil
	return shown
}
