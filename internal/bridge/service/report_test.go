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

package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/treebind/treebind/internal/bridge"
)

// reporting gives a report, its metrics, and what it logged since the last call of the function.
func reporting(t *testing.T) (*Report, *prometheus.Registry, func() string) {
	t.Helper()
	var out bytes.Buffer
	registry := prometheus.NewRegistry()
	log := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	return NewReport(registry, log), registry, func() string { defer out.Reset(); return out.String() }
}

func outcome(id string, do bridge.Do, why bridge.Why, err error) bridge.Outcome {
	return bridge.Outcome{Action: bridge.Action{ID: id, Do: do, Why: why}, Err: err}
}

func result(outcomes ...bridge.Outcome) bridge.Result { return bridge.Result{Outcomes: outcomes} }

func TestTheLogHasALineWhenSomethingChanged(t *testing.T) {
	r, _, logged := reporting(t)
	conflict := outcome("a", bridge.Conflict, bridge.BothChanged, nil)
	broken := outcome("b", bridge.Import, "", errors.New("no such credential"))
	for _, step := range []struct {
		what   string
		result bridge.Result
		err    error
		want   string
	}{
		{"before the first pass", bridge.Result{NotStarted: true}, nil,
			`level=WARN msg="there is no ledger yet: nothing is done until the agent or a person asks for the first pass"`},
		{"still before it", bridge.Result{NotStarted: true}, nil, ""},
		{"the first pass", bridge.Result{NewLedger: true, Outcomes: []bridge.Outcome{conflict, broken, outcome("c", bridge.Export, "", nil)}}, nil,
			`level=INFO msg="the passes go well"
level=INFO msg="there was no ledger to go on from: what differs on the two sides is in conflict"
level=WARN msg="not in step" action=conflict object=a why="changed on both sides"
level=WARN msg="not in step" action=import object=b why="no such credential"
level=INFO msg=written action=export object=c why=""`},
		{"the same again", result(conflict, broken), nil, ""},
		{"a file that moves", result(conflict, broken, outcome("d", bridge.Wait, bridge.FileMoving, nil)), nil, ""},
		{"another reason", result(conflict, outcome("b", bridge.Import, "", errors.New("it is archived"))), nil,
			`level=WARN msg="not in step" action=import object=b why="it is archived"`},
		{"a file of one that is not in step moves", result(outcome("a", bridge.Wait, bridge.FileMoving, nil), outcome("b", bridge.Wait, bridge.FileMoving, nil)), nil, ""},
		{"and rests", result(conflict, outcome("b", bridge.Import, "", errors.New("it is archived"))), nil, ""},
		{"a pass that fails", result(outcome("e", bridge.Conflict, bridge.CutOff, nil)), errors.New("no connection"),
			`level=WARN msg="the pass failed: no connection"
level=WARN msg="not in step" action=conflict object=e why="a call was cut off, and the application has neither the version from before nor the new one"`},
		{"it fails again", bridge.Result{NewLedger: true}, errors.New("no connection"), ""},
		{"all are in step", result(outcome("a", bridge.Import, bridge.Chosen, nil)), nil,
			`level=INFO msg="the passes go well"
level=INFO msg=written action=import object=a why="a person chose this side"
level=INFO msg="in step again" object=a
level=INFO msg="in step again" object=b
level=INFO msg="in step again" object=e`},
		{"nothing", bridge.Result{}, nil, ""},
		{"a reason with a long name of a file in it", result(outcome("a", bridge.Import, "", errors.New(strings.Repeat("long", 1000)))), nil,
			`level=WARN msg="not in step" action=import object=a why=` + strings.Repeat("long", 250) + "..."},
	} {
		r.After(step.result, step.err)
		if got := strings.TrimSpace(logged()); got != step.want {
			t.Errorf("%s: the log has\n%s\nwant\n%s", step.what, got, step.want)
		}
	}
}

// metric gives the lines of a metric, as Prometheus reads them.
func metric(registry *prometheus.Registry, name string) string {
	w := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	var out strings.Builder
	for line := range strings.Lines(w.Body.String()) {
		if strings.HasPrefix(line, name) {
			out.WriteString(line)
		}
	}
	return out.String()
}

