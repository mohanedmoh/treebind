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
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/webhookreceiver"
)

// The guide of the webhook (docs/webhook.md) shows an Ingress and a route of the Gateway API that send the delivery to the Service of
// the receiver, a Treebind that takes the webhook, and the values and the components that switch the receiver on. These tests hold the
// examples to the Service that the chart and the component make and to the API, and the links of the page to the files and the
// headings that they name. The receiver's own numbers and answers are held in internal/webhookreceiver/docs_test.go.

const (
	webhookPage        = "webhook.md"
	receiverServiceKey = "treebind-receiver-service"
	// docsDir and readmeFile are where the page and the files that link to it are.
	docsDir    = "docs"
	readmeFile = "README.md"
)

// yamlBlocks are the documents of the blocks of yaml that the page has, in the order of the page.
func yamlBlocks(t *testing.T, page string) []string {
	t.Helper()
	documents := make([]string, 0, 8)
	for _, match := range regexp.MustCompile("(?s)```yaml\\n(.*?)```").FindAllStringSubmatch(page, -1) {
		documents = append(documents, strings.Split(match[1], "\n---\n")...)
	}
	if len(documents) == 0 {
		t.Fatalf("docs/%s has no example in yaml", webhookPage)
	}
	return documents
}

// example is the one document of the page of the kind, as a map, and the test fails when the page has none or more than one.
func example(t *testing.T, page, apiVersion, kind string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, document := range yamlBlocks(t, page) {
		var object map[string]any
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			t.Fatalf("an example of docs/%s does not parse: %v\n%s", webhookPage, err, document)
		}
		if object["apiVersion"] == apiVersion && object["kind"] == kind {
			found = append(found, object)
		}
	}
	if len(found) != 1 {
		t.Fatalf("docs/%s has %d examples of %s %s, want one", webhookPage, len(found), apiVersion, kind)
	}
	return found[0]
}

// at reads the value at the path of keys and indexes, and fails the test where the example does not have it.
func at(t *testing.T, object any, path ...any) any {
	t.Helper()
	for i, step := range path {
		switch key := step.(type) {
		case string:
			m, ok := object.(map[string]any)
			if !ok || m[key] == nil {
				t.Fatalf("the example has nothing at %v", path[:i+1])
			}
			object = m[key]
		case int:
			list, ok := object.([]any)
			if !ok || key >= len(list) {
				t.Fatalf("the example has nothing at %v", path[:i+1])
			}
			object = list[key]
		}
	}
	return object
}

func TestTheIngressOfTheGuideSendsTheDeliveryToTheServiceOfTheReceiver(t *testing.T) {
	ingress := example(t, readRepoFile(t, docsDir, webhookPage), "networking.k8s.io/v1", "Ingress")

	if got := at(t, ingress, "metadata", "namespace"); got != releaseNamespace {
		t.Errorf("the Ingress is in %v: it names a Service, which has to be in the namespace of the Ingress, and the operator is in %s", got, releaseNamespace)
	}
	path := at(t, ingress, "spec", "rules", 0, "http", "paths", 0)
	if got := at(t, path, "path"); got != webhookreceiver.PathPrefix {
		t.Errorf("the Ingress sends the path %v, want %s and nothing else of the operator", got, webhookreceiver.PathPrefix)
	}
	if got := at(t, path, "pathType"); got != "Prefix" {
		t.Errorf("the pathType is %v, want Prefix", got)
	}
	if got := at(t, path, "backend", "service", "name"); got != receiverServiceKey {
		t.Errorf("the Ingress sends to the Service %v, want %s", got, receiverServiceKey)
	}
	if got := at(t, path, "backend", "service", "port", "number"); got != float64(80) {
		t.Errorf("the Ingress sends to port %v, want 80, which the Service listens on", got)
	}
	// The Git host has to be able to check the certificate: the page does not leave TLS out of the example.
	at(t, ingress, "spec", "tls", 0, "hosts", 0)
	at(t, ingress, "spec", "tls", 0, "secretName")
}

