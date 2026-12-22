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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// The values.schema.json of the chart is what refuses a mistyped value: Helm holds the values of an install, an upgrade,
// a template and a lint to it, after it has put the values of the user over those of the chart. These tests hold the
// schema to values.yaml and to the templates, so that a new value cannot be forgotten, and hold real Helm with the
// schema to what it has to refuse, and to what it has to take.

// The places in the values, and the words, that several of the cases name.
const (
	atManager, atRBAC = "/manager", "/rbac"
	atReplicas        = "/manager/replicas"
	atHealthPort      = "/manager/healthProbe/port"
	atMetricsPort     = "/metrics/port"
	atArbitraryUserID = "/agent/arbitraryUserID"
	missingImage      = "missing property 'image'"
	flagSetString     = "--set-string"
)

// passThrough are the values that the chart hands to Kubernetes, or to nothing, as they are, so the schema names no keys
// below them. A value that is not here has every key named, which refuses a mistyped one.
var passThrough = []string{
	"global",
	"grafana.dashboard.annotations",
	"grafana.dashboard.labels",
	"manager.affinity",
	"manager.annotations",
	"manager.labels",
	"manager.nodeSelector",
	"manager.pod.annotations",
	"manager.pod.labels",
	"manager.podSecurityContext",
	"manager.resources",
	"manager.securityContext",
	"manager.strategy",
	"prometheus.annotations",
	"prometheus.labels",
	"prometheus.rules.alertLabels",
	"prometheus.rules.annotations",
	"prometheus.rules.labels",
	"serviceAccount.annotations",
	"serviceAccount.labels",
}

// schemaNode is what these tests read of a part of the schema.
type schemaNode struct {
	Ref        string                 `json:"$ref"`
	Properties map[string]*schemaNode `json:"properties"`
}

type chartSchema struct {
	schemaNode
	Definitions map[string]*schemaNode `json:"definitions"`
}

func readChartSchema(t *testing.T) chartSchema {
	t.Helper()
	var schema chartSchema
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "charts", dirTreebind, "values.schema.json")), &schema); err != nil {
		t.Fatalf("read the schema of the values: %v", err)
	}
	return schema
}

// resolve follows a reference to a definition of the schema.
func (s chartSchema) resolve(node *schemaNode) *schemaNode {
	if node.Ref == "" {
		return node
	}
	return s.Definitions[strings.TrimPrefix(node.Ref, "#/definitions/")]
}

// lacks says why the schema does not name the value at the path, which is dotted, and nothing when it does. Every key is
// a property of the object above it, up to a value that is passed through, below which any key is taken.
func (s chartSchema) lacks(path string) string {
	node := &s.schemaNode
	keys := strings.Split(path, ".")
	for i, key := range keys {
		above := strings.Join(keys[:i], ".")
		if slices.Contains(passThrough, above) {
			return ""
		}
		properties := s.resolve(node).Properties
		child, ok := properties[key]
		if !ok {
			return "the schema has no property " + strings.Join(keys[:i+1], ".")
		}
		node = child
	}
	return ""
}

// objects are the paths of the objects of the schema that name their keys, and "" for the values themselves.
func (s chartSchema) objects(node *schemaNode, path []string) []string {
	node = s.resolve(node)
	if node.Properties == nil {
		return nil
	}
	found := []string{strings.Join(path, ".")}
	for _, key := range slices.Sorted(maps.Keys(node.Properties)) {
		found = append(found, s.objects(node.Properties[key], append(slices.Clone(path), key))...)
	}
	return found
}

// valuePaths are the dotted paths of every key of the values.
func valuePaths(values map[string]any, prefix string) []string {
	var paths []string
	for _, key := range slices.Sorted(maps.Keys(values)) {
		paths = append(paths, prefix+key)
		if inner, ok := values[key].(map[string]any); ok {
			paths = append(paths, valuePaths(inner, prefix+key+".")...)
		}
	}
	return paths
}

