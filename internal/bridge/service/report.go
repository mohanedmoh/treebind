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

// Package service is what is around the loop of the bridge: the endpoint that the agent and a person ask, its health, its metrics and its log.
package service

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/treebind/treebind/internal/bridge"
)

// failed is the reason of an object whose import or export did not work.
const failed = "failed"

// reasons has the label of each reason for which an object is not in step. A file that may still be written is not among them: that is over in a moment.
var reasons = map[bridge.Why]string{
	bridge.BothChanged:     "changed_on_both_sides",
	bridge.RemovedInApp:    "removed_in_application",
	bridge.RemovedInGit:    "removed_in_git",
	bridge.UnpublishedEdit: "unpublished_edit",
	bridge.CutOff:          "call_cut_off",
	bridge.NotRemoved:      "kept_in_application",
	bridge.NotAsked:        "removal_waits_for_agent",
	bridge.TooManyRemovals: "too_many_removals",
	bridge.AppLost:         "application_lost_all",
	bridge.FilesLost:       "directory_lost_all",
	bridge.NotListed:       "not_listed",
}

// Report writes the log and counts. A log that has a line for each pass is one that nobody reads, so it has one when something changed. No label and
// no line has the content of an object, and no label has an ID.
type Report struct {
	log     *slog.Logger
	passes  *prometheus.CounterVec
	written *prometheus.CounterVec
	open    *prometheus.GaugeVec
	last    prometheus.Gauge
	driver  *prometheus.HistogramVec
	// states has why each object is not in step, by ID, as the log last said it, and pass the same of the passes.
	states map[string]state
	pass   string
}

// state is why an object is not in step: the line of the log, and the label of the metric.
type state struct{ line, reason string }

// NewReport makes a report whose metrics are in the registry.
func NewReport(registry prometheus.Registerer, log *slog.Logger) *Report {
	r := &Report{
		log: log, states: map[string]state{},
		passes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "treebind_bridge_passes_total", Help: "Passes over the application and the directory, by how they ended.",
		}, []string{"result"}),
		written: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "treebind_bridge_writes_total", Help: "Objects that were written, by side and kind.",
		}, []string{"action"}),
		open: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "treebind_bridge_objects_out_of_step", Help: "Objects that are not the same in the application and in Git after the last pass, by reason.",
		}, []string{"reason"}),
		last: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "treebind_bridge_last_pass_timestamp_seconds", Help: "When the last pass that looked at both sides ended.",
		}),
		driver: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "treebind_bridge_driver_duration_seconds", Help: "How long the calls of the driver took, by verb.",
			Buckets: []float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60, 300},
		}, []string{"verb"}),
	}
	registry.MustRegister(r.passes, r.written, r.open, r.last, r.driver)
	for _, result := range []string{"ok", failed, "not_started"} {
		r.passes.WithLabelValues(result)
	}
	for _, action := range actions {
		r.written.WithLabelValues(action)
	}
	r.count(nil)
	return r
}

// actions has the label of each write.
var actions = map[bridge.Do]string{
	bridge.Export: "export", bridge.Import: "import", bridge.RemoveFile: "remove_file", bridge.RemoveObject: "remove_object",
}

// After is told of each pass, one after the other.
func (r *Report) After(result bridge.Result, err error) {
	switch {
	case err != nil:
		r.passes.WithLabelValues(failed).Inc()
		r.say("the pass failed: " + err.Error())
	case result.NotStarted:
		r.passes.WithLabelValues("not_started").Inc()
		r.say("there is no ledger yet: nothing is done until the agent or a person asks for the first pass")
	default:
		r.passes.WithLabelValues("ok").Inc()
		r.last.SetToCurrentTime()
		if r.pass != "" {
			r.log.Info("the passes go well")
		}
		r.pass = ""
	}
	if result.NewLedger && err == nil {
		r.log.Info("there was no ledger to go on from: what differs on the two sides is in conflict")
	}
	now := map[string]state{}
	for _, o := range result.Outcomes {
		label, writes := actions[o.Do]
		why, reason := string(o.Why), reasons[o.Why]
		switch old, was := r.states[o.ID]; {
		case o.Err != nil:
			why, reason = said(o.Err), failed
		case writes:
			r.written.WithLabelValues(label).Inc()
			r.log.Info("written", "action", string(o.Do), "object", o.ID, "why", why)
			continue
		case o.Why == bridge.FileMoving && was:
			// Its file changed again, and nothing is known of it until that rests.
			now[o.ID] = old
			continue
		case reason == "":
			continue
		}
		now[o.ID] = state{line: string(o.Do) + ": " + why, reason: reason}
		if r.states[o.ID] != now[o.ID] {
			r.log.Warn("not in step", "action", string(o.Do), "object", o.ID, "why", why)
		}
	}
	if err != nil {
		// It did not come to every object, and says nothing of those.
		maps.Copy(r.states, now)
		return
	}
	for _, id := range slices.Sorted(maps.Keys(r.states)) {
		if _, open := now[id]; !open {
			r.log.Info("in step again", "object", id)
		}
	}
	r.states = now
	r.count(now)
}

// said is the reason of a failure. It can have a name out of the file of an object, which has no limit, and so it has one here.
func said(err error) string {
	const most = 1000
	text := err.Error()
	if len(text) <= most {
		return text
	}
	return strings.ToValidUTF8(text[:most], "") + "..."
}

// say logs how a pass ended, when the one before ended in another way.
func (r *Report) say(how string) {
	if r.pass != how {
		r.log.Warn(how)
	}
	r.pass = how
}

func (r *Report) count(states map[string]state) {
	counts := map[string]int{}
	for _, s := range states {
		counts[s.reason]++
	}
	for _, reason := range append(slices.Collect(maps.Values(reasons)), failed) {
		r.open.WithLabelValues(reason).Set(float64(counts[reason]))
	}
}

// Timed measures the calls of an application.
func (r *Report) Timed(app bridge.App) bridge.App { return timed{app: app, took: r.driver} }

type timed struct {
	app  bridge.App
	took *prometheus.HistogramVec
}

func (t timed) since(verb string, began time.Time) {
	t.took.WithLabelValues(verb).Observe(time.Since(began).Seconds())
}

func (t timed) List(ctx context.Context) ([]bridge.Listed, error) {
	defer t.since("list", time.Now())
	return t.app.List(ctx)
}

func (t timed) Put(ctx context.Context, changes []bridge.Change) (map[string]bridge.Reply, error) {
	defer t.since("put", time.Now())
	return t.app.Put(ctx, changes)
}

func (t timed) Remove(ctx context.Context, changes []bridge.Change) (map[string]bridge.Reply, error) {
	defer t.since("remove", time.Now())
	return t.app.Remove(ctx, changes)
}