func TestTheRouteOfTheGuideSendsTheDeliveryToTheServiceOfTheReceiver(t *testing.T) {
	route := example(t, readRepoFile(t, docsDir, webhookPage), "gateway.networking.k8s.io/v1", "HTTPRoute")

	if got := at(t, route, "metadata", "namespace"); got != releaseNamespace {
		t.Errorf("the HTTPRoute is in %v: a backend in another namespace needs a ReferenceGrant, and the operator is in %s", got, releaseNamespace)
	}
	at(t, route, "spec", "parentRefs", 0, "name")
	match := at(t, route, "spec", "rules", 0, "matches", 0, "path")
	if got := at(t, match, "value"); got != webhookreceiver.PathPrefix {
		t.Errorf("the route sends the path %v, want %s and nothing else of the operator", got, webhookreceiver.PathPrefix)
	}
	if got := at(t, match, "type"); got != "PathPrefix" {
		t.Errorf("the type of the match is %v, want PathPrefix", got)
	}
	if got := at(t, route, "spec", "rules", 0, "backendRefs", 0, "name"); got != receiverServiceKey {
		t.Errorf("the route sends to the Service %v, want %s", got, receiverServiceKey)
	}
	if got := at(t, route, "spec", "rules", 0, "backendRefs", 0, "port"); got != float64(80) {
		t.Errorf("the route sends to port %v, want 80, which the Service listens on", got)
	}
}

// The Treebind of the page is one that the API takes, with a webhook of a provider that the API knows and a Secret key.
func TestTheTreebindOfTheGuideIsOneThatTheAPITakes(t *testing.T) {
	document := example(t, readRepoFile(t, docsDir, webhookPage), "treebind.example.org/v1alpha1", "Treebind")
	data, err := yaml.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var treebind treebindv1alpha1.Treebind
	if err := yaml.UnmarshalStrict(data, &treebind); err != nil {
		t.Fatalf("the Treebind of docs/%s is not one that the API takes: %v", webhookPage, err)
	}
	webhook := treebind.Spec.Repository.Webhook
	if webhook == nil || webhook.SecretRef.Name == "" || webhook.SecretRef.Key == "" {
		t.Fatalf("the Treebind of docs/%s has no webhook with a Secret and its key: %+v", webhookPage, webhook)
	}
	if !strings.Contains(readRepoFile(t, docsDir, webhookPage), "kubectl create secret generic "+webhook.SecretRef.Name) {
		t.Errorf("docs/%s makes no Secret of the name %s that the Treebind names", webhookPage, webhook.SecretRef.Name)
	}
}

// The page says where the receiver is switched on, and what the Service is called there.
func TestTheGuideNamesWhatTheChartAndTheComponentsMakeForTheReceiver(t *testing.T) {
	page := readRepoFile(t, docsDir, webhookPage)

	for what, want := range map[string]string{
		"the Service":                          receiverServiceKey,
		"the value that switches it on":        "receiver.enabled",
		"the value of its port":                "receiver.port",
		"the value of the sources":             "receiver.allowFrom",
		"the value that makes the policy":      "networkPolicy.enabled",
		"the component of the receiver":        "config/components/" + receiverComponent,
		"the component of its policy":          "config/components/" + receiverPolicyComp,
		"the port of the operator":             fmt.Sprint(receiverDefaultPort),
		"the port that a Service listens on":   "port 80",
		"the ports of the status of the agent": fmt.Sprintf("status, %d (%d in the pods of a sidecar)", statusPort, sidecarStatusPort),
		"the wait of a Treebind with no agent": fmt.Sprintf("`Retry-After` is %s seconds", webhookRetryAfter),
		"the metric":                           "treebind_webhook_deliveries_total",
		"the field of the Treebind":            "spec.repository.webhook",
		"the answer that the page says is odd": "WWW-Authenticate",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("docs/%s does not say %s, %q", webhookPage, what, want)
		}
	}
	for _, component := range []string{receiverComponent, receiverPolicyComp} {
		if _, err := os.Stat(filepath.Join("..", "..", dirConfig, "components", component, "kustomization.yaml")); err != nil {
			t.Errorf("docs/%s names the component %s: %v", webhookPage, component, err)
		}
	}
}