// commentedKey is a line of values.yaml that documents a value that is not set: one "#" and then YAML, whose key starts
// with a small letter. Prose is after "##", or starts with a capital.
var commentedKey = regexp.MustCompile(`(?m)^( *)# ( *(?:- )?[a-z][A-Za-z0-9]*:(?: .*)?)$`)

func TestTheSchemaOfTheChartHoldsEveryValueOfValuesYAMLAlsoTheCommentedOutOnes(t *testing.T) {
	schema := readChartSchema(t)
	text := readRepoFile(t, "charts", dirTreebind, "values.yaml")
	var values map[string]any
	if err := yaml.UnmarshalStrict([]byte(commentedKey.ReplaceAllString(text, "$1$2")), &values); err != nil {
		t.Fatalf("values.yaml does not parse with its commented-out keys: %v", err)
	}
	paths := valuePaths(values, "")
	// The commented-out values are read, or this test would pass without looking at them.
	for _, commented := range []string{
		"nameOverride", "fullnameOverride", "manager.image.tag", "manager.imagePullSecrets", "manager.priorityClassName",
		"manager.pod.annotations", "agent.image.tag", "rbac.namespaces", "serviceAccount.name", "prometheus.labels",
	} {
		if !slices.Contains(paths, commented) {
			t.Errorf("%s was not read from values.yaml", commented)
		}
	}
	for _, path := range paths {
		if why := schema.lacks(path); why != "" {
			t.Errorf("values.yaml has %s, and %s: add it to values.schema.json", path, why)
		}
	}
}

// valueReference is a value that a template reads.
var valueReference = regexp.MustCompile(`\.Values\.([A-Za-z][A-Za-z0-9]*(?:\.[A-Za-z][A-Za-z0-9]*)*)`)

