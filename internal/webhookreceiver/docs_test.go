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

package webhookreceiver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/syncloop"
	"github.com/mohanedmoh/treebind/internal/agent/webhook"
)

// The guide of the webhook (docs/webhook.md) tells a person what the receiver answers, what it limits, and what each Git host sends.
// These tests hold those sentences to the code, so that the page cannot say what the receiver no longer does.

const (
	guidePage = "webhook.md"

	eventPing       = "ping"
	eventGitLabPush = "Push Hook"
	eventIssues     = "issues"
)

func readGuide(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", guidePage))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// section is what the page says under the heading, which is the line of it, up to the next heading of the same depth.
func section(t *testing.T, page, heading string) string {
	t.Helper()
	depth := len(heading) - len(strings.TrimLeft(heading, "#"))
	_, rest, found := strings.Cut(page, "\n"+heading+"\n")
	if !found {
		t.Fatalf("docs/%s has no section %q", guidePage, heading)
	}
	next := regexp.MustCompile(fmt.Sprintf("(?m)^#{1,%d} ", depth)).FindStringIndex(rest)
	if next != nil {
		rest = rest[:next[0]]
	}
	return rest
}

// row is the line of the table in the text that starts with the cell.
func row(t *testing.T, text, cell string) string {
	t.Helper()
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, "| "+cell+" |") {
			return line
		}
	}
	t.Fatalf("docs/%s has no table row that starts with %q", guidePage, cell)
	return ""
}

func TestTheGuideSaysTheLimitsOfTheReceiver(t *testing.T) {
	limits := section(t, readGuide(t), "## What the receiver limits")

	for cell, wants := range map[string][]string{
		"A body": {fmt.Sprintf("%d MiB", MaxBodyBytes>>20), "`413`"},
		"One Treebind": {
			fmt.Sprintf("1 delivery for each %d seconds", int(defaultTreebindEvery.Seconds())),
			fmt.Sprintf("burst of %d", defaultTreebindBurst), "`429`",
		},
		"All Treebinds": {
			fmt.Sprintf("%d each second", int(1/defaultGlobalEvery.Seconds())),
			fmt.Sprintf("burst of %d", defaultGlobalBurst), "`429`",
		},
		"At once":     {fmt.Sprintf("%d deliveries", defaultMaxInFlight), "`503`"},
		"Connections": {fmt.Sprintf("%d connections", maxConnections)},
		"Time": {
			// The words before the numbers are there because 5 seconds is in 15 seconds and in 25.
			fmt.Sprintf("headers within %d seconds", int(readHeaderTimeout.Seconds())),
			fmt.Sprintf("whole request within %d seconds", int(readTimeout.Seconds())),
			fmt.Sprintf("answer within %d seconds", int(writeTimeout.Seconds())),
		},
	} {
		line := row(t, limits, cell)
		for _, want := range wants {
			if !strings.Contains(line, want) {
				t.Errorf("the row %q of docs/%s does not say %q: %s", cell, guidePage, want, line)
			}
		}
	}
}

func TestTheGuideSaysWhatEachGitHostSends(t *testing.T) {
	hosts := section(t, readGuide(t), "## What each Git host sends")

	for _, provider := range webhook.Providers() {
		line := row(t, hosts, "`"+string(provider)+"`")
		wants := []string{webhook.SignatureHeader(provider), webhook.EventHeader(provider)}
		for _, event := range []string{eventPush, eventPing, eventGitLabPush} {
			if webhook.Takes(provider, event) {
				wants = append(wants, event)
			}
		}
		for _, want := range wants {
			if !strings.Contains(line, "`"+want+"`") {
				t.Errorf("the row of %s in docs/%s does not say `%s`: %s", provider, guidePage, want, line)
			}
		}
		for _, event := range []string{eventPush, eventPing, eventGitLabPush} {
			if !webhook.Takes(provider, event) && strings.Contains(line, "`"+event+"`") {
				t.Errorf("the row of %s in docs/%s says `%s`, which the agent does not take of it: %s", provider, guidePage, event, line)
			}
		}
	}
	if got, want := strings.Count(hosts, "\n| `"), len(webhook.Providers()); got != want {
		t.Errorf("docs/%s has %d rows of Git hosts, and the agent knows %d providers", guidePage, got, want)
	}
}

func TestTheGuideCountsTheDeliveriesByTheResultsThatTheReceiverGives(t *testing.T) {
	counted := section(t, readGuide(t), "## What is counted")
	if !strings.Contains(counted, "`treebind_webhook_deliveries_total{result}`") {
		t.Errorf("docs/%s does not name the metric", guidePage)
	}

	matches := regexp.MustCompile("(?m)^- `([a-z]+)`").FindAllStringSubmatch(counted, -1)
	got := make([]string, 0, len(matches))
	for _, match := range matches {
		got = append(got, match[1])
	}
	slices.Sort(got)
	want := []string{ResultAccepted, ResultFailed, ResultIgnored, ResultLimited, ResultRefused, ResultUnknown}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("docs/%s lists the results %v, and the receiver gives %v", guidePage, got, want)
	}
}

