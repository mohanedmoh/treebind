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
	"fmt"
	"slices"
	"strings"
	"sync"
)

// RunEndedBeforeCheck is the reason of a check that the run did not get to, because it was interrupted or a step of its setup
// failed.
const RunEndedBeforeCheck = "the run ended before this check ran"

// VolumeRefused is the reason of the checks that need a volume that the sync agent refused.
const VolumeRefused = "the volume was refused"

// Recorder holds the definitions of the checks of a run and how each ended, and tells a check whether it may run. It is safe
// for concurrent use.
type Recorder struct {
	mode string
	defs []Definition

	mu      sync.Mutex
	results map[string]Check
}

// NewRecorder makes the recorder of a run with the access mode. The definitions are in the order the checks run in; a name is
// used once, and each check that another needs comes before it.
func NewRecorder(mode string, defs []Definition) (*Recorder, error) {
	seen := map[string]bool{}
	for _, def := range defs {
		switch {
		case def.Name == "" || !strings.Contains(def.Name, "/"):
			return nil, fmt.Errorf("the check %q has no name of the form group/name", def.Name)
		case def.Kind != Required && def.Kind != Informational:
			return nil, fmt.Errorf("the check %s is %q, and has to be required or informational", def.Name, def.Kind)
		case seen[def.Name]:
			return nil, fmt.Errorf("the check %s is defined twice", def.Name)
		case def.Timeout <= 0:
			return nil, fmt.Errorf("the check %s has no timeout", def.Name)
		}
		for _, need := range def.Needs {
			if !seen[need] {
				return nil, fmt.Errorf("the check %s needs %s, which is not defined before it", def.Name, need)
			}
			if err := checkNeed(def, defByName(defs, need)); err != nil {
				return nil, err
			}
		}
		seen[def.Name] = true
	}
	return &Recorder{mode: mode, defs: slices.Clone(defs), results: map[string]Check{}}, nil
}

func defByName(defs []Definition, name string) Definition {
	for _, def := range defs {
		if def.Name == name {
			return def
		}
	}
	return Definition{}
}

// checkNeed holds a need to what makes sense of it: an informational check decides nothing, so a required check cannot wait for
// one, and a check that only some access modes ask for cannot be needed by one that other modes ask for as well.
func checkNeed(def, need Definition) error {
	if def.Kind == Required && need.Kind == Informational {
		return fmt.Errorf("the required check %s needs %s, which is informational and decides nothing", def.Name, need.Name)
	}
	if len(need.Modes) > 0 {
		if len(def.Modes) == 0 {
			return fmt.Errorf("the check %s is for every access mode and needs %s, which is for %s only",
				def.Name, need.Name, strings.Join(need.Modes, " and "))
		}
		for _, mode := range def.Modes {
			if !slices.Contains(need.Modes, mode) {
				return fmt.Errorf("the check %s is for %s and needs %s, which is not", def.Name, mode, need.Name)
			}
		}
	}
	return nil
}

// Definitions are the definitions of the checks, in the order they run in.
func (r *Recorder) Definitions() []Definition { return slices.Clone(r.defs) }

// Definition is the definition of the check with the name.
func (r *Recorder) Definition(name string) (Definition, bool) {
	for _, def := range r.defs {
		if def.Name == name {
			return def, true
		}
	}
	return Definition{}, false
}

// Blocker says why the check cannot run, or is empty when it can: the run does not ask for it, or a check that it needs did not
// pass. The reason names the check that failed, whichever of the checks between them was skipped on the way, so that one cause
// is told once; a volume that the sync agent refused is told as such. A check that the run has not got to is a reason as well,
// which means the checks run out of order.
func (r *Recorder) Blocker(name string) string {
	def, ok := r.Definition(name)
	if !ok {
		return fmt.Sprintf("the check %s is not defined", name)
	}
	if def.KindFor(r.mode) == NotApplicable {
		return fmt.Sprintf("the check is for %s only", strings.Join(def.Modes, " and "))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, need := range def.Needs {
		got, recorded := r.results[need]
		switch {
		case !recorded:
			return need + " has not run"
		case got.Result == Pass:
		case got.Refusal != "":
			return VolumeRefused
		case got.Result == Skipped:
			return got.Reason
		default:
			return need + " failed"
		}
	}
	return ""
}

// Record says how a check ended. The kind comes from the definition and the access mode of the run, so the check cannot say it.
// A check that did not pass has to say why, a check that passed has no reason, and only a failed check has a refusal. A check
// ends once.
func (r *Recorder) Record(check Check) error {
	def, ok := r.Definition(check.Name)
	if !ok {
		return fmt.Errorf("the check %s is not defined", check.Name)
	}
	switch {
	case check.Result != Pass && check.Result != Fail && check.Result != Skipped:
		return fmt.Errorf("the check %s ended as %q, which is not Pass, Fail or Skipped", check.Name, check.Result)
	case check.Result == Pass && check.Reason != "":
		return fmt.Errorf("the check %s passed and gives the reason %q", check.Name, check.Reason)
	case check.Result != Pass && strings.TrimSpace(check.Reason) == "":
		return fmt.Errorf("the check %s ended as %s without a reason", check.Name, check.Result)
	case check.Refusal != "" && check.Result != Fail:
		return fmt.Errorf("the check %s refused the volume and did not fail", check.Name)
	}
	check.Kind = def.KindFor(r.mode)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, again := r.results[check.Name]; again {
		return fmt.Errorf("the check %s ended twice", check.Name)
	}
	r.results[check.Name] = check
	return nil
}

// Checks are all the checks of the run in the order they are defined in, as they ended. One that does not apply to the run is
// Skipped, with the reason that it is for other modes. One that the run did not get to is Skipped with RunEndedBeforeCheck, and
// Unrun names it.
func (r *Recorder) Checks() []Check {
	r.mu.Lock()
	defer r.mu.Unlock()
	checks := make([]Check, 0, len(r.defs))
	for _, def := range r.defs {
		got, ok := r.results[def.Name]
		switch {
		case ok:
		case def.KindFor(r.mode) == NotApplicable:
			got = Check{Name: def.Name, Kind: NotApplicable, Result: Skipped,
				Reason: fmt.Sprintf("the check is for %s only", strings.Join(def.Modes, " and "))}
		default:
			got = Check{Name: def.Name, Kind: def.KindFor(r.mode), Result: Skipped, Reason: RunEndedBeforeCheck}
		}
		checks = append(checks, got)
	}
	return checks
}

// Unrun names the checks that apply to the run and did not end, in the order they are defined in. When there are some, the run did
// not run to the end.
func (r *Recorder) Unrun() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for _, def := range r.defs {
		if _, ok := r.results[def.Name]; !ok && def.KindFor(r.mode) != NotApplicable {
			names = append(names, def.Name)
		}
	}
	return names
}
