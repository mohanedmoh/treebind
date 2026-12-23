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
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/notify"
)

// The guide of the reload hook (docs/reload-hook.md) shows a Treebind and the request that its agent makes. These tests make that request
// with the code of the operator and of the agent, from the Treebind of the page, and hold the page to it.

const reloadHookPage = "reload-hook.md"

// blockOf is the one block of the page in the language whose text begins with start.
func blockOf(t *testing.T, page, language, start string) string {
	t.Helper()
	blocks := regexp.MustCompile("(?ms)^```"+language+"\n("+regexp.QuoteMeta(start)+".*?)^```$").FindAllStringSubmatch(page, -1)
	if len(blocks) != 1 {
		t.Fatalf("docs/%s has %d blocks that begin with %q, want one", reloadHookPage, len(blocks), start)
	}
	return blocks[0][1]
}

// treebindOfTheReloadGuide is the Treebind that the page shows.
func treebindOfTheReloadGuide(t *testing.T) *treebindv1alpha1.Treebind {
	t.Helper()
	treebind := &treebindv1alpha1.Treebind{}
	if err := yaml.UnmarshalStrict([]byte(blockOf(t, pageOf(t, reloadHookPage), "yaml", "apiVersion: treebind.example.org/v1alpha1\n")), treebind); err != nil {
		t.Fatalf("the Treebind of docs/%s does not parse: %v", reloadHookPage, err)
	}
	return treebind
}

func TestTheReloadGuideShowsTheRequestThatTheAgentMakes(t *testing.T) {
	page := pageOf(t, reloadHookPage)
	shown, err := http.ReadRequest(bufio.NewReader(strings.NewReader(blockOf(t, page, "", "POST /") + "\r\n")))
	if err != nil {
		t.Fatalf("the request of docs/%s is none: %v", reloadHookPage, err)
	}
	payload := strings.TrimSpace(blockOf(t, page, "json", "{"))

	const token = "not-a-real-token"
	dir := t.TempDir()
	for name, content := range map[string]string{"credential": token, "resolv.conf": "search home.svc.cluster.example\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type request struct {
		line, body string
		header     http.Header
	}
	asked := make(chan request, 2)
	application := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		header := r.Header.Clone()
		header.Set("Authorization", strings.ReplaceAll(header.Get("Authorization"), token, "<the token>"))
		// What the page leaves out: it says nothing of the application.
		header.Del("Content-Length")
		asked <- request{r.Method + " " + r.RequestURI + " of " + r.Host, string(body), header}
	}))
	defer application.Close()

	shownTreebind := treebindOfTheReloadGuide(t)
	// The rest of the spec is that of the tests, which has the defaults that the API server fills in.
	treebind := treebindWithHook(shownTreebind.Spec.Hooks.PostPull)
	treebind.Name, treebind.Namespace = shownTreebind.Name, shownTreebind.Namespace
	for _, test := range []struct {
		payload treebindv1alpha1.HookPayload
		body    string
	}{{"", ""}, {treebindv1alpha1.HookPayloadChangedPaths, payload}} {
		treebind.Spec.Hooks.PostPull.Payload = test.payload
		call, err := hookOfTheAgent(treebind)
		if err != nil {
			t.Fatalf("the agent refuses the hook of docs/%s: %v", reloadHookPage, err)
		}
		// The kubelet says the namespace, and the one of the tests has another.
		call.Namespace = shownTreebind.Namespace
		call.TokenFile, call.ResolvConf = filepath.Join(dir, "credential"), filepath.Join(dir, "resolv.conf")
		call.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, application.Listener.Addr().String())
		}
		caller, err := notify.New(*call)
		if err != nil {
			t.Fatal(err)
		}
		// README.md is not one of the files of the hook, so no payload names it.
		change := notify.Change{Commit: shown.Header.Get(notify.HeaderCommit), Paths: []string{"README.md", "automations.yaml", "packages/lights.yaml"}}
		if _, err := caller.Call(t.Context(), change); err != nil {
			t.Fatal(err)
		}
		got := <-asked
		if want := shown.Method + " " + shown.RequestURI + " of " + shown.Host; got.line != want {
			t.Errorf("the agent asks %s, and docs/%s shows %s", got.line, reloadHookPage, want)
		}
		if test.payload != "" {
			got.header.Del("Content-Type")
		}
		if !reflect.DeepEqual(got.header, shown.Header) {
			t.Errorf("the agent sends the headers %v, and docs/%s shows %v", got.header, reloadHookPage, shown.Header)
		}
		if got.body != test.body {
			t.Errorf("the agent sends the body %q, and docs/%s shows %q", got.body, reloadHookPage, test.body)
		}
	}
}