// A nudge never brings a pull closer than the floor of the pull loop to the end of the last one.
func TestTheGuideSaysTheFloorOfANudge(t *testing.T) {
	want := fmt.Sprintf("closer than %d seconds to the end of the last one", int(syncloop.DefaultNudgeFloor.Seconds()))
	if !strings.Contains(readGuide(t), want) {
		t.Errorf("docs/%s does not say %q", guidePage, want)
	}
}

func TestTheGuideNamesThePathOfTheDelivery(t *testing.T) {
	page := readGuide(t)
	if want := PathPrefix + "<namespace>/<name>"; !strings.Contains(page, want) {
		t.Errorf("docs/%s does not give the path %q", guidePage, want)
	}
}

// A person reads the answers in the delivery log of the Git host. Each pair of a status and what it is counted as that the receiver
// gives has a row of the table, and each row is something that the receiver gives.
func TestTheTableOfAnswersOfTheGuideIsWhatTheReceiverAnswers(t *testing.T) {
	answers := section(t, readGuide(t), "## What the answers mean")

	rows := map[string]bool{}
	for _, match := range regexp.MustCompile("(?m)^\\| `(\\d{3})` \\| `([a-z]+)` \\|").FindAllStringSubmatch(answers, -1) {
		rows[match[1]+" "+match[2]] = true
	}

	given := map[string]bool{}
	note := func(code int, result string) { given[fmt.Sprintf("%d %s", code, result)] = true }
	ofTheAgent := func(answer Answer) {
		s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
		s.forward.answer = answer
		w := s.serve(githubDelivery(testPath, eventPush))
		note(w.Code, s.recorded()[0])
	}
	for _, answer := range []Answer{
		{Status: http.StatusAccepted}, {Status: http.StatusOK}, {Status: http.StatusNoContent},
		{Status: http.StatusUnauthorized}, {Status: http.StatusRequestEntityTooLarge},
		{Status: http.StatusServiceUnavailable, RetryAfter: "30"}, {Status: http.StatusBadGateway},
	} {
		ofTheAgent(answer)
	}

	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	record := func(w interface{ Result() *http.Response }) {
		note(w.Result().StatusCode, s.recorded()[len(s.recorded())-1])
	}

	record(s.serve(githubDelivery(PathPrefix+testNamespace+"/nothing", eventPush)))
	get := githubDelivery(testPath, eventPush)
	get.Method = http.MethodGet
	record(s.serve(get))
	unsigned := githubDelivery(testPath, eventPush)
	unsigned.Header.Del("X-Hub-Signature-256")
	record(s.serve(unsigned))
	record(s.serve(githubDelivery(testPath, eventIssues)))
	large := githubDelivery(testPath, eventPush)
	large.Body, large.ContentLength = io.NopCloser(bytes.NewReader(make([]byte, MaxBodyBytes+1))), MaxBodyBytes+1
	record(s.serve(large))
	unreadable := githubDelivery(testPath, eventPush)
	unreadable.Body = io.NopCloser(failingReader{})
	record(s.serve(unreadable))

	limited := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	for range defaultTreebindBurst {
		limited.serve(githubDelivery(testPath, eventPush))
	}
	w := limited.serve(githubDelivery(testPath, eventPush))
	note(w.Code, limited.recorded()[len(limited.recorded())-1])

	full := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	full.receiver.MaxInFlight = 1
	full.forward.entered, full.forward.release = make(chan struct{}, 1), make(chan struct{})
	var held sync.WaitGroup
	held.Go(func() { full.serve(githubDelivery(testPath, eventPush)) })
	<-full.forward.entered
	w = full.serve(githubDelivery(testPath, eventPush))
	note(w.Code, full.recorded()[len(full.recorded())-1])
	if want, line := fmt.Sprintf("`Retry-After` is %s second", w.Header().Get("Retry-After")), row(t, answers, "`503` | `limited`"); !strings.Contains(line, want) {
		t.Errorf("the row of a receiver that is full in docs/%s does not say %q: %s", guidePage, want, line)
	}
	close(full.forward.release)
	held.Wait()

	for pair := range given {
		if !rows[pair] {
			t.Errorf("the receiver answers %q (status and what it is counted as), and the table of docs/%s has no row for it", pair, guidePage)
		}
	}
	for pair := range rows {
		if !given[pair] {
			t.Errorf("the table of docs/%s has a row for %q, which the receiver does not give", guidePage, pair)
		}
	}
}

// failingReader is a body that cannot be read, as one is when the caller breaks the connection.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
