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

package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/checkout"
	"github.com/mohanedmoh/treebind/internal/agent/paths"
	"github.com/mohanedmoh/treebind/internal/agent/preflight"
)

func TestChooseTakesTheWeakerAnswerForWhatItDoesNotKnow(t *testing.T) {
	for name, test := range map[string]struct {
		probe *preflight.Probe
		want  choice
	}{
		"no probe": {nil, choice{}},
		"keeps case and has the bit": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OtherClientsEvents: preflight.CoverageComplete}, choice{},
		},
		"folds case": {
			&preflight.Probe{Case: preflight.CaseFolds, ExecutableBit: preflight.Yes, OtherClientsEvents: preflight.CoverageComplete},
			choice{foldsCase: true, ignoreCase: true, foldPatterns: true},
		},
		"case unknown": {
			&preflight.Probe{Case: preflight.CaseUnknown, ExecutableBit: preflight.Yes, OtherClientsEvents: preflight.CoverageComplete}, choice{foldsCase: true, caseUnknown: true},
		},
		"no executable bit": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.No, OtherClientsEvents: preflight.CoverageComplete}, choice{ignoreFileMode: true},
		},
		"no events of its own": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OwnEvents: preflight.No, OtherClientsEvents: preflight.CoverageComplete},
			choice{noWatcher: true},
		},
		"events of its own unknown": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OwnEvents: preflight.Unknown, OtherClientsEvents: preflight.CoverageComplete},
			choice{},
		},
		"events that cover this node only": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OwnEvents: preflight.Yes, OtherClientsEvents: preflight.CoverageThisNodeOnly},
			choice{slowScanBackoff: true},
		},
		"events that cover who is not known": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OwnEvents: preflight.Yes, OtherClientsEvents: preflight.CoverageUnknown},
			choice{slowScanBackoff: true},
		},
		"executable bit unknown": {
			&preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Unknown, OtherClientsEvents: preflight.CoverageComplete}, choice{ignoreFileMode: true},
		},
	} {
		if got := choose(test.probe); got != test.want {
			t.Errorf("%s: choose = %+v, want %+v", name, got, test.want)
		}
	}
}

// probedAs are the volume checks of an agent whose volume the probe measured so.
func probedAs(probe preflight.Probe) func(*Options) {
	found := append(slices.Clone(passed), preflight.Result{
		Check: preflight.CheckPOSIX, Outcome: preflight.Passed, Message: "probed", Probe: &probe,
	})
	return func(o *Options) {
		o.Preflight = func(context.Context, string, string) []preflight.Result { return found }
	}
}

// What the volume probe measured reaches the checkout, the pulls, the scans and the patterns that they are filtered with.
func TestWhatTheVolumeProbeMeasuredChangesWhatIsSynced(t *testing.T) {
	for name, test := range map[string]struct {
		probe                      preflight.Probe
		foldsCase, mode, foldNames bool
	}{
		"a volume that folds case and has no executable bit": {
			preflight.Probe{Case: preflight.CaseFolds, ExecutableBit: preflight.No, OtherClientsEvents: preflight.CoverageComplete}, true, true, true,
		},
		"a volume that keeps case and has the bit": {
			preflight.Probe{Case: preflight.CaseKeeps, ExecutableBit: preflight.Yes, OtherClientsEvents: preflight.CoverageComplete}, false, false, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPushWorld()
			takePuller, pullOptions := pullOptionsOf()
			asked := make(chan checkout.Options, 4)
			r := start(t, w.with(takePuller, probedAs(test.probe), func(o *Options) {
				open := o.Checkout
				o.Checkout = func(ctx context.Context, options checkout.Options) (checkout.Result, error) {
					asked <- options
					return open(ctx, options)
				}
				o.Config.PathsExclude = []string{"*.log"}
				o.Config.SyncInterval = testInterval
			}))

			got := <-asked
			if got.CaseUnknown || got.Git.IgnoreCase != test.foldNames {
				t.Errorf("checkout: CaseUnknown = %t, IgnoreCase = %t", got.CaseUnknown, got.Git.IgnoreCase)
			}
			if got.FoldsCase != test.foldsCase || got.Git.IgnoreFileMode != test.mode {
				t.Errorf("checkout: FoldsCase = %t, IgnoreFileMode = %t", got.FoldsCase, got.Git.IgnoreFileMode)
			}
			pulled := w.untilPulled(t, pullOptions)
			if pulled.FoldsCase != test.foldsCase || pulled.Git.IgnoreFileMode != test.mode {
				t.Errorf("pull: FoldsCase = %t, IgnoreFileMode = %t", pulled.FoldsCase, pulled.Git.IgnoreFileMode)
			}
			if pulled.CaseUnknown || pulled.Git.IgnoreCase != test.foldNames {
				t.Errorf("pull: CaseUnknown = %t, IgnoreCase = %t", pulled.CaseUnknown, pulled.Git.IgnoreCase)
			}
			scanned := <-w.scanOpts
			if scanned.Git.IgnoreFileMode != test.mode {
				t.Errorf("scan: IgnoreFileMode = %t", scanned.Git.IgnoreFileMode)
			}
			if got := scanned.Filter.Reason("A.LOG") == paths.Excluded; got != test.foldNames {
				t.Errorf("the pattern *.log leaves out A.LOG: %t, want %t", got, test.foldNames)
			}
			if got := strings.Contains(r.logs.String(), `msg="volume settings"`); got != (test.foldsCase || test.mode) {
				t.Errorf("a line of the settings in the log: %t\n%s", got, r.logs.String())
			}
		})
	}
}
