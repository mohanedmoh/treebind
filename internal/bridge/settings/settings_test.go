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

package settings

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/bridge"
)

const whole = `
volume: /data
files: workflows
state: bridge
driver: [node, /etc/bridge/driver.mjs]
object:
  id: id
  keep: [name, nodes]
onConflict: report
removeObjects: false
maxRemovals: 10
every: 30s
port: 8377
tokenFile: /etc/bridge-token/token
`

// with gives the settings with another value of a field.
func with(t *testing.T, field, value string) string {
	t.Helper()
	line := regexp.MustCompile(`(?m)^` + field + `:.*$`)
	if !line.MatchString(whole) {
		t.Fatalf("there is no %s", field)
	}
	return line.ReplaceAllLiteralString(whole, field+": "+value)
}

func load(t *testing.T, content string) (Settings, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestTheSettings(t *testing.T) {
	s, err := load(t, whole)
	if err != nil {
		t.Fatal(err)
	}
	if s.Volume != "/data" || s.Files != "workflows" || s.State != "bridge" || !slices.Equal(s.Driver, []string{"node", "/etc/bridge/driver.mjs"}) ||
		s.Object.ID != "id" || !slices.Equal(s.Object.Keep, []string{"name", "nodes"}) || s.Every != 30*time.Second || s.Port != 8377 ||
		s.TokenFile != "/etc/bridge-token/token" || s.Options != (bridge.Options{MaxRemovals: 10}) {
		t.Errorf("the settings are %+v", s)
	}
	for value, want := range map[string]bridge.Winner{"report": bridge.Nobody, "git": bridge.GitWins, "app": bridge.AppWins} {
		if s, err := load(t, with(t, "onConflict", value)); err != nil || s.Options.OnConflict != want {
			t.Errorf("onConflict %s is %q, %v", value, s.Options.OnConflict, err)
		}
	}
	if s, err = load(t, with(t, "removeObjects", "true")); err != nil || !s.Options.RemoveObjects {
		t.Errorf("the options are %+v, %v", s.Options, err)
	}
	for value, want := range map[string]int{"1": 1, "65535": 65535} {
		if s, err := load(t, with(t, "port", value)); err != nil || s.Port != want {
			t.Errorf("the port %s is %d, %v", value, s.Port, err)
		}
	}
	if s, err = load(t, with(t, "every", "5s")); err != nil || s.Every != bridge.MinEvery {
		t.Errorf("the least time is %s, %v", s.Every, err)
	}
	if s, err = load(t, with(t, "maxRemovals", "0")); err != nil || s.Options.MaxRemovals != 0 {
		t.Errorf("no removal at all is %d, %v", s.Options.MaxRemovals, err)
	}
}

// The least that a person writes. What it leaves out must not decide against anybody's data.
const least = `
driver: [node, /etc/bridge/driver.mjs]
object:
  id: id
  keep: [name, nodes]
`

func TestWhatNobodyWroteIsTheCarefulChoice(t *testing.T) {
	s, err := load(t, least)
	if err != nil {
		t.Fatal(err)
	}
	if s.Options != (bridge.Options{OnConflict: bridge.Nobody, RemoveObjects: false, MaxRemovals: 10}) {
		t.Errorf("the options are %+v, want that nobody wins and nothing is removed", s.Options)
	}
	if s.Volume != "/data" || s.Files != "objects" || s.State != "bridge" || s.Every != 30*time.Second || s.Port != 8377 ||
		s.TokenFile != "/etc/bridge-token/token" {
		t.Errorf("the settings are %+v", s)
	}
	// A field with nothing behind it is one that nobody wrote.
	if s, err = load(t, least+"port:\nevery:\nonConflict:\n"); err != nil || s.Port != 8377 || s.Every != 30*time.Second {
		t.Errorf("with empty fields the settings are %+v, %v", s, err)
	}
	// One that is written does not change another.
	if s, err = load(t, least+"maxRemovals: 0\n"); err != nil || s.Options != (bridge.Options{}) || s.Port != 8377 {
		t.Errorf("with maxRemovals 0 the settings are %+v, %v", s, err)
	}
}

func TestWhatTheBridgeCannotKnowIsAskedFor(t *testing.T) {
	_, err := load(t, "volume: /data\n")
	for _, name := range []string{"driver", "object.id", "object.keep"} {
		if err == nil || !strings.Contains(err.Error(), name+": it is not there") {
			t.Errorf("the error is %v, want %s in it", err, name)
		}
	}
	if err != nil && strings.Count(err.Error(), "\n") != 3 {
		t.Errorf("the error is %v, want the three and nothing else", err)
	}
	if _, err := load(t, ""); err == nil || !strings.Contains(err.Error(), "driver") {
		t.Errorf("for an empty file the error is %v", err)
	}
}

func TestAWrongSettingIsNamed(t *testing.T) {
	for field, values := range map[string][]string{
		"port":        {"0", "65536", "-1", "8377\nport: 8378"},
		"every":       {"30", "soon", "4s"},
		"onConflict":  {"Git", `""`},
		"maxRemovals": {"-1"},
		"volume":      {"data", `""`},
		"files":       {`""`},
		"state":       {`""`},
		"tokenFile":   {"token", `""`},
		"driver":      {"[]", "node driver.mjs"},
		"  id":        {`""`, "id\n  ids: id"},
		"  keep":      {"[]"},
	} {
		for _, value := range values {
			_, err := load(t, with(t, field, value))
			if err == nil || !strings.Contains(err.Error(), strings.TrimSpace(field)) {
				t.Errorf("with %s: %s the error is %v, want the name of the field", field, value, err)
			}
		}
	}
	if _, err := load(t, whole+"maxRemoval: 3\n"); err == nil || !strings.Contains(err.Error(), `"maxRemoval"`) {
		t.Errorf("with a field that is none the error is %v", err)
	}
	if _, err := load(t, whole+"---\n"+whole); err == nil {
		t.Error("two documents are taken for one")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("want an error for a file that is not there")
	}
}