func TestTheReloadGuideSaysTheLimitsOfTheCall(t *testing.T) {
	page := pageOf(t, reloadHookPage)
	for _, want := range []string{
		fmt.Sprintf("from %d to %d seconds. The agent pulls and commits nothing meanwhile | %d seconds |",
			int(notify.MinTimeout.Seconds()), int(notify.MaxTimeout.Seconds()), int(agentconfig.DefaultHookTimeout.Seconds())),
		"`" + treebindv1alpha1.ConditionHookFailed + "`",
		"Up to 16 headers",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("docs/%s does not say %q", reloadHookPage, want)
		}
	}
	schema := readRepoFile(t, "config", "crd", "bases", "treebind.example.org_treebinds.yaml")
	_, headers, _ := strings.Cut(schema, "headers are added to the request")
	if _, most, _ := strings.Cut(headers, "maxItems: "); !strings.HasPrefix(most, "16\n") {
		t.Error("the CRD takes another number of headers than the page says")
	}
	// Every field of the hook has a row.
	for field := range reflect.TypeFor[treebindv1alpha1.PostPullHookSpec]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !strings.Contains(page, "\n| `"+name+"` | ") {
			t.Errorf("docs/%s has no row for the field %s", reloadHookPage, name)
		}
	}
}

// The policy for the call goes to the pods of the application of the guide, from the pod of its Treebind.
func TestTheNetworkPolicyForTheHookIsForTheTreebindOfTheGuide(t *testing.T) {
	treebind := treebindOfTheReloadGuide(t)
	policy, found := policiesOnPage(t)["sync-agent-to-application"]
	if !found {
		t.Fatalf("docs/%s has no policy for the call after a pull", networkPoliciesPage)
	}
	if !selectsSyncPods(t, policy.Name, policy.Spec.PodSelector) || policy.Spec.PodSelector.MatchLabels[instanceLabel] != treebind.Name || policy.Namespace != treebind.Namespace {
		t.Errorf("%s is for the pods %v of %s, want the sync pod of the Treebind %s of %s", policy.Name, policy.Spec.PodSelector.MatchLabels, policy.Namespace, treebind.Name, treebind.Namespace)
	}
	if !reflect.DeepEqual(policy.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}) || len(policy.Spec.Egress) != 1 || len(policy.Spec.Egress[0].Ports) != 1 {
		t.Fatalf("%s is not one rule for egress with one port: %+v", policy.Name, policy.Spec)
	}
	// The pods of the page's application are labelled with its name, and nothing else is let through.
	application := []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabelKey: treebind.Spec.Hooks.PostPull.Service.Name}}}}
	if got := policy.Spec.Egress[0].To; !reflect.DeepEqual(got, application) {
		t.Errorf("%s lets the sync pod reach %+v, want the pods of the application alone, %+v", policy.Name, got, application)
	}
	if port := policy.Spec.Egress[0].Ports[0].Port; port == nil || port.IntVal != treebind.Spec.Hooks.PostPull.Service.Port {
		t.Errorf("%s lets the port %v through, and the hook of the guide calls %d", policy.Name, port, treebind.Spec.Hooks.PostPull.Service.Port)
	}
}

// The links of the page, and the links of the other pages to it, name a file and a heading that are there.
func TestTheLinksOfTheReloadGuidePointAtHeadingsThatExist(t *testing.T) {
	link := regexp.MustCompile(`\]\(([A-Za-z0-9_./-]+\.md)?(?:#([A-Za-z0-9_-]+))?\)`)
	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	linked := 0
	for _, page := range pages {
		data, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range link.FindAllStringSubmatch(string(data), -1) {
			target, anchor := match[1], match[2]
			if target == "" {
				target = filepath.Base(page)
			}
			if filepath.Base(page) != reloadHookPage && target != reloadHookPage {
				continue
			}
			linked++
			targetData, err := os.ReadFile(filepath.Join("..", "..", "docs", target))
			if err != nil {
				t.Errorf("%s links to %s, which is not there", page, target)
				continue
			}
			if anchor != "" && !headingSlugs(string(targetData))[anchor] {
				t.Errorf("%s links to %s#%s, which is no heading of it", page, target, anchor)
			}
		}
	}
	if linked < 10 {
		t.Errorf("%d links were looked at, want the ones of the guide and of the pages that lead to it", linked)
	}
}