func TestTheSchemaOfTheChartHoldsEveryValueThatATemplateReads(t *testing.T) {
	schema := readChartSchema(t)
	templates := os.DirFS(filepath.Join("..", "..", "charts", dirTreebind, "templates"))
	var read []string
	err := fs.WalkDir(templates, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		text, err := fs.ReadFile(templates, path)
		if err != nil {
			return err
		}
		for _, match := range valueReference.FindAllStringSubmatch(string(text), -1) {
			read = append(read, match[1])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the templates: %v", err)
	}
	if !slices.Contains(read, "manager.extraVolumes") {
		t.Fatal("the templates were not read")
	}
	slices.Sort(read)
	for _, path := range slices.Compact(read) {
		if why := schema.lacks(path); why != "" {
			t.Errorf("a template reads %s, and %s: add it to values.schema.json", path, why)
		}
	}
}

// refusedBySchema fails the test unless Helm failed on the schema, at the place and with the words.
func refusedBySchema(t *testing.T, said string, err error, at, words string) {
	t.Helper()
	if err == nil {
		t.Fatal("helm took the values")
	}
	for _, part := range []string{"values don't meet the specifications of the schema", "at '" + at + "'", words} {
		if !strings.Contains(said, part) {
			t.Errorf("helm said %q, want a message that holds %q", said, part)
		}
	}
}

func TestRealHelmRefusesAMistypedKeyInEveryObjectOfTheSchema(t *testing.T) {
	helmBinary(t)
	schema := readChartSchema(t)
	objects := schema.objects(&schema.schemaNode, nil)
	if !slices.Contains(objects, "manager.image") {
		t.Fatalf("the objects of the schema are %q", objects)
	}
	for _, object := range objects {
		t.Run("in "+object, func(t *testing.T) {
			path, at := "mistyped", ""
			if object != "" {
				path, at = object+".mistyped", "/"+strings.ReplaceAll(object, ".", "/")
			}
			_, said, err := helmTemplateText(t, "", "--set", path+"=1")
			refusedBySchema(t, said, err, at, "additional properties 'mistyped' not allowed")
		})
	}
}

func TestRealHelmRefusesMistypedKeysAndValuesOfTheWrongType(t *testing.T) {
	helmBinary(t)
	const (
		notOneOf  = "value must be one of"
		notDigits = "does not match pattern"
		gotString = "got string, want"
		gotNumber = "got number, want"
		// atHost is the first entry of agent.githubAppHosts.
		atHost = "/agent/githubAppHosts/0"
		// belowMinimum is what Helm says of a number that is too small.
		belowMinimum = "minimum: got"
		// aboveMaximum is what Helm says of a number that is too large.
		aboveMaximum = "maximum: got"
		// atReceiverPort is the port of the receiver of the webhook.
		atReceiverPort = "/receiver/port"
	)
	for _, test := range []struct {
		values, at, says string
	}{
		{"replicaCount: 1", "", "'replicaCount' not allowed"},
		{"manager: {replica: 1}", atManager, "'replica' not allowed"},
		{"manager: {image: {tags: v1}}", "/manager/image", "'tags' not allowed"},
		{"manager: {env: []}", atManager, "'env' not allowed"},
		{"manager: {pod: {label: {a: b}}}", "/manager/pod", "'label' not allowed"},
		{"agent: {arbitraryUserId: true}", "/agent", "'arbitraryUserId' not allowed"},
		{"agent: {image: {pullPolicy: Always}}", "/agent/image", "'pullPolicy' not allowed"},
		{"rbac: {namespace: [apps]}", atRBAC, "'namespace' not allowed"},
		{"typo: null", "", "'typo' not allowed"},

		// A quoted false is true to a template, which takes every string that is not empty for true.
		{`manager: {enabled: "false"}`, "/manager/enabled", notOneOf},
		{`crd: {keep: "no"}`, "/crd/keep", notOneOf},
		{"metrics: {secure: 0}", "/metrics/secure", notOneOf},
		{"manager: {replicas: two}", atReplicas, notDigits},
		{"manager: {replicas: 1.5}", atReplicas, gotNumber},
		{"manager: {healthProbe: {port: health}}", atHealthPort, notDigits},
		{"metrics: {port: https}", atMetricsPort, notDigits},
		{"manager: {terminationGracePeriodSeconds: 10s}", "/manager/terminationGracePeriodSeconds", notDigits},
		{"manager: {podDisruptionBudget: {maxUnavailable: half}}", "/manager/podDisruptionBudget/maxUnavailable", notDigits},
		{"manager: {image: {tag: 1.5}}", "/manager/image/tag", gotNumber},
		{"agent: {image: {tag: 20260101}}", "/agent/image/tag", gotNumber},
		{"manager: {image: {pullPolicy: always}}", "/manager/image/pullPolicy", notOneOf},
		{"manager: {args: --leader-elect}", "/manager/args", gotString},
		{"agent: {githubAppHosts: ghe.example.org}", "/agent/githubAppHosts", "got string, want"},
		{"agent: {githubAppHosts: [5]}", atHost, gotNumber},
		// An entry with a comma would become two in the variable of the operator, and so would let in every host when one is '*'.
		{"agent: {githubAppHosts: ['a.example.org,*']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['ghe.example.org/']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['https://ghe.example.org']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['*.example.org']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['ghe.example.org:99999']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['example.org']}", atHost, notDigits},
		{"agent: {githubAppHosts: ['ghe']}", atHost, notDigits},
		{"manager: {args: [--leader-elect, 5]}", "/manager/args/1", gotNumber},
		{"manager: {nodeSelector: disk}", "/manager/nodeSelector", gotString},
		{"manager: {resources: [cpu]}", "/manager/resources", "got array, want"},
		{"manager: {tolerations: {key: a}}", "/manager/tolerations", "got object, want"},
		{"manager: {imagePullSecrets: [name]}", "/manager/imagePullSecrets/0", gotString},
		{"manager: {pod: labels}", "/manager/pod", "got 6, want 0"},
		{"rbac: {namespaces: apps}", "/rbac/namespaces", gotString},
		{"nameOverride: [a]", "/nameOverride", "got array, want"},
		{"serviceAccount: {name: 5}", "/serviceAccount/name", gotNumber},
		{"crd: false", "/crd", "got boolean, want"},

		// A mistyped alert would leave the wait as it was, and a waiting time that Prometheus does not read would be refused
		// by the API server only, at the end of an upgrade.
		{"prometheus: {rules: {for: {TreebindNotSynced: 5m}}}", "/prometheus/rules/for", "'TreebindNotSynced' not allowed"},
		{"prometheus: {rules: {for: {TreebindNotInSync: 10 minutes}}}", "/prometheus/rules/for/TreebindNotInSync", notDigits},
		{"prometheus: {rules: {for: {TreebindNeedsAPerson: 0}}}", "/prometheus/rules/for/TreebindNeedsAPerson", gotNumber},
		{`prometheus: {rules: {enabled: "false"}}`, "/prometheus/rules/enabled", notOneOf},
		{"prometheus: {rules: {alertLabels: {tier: 1}}}", "/prometheus/rules/alertLabels/tier", gotNumber},
		{`grafana: {dashboard: {enabled: "false"}}`, "/grafana/dashboard/enabled", notOneOf},

		// The operator takes true or false, and the chart would write false for every other word.
		{`agent: {arbitraryUserID: "yes"}`, atArbitraryUserID, notOneOf},
		{`agent: {arbitraryUserID: "True"}`, atArbitraryUserID, notOneOf},
		{"agent: {arbitraryUserID: 1}", atArbitraryUserID, notOneOf},

		{"manager: {replicas: -1}", atReplicas, belowMinimum},
		{"manager: {terminationGracePeriodSeconds: -1}", "/manager/terminationGracePeriodSeconds", belowMinimum},
		{"manager: {podDisruptionBudget: {maxUnavailable: -1}}", "/manager/podDisruptionBudget/maxUnavailable", belowMinimum},
		{"manager: {healthProbe: {port: 0}}", atHealthPort, belowMinimum},
		{"metrics: {port: -5}", atMetricsPort, belowMinimum},
		{`metrics: {port: "0"}`, atMetricsPort, notDigits},
		{`metrics: {port: ""}`, atMetricsPort, notDigits},
		{`manager: {healthProbe: {port: ""}}`, atHealthPort, notDigits},
		{"webhook: {port: -1}", "/webhook/port", belowMinimum},
		{"receiver: {port: 0}", atReceiverPort, belowMinimum},
		{`receiver: {port: "0"}`, atReceiverPort, notDigits},
		{`receiver: {port: "08082"}`, atReceiverPort, notDigits},
		{`receiver: {port: "65536"}`, atReceiverPort, notDigits},
		{"receiver: {port: 65536}", atReceiverPort, aboveMaximum},
		{"receiver: {allowFrom: {key: a}}", "/receiver/allowFrom", "got object, want"},

		// Helm takes a key that is set to null away, and a template cannot do without these.
		{"manager: null", "", "missing property 'manager'"},
		{"rbac: null", "", "missing property 'rbac'"},
		{"serviceAccount: null", "", "missing property 'serviceAccount'"},
		{"crd: null", "", "missing property 'crd'"},
		{"metrics: null", "", "missing property 'metrics'"},
		{"prometheus: null", "", "missing property 'prometheus'"},
		{"networkPolicy: null", "", "missing property 'networkPolicy'"},
		{"rbac: {volumeRead: null}", atRBAC, "missing property 'volumeRead'"},
		{"rbac: {helpers: null}", atRBAC, "missing property 'helpers'"},
		{"agent: null", "", "missing property 'agent'"},
		{"agent: {image: null}", "/agent", missingImage},
		{"agent: {image: {repository: null}}", "/agent/image", "missing property 'repository'"},
		{"manager: {image: null}", atManager, missingImage},
		{"manager: {healthProbe: null}", atManager, "missing property 'healthProbe'"},
		{"manager: {healthProbe: {port: null}}", "/manager/healthProbe", "missing property 'port'"},
		{"manager: {podDisruptionBudget: null}", atManager, "missing property 'podDisruptionBudget'"},
		{"manager: {enabled: null, image: null}", atManager, missingImage},
		{"metrics: {port: null}", "/metrics", "missing property 'port'"},
		{"{prometheus: {enabled: true}, certManager: null}", "", "missing property 'certManager'"},
	} {
		t.Run(test.values, func(t *testing.T) {
			_, said, err := helmTemplateText(t, test.values)
			refusedBySchema(t, said, err, test.at, test.says)
		})
	}
}

func TestRealHelmLintRefusesAMistypedKey(t *testing.T) {
	helmBinary(t)
	stdout, said, err := runHelm(t, "lint", chartDirectory(t), "--strict", "--set", "manager.replica=1")
	if err == nil || !strings.Contains(stdout+said, "additional properties 'replica' not allowed") {
		t.Errorf("helm lint = %v, want it to fail on the key replica:\n%s%s", err, stdout, said)
	}
}

// documentedFlags are the values that the pages, the scripts and the workflows of the repository set.
func documentedFlags() map[string][]string {
	set := func(values ...string) []string {
		args := make([]string, 0, 2*len(values))
		for _, value := range values {
			args = append(args, "--set", value)
		}
		return args
	}
	return map[string][]string{
		"no flags":                                                        nil,
		"images (development.md)":                                         set("manager.image.repository=localhost/op", "manager.image.tag=dev", "agent.image.repository=localhost/ag", "agent.image.tag=dev"),
		"digests (the README of the chart)":                               set("manager.image.repository=example.com/op@sha256:aa", "agent.image.repository=example.com/ag@sha256:bb"),
		"one replica (operator-replicas.md)":                              set("manager.replicas=1"),
		"namespaces (rbac.md)":                                            set("rbac.namespaced=true", "rbac.namespaces={apps,tools}"),
		"the volume role (rbac.md)":                                       set("rbac.volumeRead.enabled=true"),
		"any user ID (pod-security.md)":                                   set("agent.arbitraryUserID=true"),
		"GitHub Enterprise Server hosts (credentials.md)":                 set("agent.githubAppHosts={ghe.example.org,other.example.org:8443}"),
		"sync pods replaced at a time (agent-status.md, test-upgrade.sh)": set("agent.maxUnavailable=2"),
		"the table of the README of the chart": set("crd.keep=false", "metrics.secure=false", "metrics.port=8080",
			"prometheus.enabled=true", "networkPolicy.enabled=true"),
		"the rules and the dashboard (metrics-and-events.md)": set("prometheus.rules.enabled=true",
			"grafana.dashboard.enabled=true"),
		"the helper roles":                      set("rbac.helpers.enabled=true"),
		"the aggregated helper roles (rbac.md)": set("rbac.helpers.enabled=true", "rbac.helpers.aggregate=true"),
		// --set reads a number and a boolean where a name or a string is meant.
		"names that read as a number or a boolean": set("rbac.namespaced=true", "rbac.namespaces={123,true}"),
		"numbers and the switch of the agent as strings": {flagSetString, "manager.replicas=1", flagSetString, "metrics.port=8443",
			flagSetString, "agent.arbitraryUserID=true"},
	}
}

func TestRealHelmTakesTheFlagsThatTheRepositoryUses(t *testing.T) {
	helmBinary(t)
	for name, args := range documentedFlags() {
		t.Run(name, func(t *testing.T) {
			if _, said, err := helmTemplateText(t, "", args...); err != nil {
				t.Errorf("helm template %q failed: %v\n%s", args, err, said)
			}
		})
	}
}

// helm upgrade --reuse-values renders the new chart with the values of the release before in place of its own
// values.yaml, so they lack what is new, and they have to pass.
func TestRealHelmTakesTheValuesOfTheReleaseBeforeAsHelmUpgradeReuseValuesGivesThem(t *testing.T) {
	helmBinary(t)
	chart := t.TempDir()
	if err := os.CopyFS(chart, os.DirFS(chartDirectory(t))); err != nil {
		t.Fatal(err)
	}
	released := readRepoFile(t, "internal", "controller", "testdata", "values-0.0.1-alpha.5.yaml")
	if err := os.WriteFile(filepath.Join(chart, "values.yaml"), []byte(released), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range documentedFlags() {
		t.Run(name, func(t *testing.T) {
			if _, said, err := helmTemplateChart(t, chart, "", args...); err != nil {
				t.Errorf("helm template %q with the values of the release before failed: %v\n%s", args, err, said)
			}
		})
	}
}

// Every value here renders without a schema too: the templates take null and the empty string for a value that is not
// set, and write a number the same whether it came as a number or as a string.
func TestRealHelmTakesTheValuesThatTheTemplatesAllow(t *testing.T) {
	helmBinary(t)
	for name, values := range map[string]string{
		"empty strings": `
nameOverride: ""
fullnameOverride: ""
manager: {image: {tag: "", pullPolicy: ""}, priorityClassName: "", replicas: "", terminationGracePeriodSeconds: ""}
agent: {image: {tag: ""}, maxUnavailable: ""}
serviceAccount: {name: ""}
rbac: {namespaced: true, namespaces: ""}`,
		"nulls": `
nameOverride: null
fullnameOverride: null
manager:
  enabled: null
  image: {repository: null, tag: null, pullPolicy: null}
  args: null
  replicas: 1
  imagePullSecrets: null
  podSecurityContext: null
  securityContext: null
  resources: null
  affinity: null
  nodeSelector: null
  tolerations: null
  strategy: null
  podDisruptionBudget: {enabled: null, maxUnavailable: null}
  priorityClassName: null
  topologySpreadConstraints: null
  terminationGracePeriodSeconds: null
  labels: null
  annotations: null
  pod: null
  extraVolumes: null
  extraVolumeMounts: null
agent: {image: {tag: null}, arbitraryUserID: null, maxUnavailable: null, githubAppHosts: null}
rbac: {namespaced: null, namespaces: null}
serviceAccount: {name: null, annotations: null, labels: null}
crd: {enabled: null, keep: null}
metrics: {enabled: null, secure: null}
certManager: null
webhook: null
receiver: {enabled: null, port: null, allowFrom: null}
prometheus: {enabled: null, labels: null, annotations: null, rules: null}
grafana: null
networkPolicy: {enabled: null}
global: null`,
		"nulls in the rules and the dashboard switched on": `
prometheus: {rules: {enabled: true, labels: null, annotations: null, alertLabels: null,
  for: {TreebindNotInSync: null, TreebindNeedsAPerson: null}}}
grafana: {dashboard: {enabled: true, labels: null, annotations: null}}`,
		"empty values for what is passed through": `
manager: {imagePullSecrets: "", podSecurityContext: "", securityContext: "", resources: "", affinity: [], nodeSelector: "",
  tolerations: {}, strategy: "", topologySpreadConstraints: "", labels: "", annotations: "", pod: "", extraVolumes: "",
  extraVolumeMounts: ""}
serviceAccount: {annotations: "", labels: ""}
prometheus: {enabled: true, labels: "", annotations: "", rules: {enabled: true, labels: "", annotations: "", alertLabels: ""}}
grafana: {dashboard: {enabled: true, labels: "", annotations: ""}}`,
		"empty switches": `
metrics: {secure: ""}
prometheus: {enabled: ""}`,
		"a budget in percent": `manager: {podDisruptionBudget: {maxUnavailable: 25%}, terminationGracePeriodSeconds: "30"}`,
		"zeros":               `manager: {replicas: 0, terminationGracePeriodSeconds: 0, podDisruptionBudget: {maxUnavailable: 0}}`,
		"the quoted forms of the switch of the agent": `agent: {arbitraryUserID: "false"}`,
		"nulls for what is switched off": `
manager: {enabled: false, image: null, healthProbe: null, podDisruptionBudget: null}
agent: null
metrics: {enabled: false, port: null}
certManager: null`,
		"an account of the user":                         `serviceAccount: {enabled: false, name: default}`,
		"no spread (operator-replicas.md)":               `manager: {topologySpreadConstraints: []}`,
		"a required spread (operator-replicas.md)":       requiredSpreadOnPage(t),
		"the global values of Helm":                      `global: {imageRegistry: example.com, anything: [1, {a: b}]}`,
		"the switch of a chart that depends on this one": `enabled: true`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, said, err := helmTemplateText(t, values); err != nil {
				t.Errorf("helm template failed: %v\n%s", err, said)
			}
		})
	}
}