func TestTheMetrics(t *testing.T) {
	r, registry, _ := reporting(t)
	expect := func(want, name string) {
		t.Helper()
		if got := metric(registry, name); got != want {
			t.Errorf("the metric is\n%s\nwant\n%s", got, want)
		}
	}
	const last = "treebind_bridge_last_pass_timestamp_seconds"
	passes := func(ok, failed, notStarted string) string {
		return `treebind_bridge_passes_total{result="failed"} ` + failed + `
treebind_bridge_passes_total{result="not_started"} ` + notStarted + `
treebind_bridge_passes_total{result="ok"} ` + ok + "\n"
	}
	expect(passes("0", "0", "0"), "treebind_bridge_passes_total")
	// An alert on a metric that is not there says nothing, so all are there before the first pass.
	if got := metric(registry, "treebind_bridge_objects_out_of_step"); strings.Count(got, "} 0\n") != len(reasons)+1 {
		t.Errorf("before the first pass there is\n%s", got)
	}
	r.After(bridge.Result{NotStarted: true}, nil)
	r.After(bridge.Result{}, errors.New("no connection"))
	expect(last+" 0\n", last)
	r.After(result(
		outcome("a", bridge.Conflict, bridge.BothChanged, nil), outcome("b", bridge.Conflict, bridge.BothChanged, nil),
		outcome("c", bridge.Hold, bridge.AppLost, nil), outcome("d", bridge.Import, "", errors.New("no")),
		outcome("e", bridge.Export, "", nil), outcome("f", bridge.Export, "", nil), outcome("g", bridge.Wait, bridge.FileMoving, nil),
		outcome("h", bridge.RemoveObject, "", nil)), nil)
	expect(passes("1", "1", "1"), "treebind_bridge_passes_total")
	expect(`treebind_bridge_writes_total{action="export"} 2
treebind_bridge_writes_total{action="import"} 0
treebind_bridge_writes_total{action="remove_file"} 0
treebind_bridge_writes_total{action="remove_object"} 1
`, "treebind_bridge_writes_total")
	open := func(both, lost, failed string) string {
		return `treebind_bridge_objects_out_of_step{reason="application_lost_all"} ` + lost + `
treebind_bridge_objects_out_of_step{reason="call_cut_off"} 0
treebind_bridge_objects_out_of_step{reason="changed_on_both_sides"} ` + both + `
treebind_bridge_objects_out_of_step{reason="directory_lost_all"} 0
treebind_bridge_objects_out_of_step{reason="failed"} ` + failed + `
treebind_bridge_objects_out_of_step{reason="kept_in_application"} 0
treebind_bridge_objects_out_of_step{reason="not_listed"} 0
treebind_bridge_objects_out_of_step{reason="removal_waits_for_agent"} 0
treebind_bridge_objects_out_of_step{reason="removed_in_application"} 0
treebind_bridge_objects_out_of_step{reason="removed_in_git"} 0
treebind_bridge_objects_out_of_step{reason="too_many_removals"} 0
treebind_bridge_objects_out_of_step{reason="unpublished_edit"} 0
`
	}
	expect(open("2", "1", "1"), "treebind_bridge_objects_out_of_step")
	if got := metric(registry, last); !strings.HasPrefix(got, last+" 1.") {
		t.Errorf("the time of the last pass is %s", got)
	}
	r.After(bridge.Result{}, errors.New("no connection"))
	expect(open("2", "1", "1"), "treebind_bridge_objects_out_of_step")
	// The file of one changed again, and that of another is new.
	r.After(result(outcome("a", bridge.Wait, bridge.FileMoving, nil), outcome("b", bridge.Agree, "", nil), outcome("d", bridge.Wait, bridge.FileMoving, nil),
		outcome("i", bridge.Wait, bridge.FileMoving, nil)), nil)
	expect(open("1", "0", "1"), "treebind_bridge_objects_out_of_step")
	r.After(bridge.Result{}, nil)
	expect(open("0", "0", "0"), "treebind_bridge_objects_out_of_step")
}

// silent is an application that does nothing.
type silent struct{}

func (silent) List(context.Context) ([]bridge.Listed, error) { return []bridge.Listed{{ID: "a"}}, nil }
func (silent) Put(context.Context, []bridge.Change) (map[string]bridge.Reply, error) {
	return map[string]bridge.Reply{"put": {}}, nil
}
func (silent) Remove(context.Context, []bridge.Change) (map[string]bridge.Reply, error) {
	return map[string]bridge.Reply{"remove": {}}, errors.New("no")
}

func TestTheCallsOfTheDriverAreMeasured(t *testing.T) {
	r, registry, _ := reporting(t)
	app := r.Timed(silent{})
	if got, err := app.List(t.Context()); err != nil || len(got) != 1 {
		t.Errorf("the list is %v, %v", got, err)
	}
	if got, err := app.Put(t.Context(), nil); err != nil || len(got) != 1 {
		t.Errorf("the replies are %v, %v", got, err)
	}
	if got, err := app.Remove(t.Context(), nil); err == nil || len(got) != 1 {
		t.Errorf("the replies are %v, %v", got, err)
	}
	want := `treebind_bridge_driver_duration_seconds_count{verb="list"} 1
treebind_bridge_driver_duration_seconds_count{verb="put"} 1
treebind_bridge_driver_duration_seconds_count{verb="remove"} 1
`
	if got := metric(registry, "treebind_bridge_driver_duration_seconds_count"); got != want {
		t.Errorf("what was measured is\n%s\nwant\n%s", got, want)
	}
}
