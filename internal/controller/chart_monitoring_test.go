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
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// The chart ships the alert rules of docs/metrics-and-events.md and a Grafana dashboard, both off by default. The rules are
// in a file of the chart and the dashboard is a JSON file of it, so that the tests that need no Helm can hold them to the
// page and to the metrics of the operator, also for a pull request that changes only a page.

const (
	// The files of the chart, and the templates that put them into objects. dirGrafana is the directory of the templates
	// of the dashboard.
	dirGrafana          = "grafana"
	chartRulesFile      = "rules/treebind.yaml"
	chartDashboardFile  = "dashboards/treebind.json"
	chartRuleTemplate   = "templates/prometheus/prometheus-rule.yaml"
	chartDashboardDir   = "templates/" + dirGrafana
	blockMonitoring     = "monitoring-values"
	kindPrometheusRule  = "PrometheusRule"
	kindConfigMap       = "ConfigMap"
	kindServiceMonitor  = "ServiceMonitor"
	datasourceType      = "prometheus"
	alertNotInSync      = "TreebindNotInSync"
	alertNeedsAPerson   = "TreebindNeedsAPerson"
	alertConflict       = "TreebindConflictNotResolved"
	dashboardUID        = "treebind"
	datasourceVariable  = "${datasource}"
	namespaceSelector   = `namespace=~"$namespace"`
	panelTypeRow        = "row"
	gridColumns         = 24
	dashboardLabel      = "grafana_dashboard"
	dashboardObjectName = "treebind-grafana-dashboard"
	ruleObjectName      = "treebind-prometheus-rule"
)

// chartFile is a file of the chart.
func chartFile(t *testing.T, path string) string {
	t.Helper()
	return readRepoFile(t, "charts", dirTreebind, path)
}

// parsed is the YAML, or the JSON, of the text.
func parsed(t *testing.T, where, text string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := yaml.Unmarshal([]byte(text), &object); err != nil {
		t.Fatalf("%s does not parse: %v", where, err)
	}
	return object
}