// What the chart hands to Kubernetes as it is takes every key that Kubernetes takes, and one that it adds later.
func TestRealHelmPassesThroughEveryKeyOfWhatKubernetesReads(t *testing.T) {
	helmBinary(t)
	values := `
manager:
  labels: {app.example.com/part-of: marker-label}
  annotations: {example.com/note: marker-annotation}
  pod: {labels: {sidecar.istio.io/inject: "false"}, annotations: {example.com/pod: marker-pod}}
  nodeSelector: {kubernetes.io/os: marker-os}
  resources: {limits: {nvidia.com/gpu: 1}, claims: [{name: marker-claim}]}
  affinity: {nodeAffinity: {markerAffinity: {}}}
  tolerations: [{key: marker-toleration, operator: Exists, tolerationSeconds: 5}]
  podSecurityContext: {markerPodContext: 1}
  securityContext: {markerContext: 1}
  strategy: {markerStrategy: 1}
  topologySpreadConstraints: [{markerSpread: 1}]
  imagePullSecrets: [{name: marker-secret}]
  extraVolumes: [{name: marker-volume, emptyDir: {}}]
  extraVolumeMounts: [{name: marker-volume, mountPath: /marker-mount}]
serviceAccount: {labels: {example.com/sa: marker-sa-label}, annotations: {eks.amazonaws.com/role-arn: marker-role}}
prometheus: {enabled: true, labels: {release: marker-release}, annotations: {example.com/m: marker-monitor}}
`
	output, said, err := helmTemplateText(t, values)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	for _, written := range []string{
		"marker-label", "marker-annotation", "marker-pod", "marker-os", "nvidia.com/gpu", "marker-claim", "markerAffinity",
		"marker-toleration", "markerPodContext", "markerContext", "markerStrategy", "markerSpread", "marker-secret",
		"marker-volume", "/marker-mount", "marker-sa-label", "marker-role", "marker-release", "marker-monitor",
	} {
		if !strings.Contains(output, written) {
			t.Errorf("helm template did not write %s", written)
		}
	}
}