func TestTheServiceThatTheGuideNamesIsTheOneThatTheChartAndTheComponentMake(t *testing.T) {
	page := readRepoFile(t, docsDir, webhookPage)
	ingressPort := at(t, example(t, page, "networking.k8s.io/v1", "Ingress"), "spec", "rules", 0, "http", "paths", 0, "backend", "service", "port", "number")
	routePort := at(t, example(t, page, "gateway.networking.k8s.io/v1", "HTTPRoute"), "spec", "rules", 0, "backendRefs", 0, "port")
	if ingressPort != routePort {
		t.Errorf("the Ingress sends to port %v and the route to port %v", ingressPort, routePort)
	}
	checkThePort := func(t *testing.T, service corev1.Service) {
		t.Helper()
		if service.Name != receiverServiceKey {
			t.Errorf("the Service is %q, and the guide names %q", service.Name, receiverServiceKey)
		}
		if len(service.Spec.Ports) != 1 || float64(service.Spec.Ports[0].Port) != ingressPort {
			t.Errorf("the Service has the ports %+v, and the guide sends to port %v", service.Spec.Ports, ingressPort)
		}
	}

	t.Run("the chart", func(t *testing.T) {
		helmBinary(t)
		objects, _, _ := receiverObjectsOfTheChart(t, map[string]any{valuesKeyReceiver: map[string]any{valuesKeyEnabled: true}})
		checkThePort(t, objects.service)
	})
	t.Run("the component", func(t *testing.T) {
		var service corev1.Service
		if err := yaml.Unmarshal(receiverComponentFile(t, receiverComponent, "service.yaml"), &service); err != nil {
			t.Fatal(err)
		}
		checkThePort(t, service)
	})
}

// The page lists the results that the receiver counts, and the receiver counts those and no others.
func TestTheGuideListsTheResultsThatTheMetricHas(t *testing.T) {
	counted := readRepoFile(t, docsDir, webhookPage)
	_, counted, found := strings.Cut(counted, "\n## What is counted\n")
	if !found {
		t.Fatalf("docs/%s has no section of what is counted", webhookPage)
	}
	counted, _, _ = strings.Cut(counted, "\n## ")
	listed := map[string]bool{}
	for _, match := range regexp.MustCompile("(?m)^- `([a-z]+)`").FindAllStringSubmatch(counted, -1) {
		listed[match[1]] = true
	}
	for _, result := range webhookResults {
		if !listed[result] {
			t.Errorf("the receiver counts %q, and docs/%s does not list it", result, webhookPage)
		}
	}
	if len(listed) != len(webhookResults) {
		t.Errorf("docs/%s lists %d results, and the receiver counts %d: %v", webhookPage, len(listed), len(webhookResults), webhookResults)
	}
}

// The links of the page go to files that are there, and to headings that they have, as GitHub writes the anchor of a heading.
func TestTheLinksOfTheGuideGoWhereTheyAre(t *testing.T) {
	page := readRepoFile(t, docsDir, webhookPage)
	links := regexp.MustCompile(`\]\(([^)\s]+)\)`).FindAllStringSubmatch(page, -1)
	if len(links) < 8 {
		t.Fatalf("docs/%s has %d links, which is too few for a page that sends a reader to the credentials, the policies and the records", webhookPage, len(links))
	}
	for _, link := range links {
		target := link[1]
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			continue
		}
		file, anchor, _ := strings.Cut(target, "#")
		text := page
		if file != "" {
			data, err := os.ReadFile(filepath.Join("..", "..", docsDir, file))
			if err != nil {
				t.Errorf("docs/%s links to %s: %v", webhookPage, target, err)
				continue
			}
			text = string(data)
		}
		if anchor != "" && !hasHeading(text, anchor) {
			t.Errorf("docs/%s links to %s, which has no heading with the anchor #%s", webhookPage, target, anchor)
		}
	}
}

// hasHeading says whether the text has a heading that GitHub gives the anchor: lower case, the punctuation taken out, the spaces
// made hyphens.
func hasHeading(text, anchor string) bool {
	drop := regexp.MustCompile(`[^a-z0-9 _-]`)
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, "#") {
			continue
		}
		heading := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "#")))
		if strings.ReplaceAll(drop.ReplaceAllString(heading, ""), " ", "-") == anchor {
			return true
		}
	}
	return false
}

// A reader finds the page from the README, from the page of the pull and from the one of the network policies, and the READMEs do not
// say any longer that webhooks are planned.
func TestTheGuideIsLinkedFromTheOtherPagesAndTheReadmeSaysItIsDone(t *testing.T) {
	for _, file := range [][]string{{readmeFile}, {docsDir, "pull.md"}, {docsDir, "network-policies.md"}, {docsDir, "quickstart.md"}, {"charts", dirTreebind, readmeFile}} {
		if !strings.Contains(readRepoFile(t, file...), webhookPage) {
			t.Errorf("%s does not link to docs/%s", filepath.Join(file...), webhookPage)
		}
	}
	for _, file := range [][]string{{readmeFile}, {docsDir, "quickstart.md"}} {
		if text := readRepoFile(t, file...); strings.Contains(text, "webhooks are planned") || strings.Contains(text, "webhooks from Git hosts are planned") {
			t.Errorf("%s still says that webhooks are planned", filepath.Join(file...))
		}
	}
}
