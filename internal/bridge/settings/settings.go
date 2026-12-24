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

// Package settings reads the settings of the bridge, a file that the person who installs it writes.
package settings

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/treebind/treebind/internal/bridge"
	"github.com/treebind/treebind/internal/canonical"
)

// Settings is what a person chose.
type Settings struct {
	// Volume is the mount that has both directories. Files is the one that the Treebind syncs, and State the bridge's own, relative to Volume.
	Volume, Files, State string
	// Driver is the command of the application.
	Driver  []string
	Object  canonical.Form
	Options bridge.Options
	Every   time.Duration
	// Port is where the agent and the other commands of the program ask for a pass.
	Port      int
	TokenFile string
}

// file is how the settings are written. Each field is a pointer, to tell one that is not there.
type file struct {
	Volume        *string   `json:"volume"`
	Files         *string   `json:"files"`
	State         *string   `json:"state"`
	Driver        *[]string `json:"driver"`
	Object        *object   `json:"object"`
	OnConflict    *string   `json:"onConflict"`
	RemoveObjects *bool     `json:"removeObjects"`
	MaxRemovals   *int      `json:"maxRemovals"`
	Every         *string   `json:"every"`
	Port          *int      `json:"port"`
	TokenFile     *string   `json:"tokenFile"`
}

type object struct {
	ID   *string   `json:"id"`
	Keep *[]string `json:"keep"`
}

// winners has what a person writes for each side that can win.
var winners = map[string]bridge.Winner{"report": bridge.Nobody, "git": bridge.GitWins, "app": bridge.AppWins}

// Load reads the settings. Every field has to be there, and a field that is not known is an error. The error names the first field that is not known, or
// else all that are missing or wrong.
func Load(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	// The parser reads the first document of a file and says nothing of the others.
	if bytes.Contains(data, []byte("\n---")) {
		return Settings{}, fmt.Errorf("%s has more than one document", path)
	}
	var f file
	if err := yaml.UnmarshalStrict(data, &f); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", path, err)
	}
	s, err := f.settings()
	if err != nil {
		return Settings{}, fmt.Errorf("%s:\n%w", path, err)
	}
	return s, nil
}

// reader collects what is wrong.
type reader struct{ errs []error }

func (r *reader) wrong(name, format string, a ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, a...)))
}

// get gives the value of a field, and says when it is not there.
func get[T any](r *reader, name string, value *T) (out T, there bool) {
	if value == nil {
		r.wrong(name, "it is not there")
		return out, false
	}
	return *value, true
}

func (f file) settings() (Settings, error) {
	var s Settings
	r := &reader{}
	if f.Object == nil {
		r.wrong("object", "it is not there")
		f.Object = &object{}
	}
	absolute := func(name string, value *string) string {
		path, there := get(r, name, value)
		if there && !filepath.IsAbs(path) {
			r.wrong(name, "%q does not begin with a /", path)
		}
		return path
	}
	some := func(name string, value *[]string) []string {
		list, there := get(r, name, value)
		if there && len(list) == 0 {
			r.wrong(name, "it is empty")
		}
		return list
	}
	s.Volume, s.TokenFile = absolute("volume", f.Volume), absolute("tokenFile", f.TokenFile)
	s.Files, _ = get(r, "files", f.Files)
	s.State, _ = get(r, "state", f.State)
	s.Driver, s.Object.Keep = some("driver", f.Driver), some("object.keep", f.Object.Keep)
	var there bool
	if s.Object.ID, there = get(r, "object.id", f.Object.ID); there && s.Object.ID == "" {
		r.wrong("object.id", "it is empty")
	}
	if side, there := get(r, "onConflict", f.OnConflict); there {
		if s.Options.OnConflict, there = winners[side]; !there {
			r.wrong("onConflict", "%q is not report, git or app", side)
		}
	}
	s.Options.RemoveObjects, _ = get(r, "removeObjects", f.RemoveObjects)
	if s.Options.MaxRemovals, there = get(r, "maxRemovals", f.MaxRemovals); there && s.Options.MaxRemovals < 0 {
		r.wrong("maxRemovals", "it is below 0")
	}
	if every, there := get(r, "every", f.Every); there {
		var err error
		if s.Every, err = time.ParseDuration(every); err != nil {
			r.wrong("every", "%q is not a time, as 30s is", every)
		} else if s.Every < bridge.MinEvery {
			r.wrong("every", "%s is below the least, %s", every, bridge.MinEvery)
		}
	}
	if s.Port, there = get(r, "port", f.Port); there && (s.Port < 1 || s.Port > 65535) {
		r.wrong("port", "%d is no port", s.Port)
	}
	return s, errors.Join(r.errs...)
}