// A chart that depends on this one with condition: treebind.enabled hands that value, and global, to this chart.
func TestRealHelmTakesTheValuesThatAChartThatDependsOnThisOneHandsDown(t *testing.T) {
	helmBinary(t)
	parent := t.TempDir()
	chart := "apiVersion: v2\nname: parent\nversion: 0.1.0\ndependencies:\n" +
		"  - {name: treebind, version: 0.0.0-dev, condition: treebind.enabled}\n"
	if err := os.WriteFile(filepath.Join(parent, "Chart.yaml"), []byte(chart), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(parent, "charts", dirTreebind), os.DirFS(chartDirectory(t))); err != nil {
		t.Fatal(err)
	}
	output, said, err := helmTemplateChart(t, parent, "global: {team: a}\ntreebind: {enabled: true}\n")
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	if !strings.Contains(output, "kind: Deployment") {
		t.Errorf("the parent chart rendered no operator:\n%s", output)
	}
	_, said, err = helmTemplateChart(t, parent, "treebind: {replicaCount: 1}\n")
	refusedBySchema(t, said, err, "", "'replicaCount' not allowed")
}

// --set reads digits as a number and true as a boolean, and the template quotes the name of the priority class, so
// each of them is a name that the chart has always written.
func TestRealHelmTakesAPriorityClassNameThatReadsAsANumberOrABoolean(t *testing.T) {
	helmBinary(t)
	for _, name := range []string{"123", "true", "high"} {
		t.Run(name, func(t *testing.T) {
			output, said, err := helmTemplateText(t, "", "--set", "manager.priorityClassName="+name)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, said)
			}
			if want := `priorityClassName: "` + name + `"`; !strings.Contains(output, want) {
				t.Errorf("helm template did not write %s", want)
			}
		})
	}
	// The template takes both of these for no name, and renders without one.
	for _, name := range []string{"0", "false"} {
		if _, said, err := helmTemplateText(t, "", "--set", "manager.priorityClassName="+name); err != nil {
			t.Errorf("manager.priorityClassName=%s: %v\n%s", name, err, said)
		}
	}
}