// ruleGroup is what these tests read of the groups of a rule file of Prometheus.
type ruleGroup struct {
	Name  string `json:"name"`
	Rules []struct {
		Alert       string            `json:"alert"`
		Expr        string            `json:"expr"`
		For         string            `json:"for"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"rules"`
}

// chartAlerts are the alerts of the rules of the chart, by their names.
func chartAlerts(t *testing.T) ruleGroup {
	t.Helper()
	var file struct {
		Groups []ruleGroup `json:"groups"`
	}
	if err := yaml.UnmarshalStrict([]byte(chartFile(t, chartRulesFile)), &file); err != nil {
		t.Fatalf("%s does not parse: %v", chartRulesFile, err)
	}
	if len(file.Groups) != 1 || len(file.Groups[0].Rules) == 0 {
		t.Fatalf("%s: want one group with rules, got %+v", chartRulesFile, file.Groups)
	}
	return file.Groups[0]
}

func TestTheRulesOfTheChartAreTheRuleOfThePage(t *testing.T) {
	page := parsed(t, "the PrometheusRule of the page", fencedIn(t, metricsPage, "tested", "prometheus-rule", "yaml"))
	chart := parsed(t, chartRulesFile, chartFile(t, chartRulesFile))
	if !reflect.DeepEqual(page["spec"], any(chart)) {
		want, _ := yaml.Marshal(page["spec"])
		got, _ := yaml.Marshal(chart)
		t.Errorf("the chart and the page hold different rules.\nchart:\n%s\npage:\n%s", got, want)
	}
}

// labelReference is a label that the text of an annotation reads.
var labelReference = regexp.MustCompile(`\$labels\.([A-Za-z_]+)`)

// labelsOf are the labels of the families that an expression names.
func labelsOf(expression string, exported map[string]exportedFamily) []string {
	var labels []string
	for _, name := range metricName.FindAllString(expression, -1) {
		labels = append(labels, exported[name].labels...)
	}
	return labels
}

func TestTheRulesOfTheChartUseMetricsLabelsAndValuesThatTheOperatorMakes(t *testing.T) {
	exported := exportedFamilies(t)
	for _, rule := range chartAlerts(t).Rules {
		checkExpression(t, "the alert "+rule.Alert, rule.Expr, exported)
		labels := labelsOf(rule.Expr, exported)
		for name, text := range rule.Annotations {
			for _, read := range labelReference.FindAllStringSubmatch(text, -1) {
				if !slices.Contains(labels, read[1]) {
					t.Errorf("the %s of %s reads the label %s, which no metric of its expression has", name, rule.Alert, read[1])
				}
			}
		}
	}
}

// Every alert has a waiting time among the values, with the one of the rule as its default, and no value is for an alert
// that is not there.
func TestTheValuesOfTheChartHaveAWaitingTimeForEveryAlert(t *testing.T) {
	var values struct {
		Prometheus struct {
			Rules struct {
				Enabled *bool             `json:"enabled"`
				For     map[string]string `json:"for"`
			} `json:"rules"`
		} `json:"prometheus"`
	}
	if err := yaml.Unmarshal([]byte(chartFile(t, "values.yaml")), &values); err != nil {
		t.Fatal(err)
	}
	if enabled := values.Prometheus.Rules.Enabled; enabled == nil || *enabled {
		t.Errorf("prometheus.rules.enabled is %v in values.yaml, want false", enabled)
	}
	want := map[string]string{}
	for _, rule := range chartAlerts(t).Rules {
		want[rule.Alert] = rule.For
	}
	if got := values.Prometheus.Rules.For; !maps.Equal(got, want) {
		t.Errorf("prometheus.rules.for is %v in values.yaml, the rules wait %v", got, want)
	}
	// And the schema names each alert, so that a mistyped name is refused and a new alert is not.
	schema := readChartSchema(t)
	for alert := range want {
		if why := schema.lacks("prometheus.rules.for." + alert); why != "" {
			t.Error(why)
		}
	}
}

// dashboardModel is what these tests read of the dashboard.
type dashboardModel struct {
	ID         *int             `json:"id"`
	Version    *int             `json:"version"`
	UID        string           `json:"uid"`
	Title      string           `json:"title"`
	Panels     []dashboardPanel `json:"panels"`
	Templating struct {
		List []dashboardVariable `json:"list"`
	} `json:"templating"`
}

type dashboardPanel struct {
	ID          int    `json:"id"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
	GridPos     struct {
		H, W, X, Y int
	} `json:"gridPos"`
	Datasource  *datasourceReference `json:"datasource"`
	FieldConfig struct {
		Defaults struct {
			Unit string `json:"unit"`
		} `json:"defaults"`
		Overrides []fieldOverride `json:"overrides"`
	} `json:"fieldConfig"`
	Targets []struct {
		Expr         string               `json:"expr"`
		LegendFormat string               `json:"legendFormat"`
		Datasource   *datasourceReference `json:"datasource"`
	} `json:"targets"`
	Transformations []struct {
		ID      string `json:"id"`
		Options struct {
			Include struct {
				Names []string `json:"names"`
			} `json:"include"`
		} `json:"options"`
	} `json:"transformations"`
	// Panels are those of a collapsed row, which this dashboard does not have: the tests would not see them.
	Panels []dashboardPanel `json:"panels"`
}

// fieldOverride is what a panel changes for the series that the matcher selects. Grafana applies them in order, so a later one wins.
type fieldOverride struct {
	Matcher struct {
		ID      string `json:"id"`
		Options any    `json:"options"`
	} `json:"matcher"`
	Properties []struct {
		ID    string `json:"id"`
		Value any    `json:"value"`
	} `json:"properties"`
}

type datasourceReference struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type dashboardVariable struct {
	Name       string               `json:"name"`
	Type       string               `json:"type"`
	Query      any                  `json:"query"`
	Definition string               `json:"definition"`
	Datasource *datasourceReference `json:"datasource"`
}

func readDashboard(t *testing.T) dashboardModel {
	t.Helper()
	var model dashboardModel
	if err := json.Unmarshal([]byte(chartFile(t, chartDashboardFile)), &model); err != nil {
		t.Fatalf("%s is not valid JSON: %v", chartDashboardFile, err)
	}
	if len(model.Panels) == 0 {
		t.Fatalf("%s has no panels", chartDashboardFile)
	}
	return model
}

// queryPanels are the panels of the dashboard that are not the titles of rows.
func queryPanels(t *testing.T) []dashboardPanel {
	t.Helper()
	var panels []dashboardPanel
	for _, panel := range readDashboard(t).Panels {
		if panel.Type != panelTypeRow {
			panels = append(panels, panel)
		}
	}
	if len(panels) == 0 {
		t.Fatalf("%s has no panel with a query", chartDashboardFile)
	}
	return panels
}

func TestTheDashboardHasUniquePanelIdsAndNoOverlappingPanels(t *testing.T) {
	ids := map[int]string{}
	panels := readDashboard(t).Panels
	for i, panel := range panels {
		if other, taken := ids[panel.ID]; taken || panel.ID <= 0 {
			t.Errorf("%q has the id %d, which %q has too or which is no id", panel.Title, panel.ID, other)
		}
		ids[panel.ID] = panel.Title
		if len(panel.Panels) > 0 {
			t.Errorf("the row %q holds panels of its own, which these tests do not read", panel.Title)
		}
		at := panel.GridPos
		if at.W <= 0 || at.H <= 0 || at.X < 0 || at.Y < 0 || at.X+at.W > gridColumns {
			t.Errorf("%q is at %+v, which is not in the %d columns of the grid", panel.Title, at, gridColumns)
		}
		for _, other := range panels[i+1:] {
			b := other.GridPos
			if at.X < b.X+b.W && b.X < at.X+at.W && at.Y < b.Y+b.H && b.Y < at.Y+at.H {
				t.Errorf("%q and %q overlap", panel.Title, other.Title)
			}
		}
	}
}

func TestEveryPanelOfTheDashboardHasATitleADescriptionAndAUnit(t *testing.T) {
	titles := map[string]bool{}
	for _, panel := range queryPanels(t) {
		if panel.Title == "" || titles[panel.Title] {
			t.Errorf("the panel %d has no title of its own: %q", panel.ID, panel.Title)
		}
		titles[panel.Title] = true
		if panel.Description == "" {
			t.Errorf("%q has no description", panel.Title)
		}
		if panel.FieldConfig.Defaults.Unit == "" {
			t.Errorf("%q has no unit", panel.Title)
		}
	}
}

// uidsOf are the values of every key "uid" of a JSON value.
func uidsOf(value any) []string {
	var found []string
	switch node := value.(type) {
	case map[string]any:
		for key, inner := range node {
			if text, ok := inner.(string); ok && key == "uid" {
				found = append(found, text)
				continue
			}
			found = append(found, uidsOf(inner)...)
		}
	case []any:
		for _, inner := range node {
			found = append(found, uidsOf(inner)...)
		}
	}
	return found
}

// The dashboard goes into any Grafana: its datasource is a variable, it has no id that a Grafana gave it, and its uid
// stays, so that a link to it holds across upgrades.
func TestTheDashboardNamesNoDatasourceAndNoIdOfOneGrafana(t *testing.T) {
	model := readDashboard(t)
	if model.UID != dashboardUID || model.Title == "" {
		t.Errorf("uid %q and title %q, want the uid %q and a title", model.UID, model.Title, dashboardUID)
	}
	if model.ID != nil || model.Version != nil {
		t.Errorf("the dashboard has the id %v and the version %v of a Grafana", model.ID, model.Version)
	}
	for _, uid := range uidsOf(parsed(t, chartDashboardFile, chartFile(t, chartDashboardFile))) {
		if uid != dashboardUID && uid != datasourceVariable {
			t.Errorf("the dashboard names the datasource %q, want the variable %s", uid, datasourceVariable)
		}
	}
	if raw := chartFile(t, chartDashboardFile); strings.Contains(raw, "__inputs") {
		t.Error("the dashboard has __inputs, which only an import by hand fills in")
	}

	variable := datasourceReference{Type: datasourceType, UID: datasourceVariable}
	for _, panel := range queryPanels(t) {
		if panel.Datasource == nil || *panel.Datasource != variable {
			t.Errorf("%q has the datasource %+v, want %+v", panel.Title, panel.Datasource, variable)
		}
		if len(panel.Targets) == 0 {
			t.Errorf("%q has no query", panel.Title)
		}
		for _, target := range panel.Targets {
			if target.Datasource == nil || *target.Datasource != variable {
				t.Errorf("a query of %q has the datasource %+v, want %+v", panel.Title, target.Datasource, variable)
			}
		}
	}

	variables := map[string]dashboardVariable{}
	for _, v := range model.Templating.List {
		variables[v.Name] = v
	}
	if v := variables["datasource"]; v.Type != "datasource" || v.Query != any(datasourceType) {
		t.Errorf("the variable datasource is %+v, want one of the datasources of type prometheus", v)
	}
	v := variables["namespace"]
	if v.Type != "query" || v.Datasource == nil || *v.Datasource != variable {
		t.Errorf("the variable namespace is %+v, want a query of the datasource", v)
	}
	// The list of namespaces is asked of a metric that the operator exports, by a label that the metric has.
	list := regexp.MustCompile(`^label_values\(([a-z_]+), ([a-z_]+)\)$`).FindStringSubmatch(v.Definition)
	if list == nil || !slices.Contains(exportedFamilies(t)[list[1]].labels, list[2]) || list[2] != labelNamespace {
		t.Errorf("the namespaces are listed by %q", v.Definition)
	}
	// Grafana runs the query and shows the definition.
	if query, _ := v.Query.(map[string]any); query["query"] != v.Definition {
		t.Errorf("the variable asks %v and says %q", v.Query, v.Definition)
	}
}

// legendLabel is a label that the legend of a query names.
var legendLabel = regexp.MustCompile(`\{\{\s*([A-Za-z_]+)\s*\}\}`)

func TestTheDashboardUsesMetricsLabelsAndValuesThatTheOperatorMakes(t *testing.T) {
	exported := exportedFamilies(t)
	for _, panel := range queryPanels(t) {
		var labels []string
		for _, target := range panel.Targets {
			checkExpression(t, panel.Title, target.Expr, exported)
			has := labelsOf(target.Expr, exported)
			labels = append(labels, has...)
			// A query that groups has only the labels that it groups by.
			if groups := grouping.FindStringSubmatch(target.Expr); groups != nil {
				has = strings.Split(strings.ReplaceAll(groups[1], " ", ""), ",")
			}
			for _, named := range legendLabel.FindAllStringSubmatch(target.LegendFormat, -1) {
				if !slices.Contains(has, named[1]) {
					t.Errorf("%q: the legend names %s, which the query does not give", panel.Title, named[1])
				}
			}
		}
		// The columns of a table are labels of its metrics.
		for _, transformation := range panel.Transformations {
			for _, column := range transformation.Options.Include.Names {
				if !slices.Contains(labels, column) {
					t.Errorf("%q: the column %s is no label of the metrics of the panel", panel.Title, column)
				}
			}
		}
	}
}

// The variable namespace selects in every query of a metric that has the label.
func TestEveryQueryOfTheDashboardFollowsTheNamespaceVariable(t *testing.T) {
	exported := exportedFamilies(t)
	for _, panel := range queryPanels(t) {
		for _, target := range panel.Targets {
			for _, at := range metricName.FindAllStringIndex(target.Expr, -1) {
				name, rest := target.Expr[at[0]:at[1]], target.Expr[at[1]:]
				if !slices.Contains(exported[name].labels, labelNamespace) {
					continue
				}
				matchers, _, closed := strings.Cut(rest, "}")
				if !strings.HasPrefix(rest, "{") || !closed || !strings.Contains(matchers, namespaceSelector) {
					t.Errorf("%q: %s is not selected by %s in %q", panel.Title, name, namespaceSelector, target.Expr)
				}
			}
		}
	}
}

// A release that adds a metric or a condition gives the dashboard a panel for it.
func TestTheDashboardShowsEveryMetricAndEveryConditionByReason(t *testing.T) {
	var expressions []string
	for _, panel := range queryPanels(t) {
		for _, target := range panel.Targets {
			expressions = append(expressions, target.Expr)
		}
	}
	used := metricName.FindAllString(strings.Join(expressions, " "), -1)
	for _, name := range slices.Sorted(maps.Keys(exportedFamilies(t))) {
		if !slices.Contains(used, name) {
			t.Errorf("no panel shows %s", name)
		}
	}
	for _, condition := range knownValues()[labelCondition] {
		want := fmt.Sprintf(`sum by (status, reason) (%s{%s, %s="%s"})`, metricCondition, namespaceSelector,
			labelCondition, condition)
		if !slices.Contains(expressions, want) {
			t.Errorf("no panel shows the condition %s by reason: %s", condition, want)
		}
	}
}

// The colors that Grafana hands out go by the order of the series, which draws a sync that failed in green. The panel of a condition
// says the color of each status, and only the status that is the good one is green.
func TestTheDashboardDrawsOnlyTheGoodStatusOfAConditionInGreen(t *testing.T) {
	goodIsFalse := []string{
		treebindv1alpha1.ConditionConflict, treebindv1alpha1.ConditionFilesLeftOut, treebindv1alpha1.ConditionVolumeRoomLow,
		treebindv1alpha1.ConditionAgentUnreachable, treebindv1alpha1.ConditionPullsDelayed, treebindv1alpha1.ConditionHookFailed,
	}
	checked := 0
	for _, panel := range queryPanels(t) {
		if panel.Type != "timeseries" || !slices.Contains(knownValues()[labelCondition], panel.Title) {
			continue
		}
		checked++
		good := string(metav1.ConditionTrue)
		if slices.Contains(goodIsFalse, panel.Title) {
			good = string(metav1.ConditionFalse)
		}
		colors := map[any]any{}
		for _, override := range panel.FieldConfig.Overrides {
			for _, property := range override.Properties {
				if color, ok := property.Value.(map[string]any); ok && property.ID == "color" && override.Matcher.ID == "byRegexp" {
					colors[override.Matcher.Options] = color["fixedColor"]
				}
			}
		}
		for _, status := range []metav1.ConditionStatus{metav1.ConditionTrue, metav1.ConditionFalse, metav1.ConditionUnknown} {
			// Between slashes, as Grafana reads a pattern: without them it is one of the whole name, and matches none.
			color := colors["/^"+string(status)+" /"]
			if color == nil || (color == "green") != (string(status) == good) {
				t.Errorf("the panel %s draws the status %s in the color %v", panel.Title, status, color)
			}
		}
	}
	if want := len(knownValues()[labelCondition]); checked != want {
		t.Errorf("%d panels have the name of a condition, want %d, one for each", checked, want)
	}
}

// A Treebind that someone suspended is not one that needs attention: it is counted by a panel of its own, which is never red, and
// not by the panels of what is wrong. One whose sync pod does not go away is still counted there, as Suspending.
func TestTheDashboardCountsASuspendedTreebindApart(t *testing.T) {
	const suspendedPanel = "Suspended"
	left := map[string]bool{"Not ready": false, "Not synced": false, "What is wrong, and why": false}
	counted := false
	for _, panel := range queryPanels(t) {
		for _, target := range panel.Targets {
			if _, ok := left[panel.Title]; ok {
				// Of each metric that a sync that is not known can be in.
				wanted := strings.Count(target.Expr, `status!="True"`)
				left[panel.Title] = wanted > 0 &&
					strings.Count(target.Expr, `status!="True", reason!="`+treebindv1alpha1.ReasonSuspended+`"`) == wanted
			}
		}
		if panel.Title == suspendedPanel {
			counted = strings.Contains(panel.Targets[0].Expr, `condition="Ready", reason="`+treebindv1alpha1.ReasonSuspended+`"`)
		}
		if !slices.Contains(knownValues()[labelCondition], panel.Title) || panel.Title == treebindv1alpha1.ConditionSpecSupported {
			continue
		}
		neutral := slices.ContainsFunc(panel.FieldConfig.Overrides, func(override fieldOverride) bool {
			return override.Matcher.Options == "/ "+treebindv1alpha1.ReasonSuspended+"$/"
		})
		if !neutral {
			t.Errorf("the panel %s has no color of its own for a Treebind that is suspended", panel.Title)
		}
	}
	for title, out := range left {
		if !out {
			t.Errorf("the panel %q counts a Treebind that is suspended", title)
		}
	}
	if !counted {
		t.Errorf("no panel %q counts the Treebinds that are suspended", suspendedPanel)
	}
}

// The panel of what has not synced counts what the alert alerts on.
func TestTheDashboardCountsAsNotInSyncWhatTheAlertAlertsOn(t *testing.T) {
	var alert string
	for _, rule := range chartAlerts(t).Rules {
		if rule.Alert == alertNotInSync {
			alert = rule.Expr
		}
	}
	want := "count(" + alert + ") or vector(0)"
	for _, panel := range queryPanels(t) {
		for _, target := range panel.Targets {
			if strings.ReplaceAll(target.Expr, "{"+namespaceSelector+"}", "") == want {
				return
			}
		}
	}
	t.Errorf("no panel counts %s", want)
}

// renderedObjectsOfKind are the objects of the kind in the output of helm template, as they were written.
func renderedObjectsOfKind(t *testing.T, output, kind string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, document := range helmDocuments(output) {
		if object := parsed(t, "a document of helm template", document); object["kind"] == kind {
			found = append(found, object)
		}
	}
	return found
}

// theObject renders the chart with the values and returns the one object of the kind.
func theObject(t *testing.T, values, kind string) map[string]any {
	t.Helper()
	output, said, err := helmTemplateText(t, values)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	found := renderedObjectsOfKind(t, output, kind)
	if len(found) != 1 {
		t.Fatalf("helm template made %d objects of the kind %s, want 1", len(found), kind)
	}
	return found[0]
}

// stringMap is the map at the keys of the object, with string values, and empty when there is none.
func stringMap(t *testing.T, object map[string]any, keys ...string) map[string]string {
	t.Helper()
	var at any = object
	for _, key := range keys {
		inner, _ := at.(map[string]any)
		at = inner[key]
	}
	made := map[string]string{}
	inner, _ := at.(map[string]any)
	for key, value := range inner {
		text, ok := value.(string)
		if !ok {
			t.Errorf("%s.%s is %T %v, and Kubernetes takes a string", strings.Join(keys, "."), key, value, value)
		}
		made[key] = text
	}
	return made
}

// Neither is on by default, and the default install is, byte for byte, the one of a chart without the two.
func TestRealHelmRendersTheSameByDefaultAsAChartWithoutTheRulesAndTheDashboard(t *testing.T) {
	helmBinary(t)
	without := t.TempDir()
	if err := os.CopyFS(without, os.DirFS(chartDirectory(t))); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{chartRuleTemplate, chartDashboardDir} {
		if _, err := os.Stat(filepath.Join(without, path)); err != nil {
			t.Fatalf("the chart has no %s: %v", path, err)
		}
		if err := os.RemoveAll(filepath.Join(without, path)); err != nil {
			t.Fatal(err)
		}
	}
	want, said, err := helmTemplateChart(t, without, "")
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	got, said, err := helmTemplateText(t, "")
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	if got != want {
		t.Errorf("the defaults render something of the rules or the dashboard:\n%s", got)
	}
}

func TestRealHelmMakesThePrometheusRuleOfThePage(t *testing.T) {
	helmBinary(t)
	rule := theObject(t, "prometheus: {rules: {enabled: true}}", kindPrometheusRule)
	page := parsed(t, "the PrometheusRule of the page", fencedIn(t, metricsPage, "tested", "prometheus-rule", "yaml"))
	if !reflect.DeepEqual(rule["spec"], page["spec"]) {
		got, _ := yaml.Marshal(rule["spec"])
		want, _ := yaml.Marshal(page["spec"])
		t.Errorf("the chart makes other rules than the page shows.\nchart:\n%s\npage:\n%s", got, want)
	}
	if rule["apiVersion"] != page["apiVersion"] {
		t.Errorf("apiVersion %v, the page has %v", rule["apiVersion"], page["apiVersion"])
	}
	metadata := rule["metadata"].(map[string]any)
	if metadata["name"] != ruleObjectName || metadata["namespace"] != releaseNamespace || metadata["annotations"] != nil {
		t.Errorf("metadata = %v, want %s in %s with no annotations", metadata, ruleObjectName, releaseNamespace)
	}
	labels := stringMap(t, rule, "metadata", "labels")
	if labels["app.kubernetes.io/name"] != dirTreebind || labels["app.kubernetes.io/instance"] != releaseName {
		t.Errorf("labels = %v, want the labels of the objects of the chart", labels)
	}
}

// alertsOfRule are the rules of a rendered PrometheusRule, by the name of the alert.
func alertsOfRule(t *testing.T, object map[string]any) map[string]map[string]any {
	t.Helper()
	made := map[string]map[string]any{}
	for _, group := range object["spec"].(map[string]any)["groups"].([]any) {
		for _, rule := range group.(map[string]any)["rules"].([]any) {
			made[rule.(map[string]any)["alert"].(string)] = rule.(map[string]any)
		}
	}
	return made
}

func TestRealHelmGivesThePrometheusRuleItsValues(t *testing.T) {
	helmBinary(t)
	t.Run("labels and annotations of the object", func(t *testing.T) {
		rule := theObject(t, `prometheus: {rules: {enabled: true, labels: {release: monitoring, app.kubernetes.io/name: other},
  annotations: {example.com/note: kept}}}`, kindPrometheusRule)
		labels := stringMap(t, rule, "metadata", "labels")
		if labels["release"] != "monitoring" || labels["app.kubernetes.io/name"] != dirTreebind {
			t.Errorf("labels = %v, want release: monitoring, and the labels of the chart as they are", labels)
		}
		if got := stringMap(t, rule, "metadata", "annotations")["example.com/note"]; got != "kept" {
			t.Errorf("the annotation is %q", got)
		}
		// The labels of the ServiceMonitor are its own.
		if got := stringMap(t, theObject(t, "prometheus: {labels: {release: other}, rules: {enabled: true}}",
			kindPrometheusRule), "metadata", "labels"); got["release"] != "" {
			t.Errorf("the rule has the labels of the ServiceMonitor: %v", got)
		}
	})

	t.Run("labels of the alerts", func(t *testing.T) {
		alerts := alertsOfRule(t, theObject(t, "prometheus: {rules: {enabled: true, alertLabels: {team: platform}}}",
			kindPrometheusRule))
		if len(alerts) != 3 {
			t.Fatalf("%d alerts", len(alerts))
		}
		for name, alert := range alerts {
			want := map[string]string{"severity": "warning", testLabelKey: "platform"}
			if got := stringMap(t, alert, "labels"); !maps.Equal(got, want) {
				t.Errorf("%s has the labels %v, want %v", name, got, want)
			}
		}
		for name, alert := range alertsOfRule(t, theObject(t,
			"prometheus: {rules: {enabled: true, alertLabels: {severity: critical}}}", kindPrometheusRule)) {
			if got := stringMap(t, alert, "labels")["severity"]; got != "critical" {
				t.Errorf("%s has the severity %q, want the one of the values", name, got)
			}
		}
	})

	for name, test := range map[string]struct {
		rules string
		want  map[string]any
	}{
		"as it comes": {
			rules: "{enabled: true}",
			want:  map[string]any{alertNotInSync: nil, alertNeedsAPerson: "5m", alertConflict: "5m"},
		},
		"a waiting time for each": {
			rules: "{enabled: true, for: {TreebindNotInSync: 15m, TreebindNeedsAPerson: 1h30m, TreebindConflictNotResolved: 2d}}",
			want:  map[string]any{alertNotInSync: "15m", alertNeedsAPerson: "1h30m", alertConflict: "2d"},
		},
		"no wait for one of them": {
			rules: "{enabled: true, for: {TreebindNeedsAPerson: 0s}}",
			want:  map[string]any{alertNotInSync: nil, alertNeedsAPerson: "0s", alertConflict: "5m"},
		},
		"empty words": {
			rules: `{enabled: true, for: {TreebindNeedsAPerson: "", TreebindConflictNotResolved: ""}}`,
			want:  map[string]any{alertNotInSync: nil, alertNeedsAPerson: "5m", alertConflict: "5m"},
		},
		// As helm upgrade --reuse-values gives the values of a release that had none of these.
		"no waiting times in the values": {
			rules: "{enabled: true, for: null}",
			want:  map[string]any{alertNotInSync: nil, alertNeedsAPerson: "5m", alertConflict: "5m"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			alerts := alertsOfRule(t, theObject(t, "prometheus: {rules: "+test.rules+"}", kindPrometheusRule))
			got := map[string]any{}
			for alert, rule := range alerts {
				got[alert] = rule["for"]
			}
			if !maps.Equal(got, test.want) {
				t.Errorf("the alerts wait %v, want %v", got, test.want)
			}
		})
	}
}

func TestRealHelmPutsTheDashboardOfTheChartInAConfigMap(t *testing.T) {
	helmBinary(t)
	configMap := theObject(t, "grafana: {dashboard: {enabled: true}}", kindConfigMap)
	metadata := configMap["metadata"].(map[string]any)
	if metadata["name"] != dashboardObjectName || metadata["namespace"] != releaseNamespace || metadata["annotations"] != nil {
		t.Errorf("metadata = %v, want %s in %s with no annotations", metadata, dashboardObjectName, releaseNamespace)
	}
	labels := stringMap(t, configMap, "metadata", "labels")
	if labels[dashboardLabel] != "1" || labels["app.kubernetes.io/name"] != dirTreebind {
		t.Errorf("labels = %v, want %s: \"1\" and the labels of the objects of the chart", labels, dashboardLabel)
	}
	data := stringMap(t, configMap, "data")
	if len(data) != 1 {
		t.Fatalf("the ConfigMap has %d entries", len(data))
	}
	got := parsed(t, "the dashboard of the ConfigMap", data["treebind.json"])
	if want := parsed(t, chartDashboardFile, chartFile(t, chartDashboardFile)); !reflect.DeepEqual(got, want) {
		t.Error("the ConfigMap does not hold the dashboard of the chart")
	}
	// Helm must not take the {{ }} of the legends for a template.
	if !strings.Contains(data["treebind.json"], "{{namespace}}/{{name}}") {
		t.Error("the legends of the dashboard lost their labels")
	}
}

func TestRealHelmGivesTheDashboardItsValues(t *testing.T) {
	helmBinary(t)
	const on = "grafana: {dashboard: {enabled: true, "
	for name, test := range map[string]struct {
		values      string
		args        []string
		labels      map[string]string
		annotations map[string]string
	}{
		"a label more": {
			values: on + "labels: {team: platform}}}",
			labels: map[string]string{dashboardLabel: "1", testLabelKey: "platform"},
		},
		"another value": {
			values: on + `labels: {grafana_dashboard: "yes"}}}`,
			labels: map[string]string{dashboardLabel: "yes"},
		},
		"another label in its place": {
			values: on + `labels: {grafana_dashboard: null, my_sidecar: load}}}`,
			labels: map[string]string{"my_sidecar": "load", dashboardLabel: ""},
		},
		// --set reads 1 as a number, and Kubernetes takes a string.
		"a number with --set": {
			args:   []string{"--set=grafana.dashboard.enabled=true,grafana.dashboard.labels.grafana_dashboard=2"},
			labels: map[string]string{dashboardLabel: "2"},
		},
		// As helm upgrade --reuse-values gives the values of a release that had none of these.
		"no labels in the values": {
			values: on + "labels: null}}",
			labels: map[string]string{dashboardLabel: "1"},
		},
		"a folder": {
			values:      on + "annotations: {grafana_folder: Treebind}}}",
			labels:      map[string]string{dashboardLabel: "1"},
			annotations: map[string]string{"grafana_folder": "Treebind"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			output, said, err := helmTemplateText(t, test.values, test.args...)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, said)
			}
			found := renderedObjectsOfKind(t, output, kindConfigMap)
			if len(found) != 1 {
				t.Fatalf("%d ConfigMaps", len(found))
			}
			labels := stringMap(t, found[0], "metadata", "labels")
			for key, want := range test.labels {
				if labels[key] != want {
					t.Errorf("the label %s is %q, want %q", key, labels[key], want)
				}
			}
			if got := stringMap(t, found[0], "metadata", "annotations"); !maps.Equal(got, test.annotations) {
				t.Errorf("annotations = %v, want %v", got, test.annotations)
			}
		})
	}
}

// The values that the page shows to switch both on are taken, and make what the page says.
func TestRealHelmTakesTheValuesThatTheMetricsPageShows(t *testing.T) {
	helmBinary(t)
	output, said, err := helmTemplateText(t, fencedIn(t, metricsPage, "tested", blockMonitoring, "yaml"))
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, said)
	}
	for _, kind := range []string{kindServiceMonitor, kindPrometheusRule, kindConfigMap} {
		if found := renderedObjectsOfKind(t, output, kind); len(found) != 1 {
			t.Errorf("the values of the page make %d objects of the kind %s, want 1", len(found), kind)
		}
	}
}
