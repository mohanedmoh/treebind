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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// file is how the settings are written.
type file struct {
	// App is an application that the bridge knows. It stands for the object, and for the driver when none is written.
	App           string   `json:"app"`
	Volume        string   `json:"volume"`
	Files         string   `json:"files"`
	State         string   `json:"state"`
	Driver        []string `json:"driver"`
	Object        object   `json:"object"`
	OnConflict    string   `json:"onConflict"`
	RemoveObjects bool     `json:"removeObjects"`
	MaxRemovals   int      `json:"maxRemovals"`
	Every         string   `json:"every"`
	Port          int      `json:"port"`
	TokenFile     string   `json:"tokenFile"`
}

type object struct {
	ID   string   `json:"id"`
	Keep []string `json:"keep"`
}

// careful has what a field is that nobody wrote. The ones that decide about data are the ones with which nothing is written over and nothing removed.
var careful = file{
	Volume: "/data", Files: "objects", State: "bridge", OnConflict: "report", RemoveObjects: false, MaxRemovals: 10, Every: "30s", Port: 8377,
	TokenFile: "/etc/bridge-token/token",
}

// winners has what a person writes for each side that can win.
var winners = map[string]bridge.Winner{"report": bridge.Nobody, "git": bridge.GitWins, "app": bridge.AppWins}

// Load reads the settings. Only what the bridge cannot know has to be there: the application, or else its driver and what an object is. A field that is not known is an error. The
// error names the first field that is not known, or else all that are missing or wrong.
func Load(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	// The parser reads the first document of a file and says nothing of the others.
	if bytes.Contains(data, []byte("\n---")) {
		return Settings{}, fmt.Errorf("%s has more than one document", path)
	}
	f := careful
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

func (f file) settings() (Settings, error) {
	s := Settings{
		Volume: f.Volume, Files: f.Files, State: f.State, Driver: f.Driver, Object: canonical.Form{ID: f.Object.ID, Keep: f.Object.Keep},
		Options: bridge.Options{RemoveObjects: f.RemoveObjects, MaxRemovals: f.MaxRemovals}, Port: f.Port, TokenFile: f.TokenFile,
	}
	r := &reader{}
	if err := f.application(r, &s); err != nil {
		return s, err
	}
	for _, path := range [][2]string{{"volume", f.Volume}, {"tokenFile", f.TokenFile}} {
		if !filepath.IsAbs(path[1]) {
			r.wrong(path[0], "%q does not begin with a /", path[1])
		}
	}
	for _, dir := range [][2]string{{"files", f.Files}, {"state", f.State}} {
		if dir[1] == "" {
			r.wrong(dir[0], "it is empty")
		}
	}
	var known bool
	if s.Options.OnConflict, known = winners[f.OnConflict]; !known {
		r.wrong("onConflict", "%q is not report, git or app", f.OnConflict)
	}
	if f.MaxRemovals < 0 {
		r.wrong("maxRemovals", "it is below 0")
	}
	var err error
	if s.Every, err = time.ParseDuration(f.Every); err != nil {
		r.wrong("every", "%q is not a time, as 30s is", f.Every)
	} else if s.Every < bridge.MinEvery {
		r.wrong("every", "%s is below the least, %s", f.Every, bridge.MinEvery)
	}
	if f.Port < 1 || f.Port > 65535 {
		r.wrong("port", "%d is no port", f.Port)
	}
	return s, errors.Join(r.errs...)
}

// application sets what the app stands for, or says what is missing where there is none.
func (f file) application(r *reader, s *Settings) (err error) {
	names := strings.Join(slices.Sorted(maps.Keys(Apps)), ", ")
	object := f.Object.ID != "" || len(f.Object.Keep) > 0
	app, known := Apps[f.App]
	switch {
	case known && object:
		r.wrong("object", "it comes with the app")
	case known:
		if s.Object = app.object; len(f.Driver) == 0 {
			s.Driver, err = app.driver()
		}
	case f.App != "":
		r.wrong("app", "%q is not one that the bridge knows, which are %s", f.App, names)
	case len(f.Driver) == 0 && !object:
		r.wrong("app", "it is not there. Name %s, or write the driver and the object of another application", names)
	default:
		for _, needed := range []struct {
			name  string
			there bool
		}{{"driver", len(f.Driver) > 0}, {"object.id", f.Object.ID != ""}, {"object.keep", len(f.Object.Keep) > 0}} {
			if !needed.there {
				r.wrong(needed.name, "it is not there")
			}
		}
	}
	return err
}
