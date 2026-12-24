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
	"reflect"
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
	const nothing = "app: it is not there. Name n8n, or write the driver and the object of another application"
	for content, want := range map[string][]string{
		"":                                 {nothing},
		"app:\nonConflict: git\n":          {nothing},
		"driver: [mine]\n":                 {"object.id: it is not there", "object.keep: it is not there"},
		"object:\n  id: id\n":              {"driver: it is not there", "object.keep: it is not there"},
		"object:\n  id: id\n  keep: [x]\n": {"driver: it is not there"},
	} {
		_, err := load(t, content)
		if err == nil {
			t.Errorf("%q has no error", content)
			continue
		}
		// The first line names the file.
		if _, got, _ := strings.Cut(err.Error(), "\n"); got != strings.Join(want, "\n") {
			t.Errorf("for %q the error is\n%s\nwant\n%s", content, got, strings.Join(want, "\n"))
		}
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

// installed puts the driver of n8n beside this program, as install does, and says where.
func installed(t *testing.T) string {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(filepath.Dir(program), "n8n.mjs")
	if err := os.WriteFile(script, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(script) })
	return script
}

func TestAnApplicationThatTheBridgeKnows(t *testing.T) {
	if _, err := load(t, "app: n8n\n"); err == nil || !strings.Contains(err.Error(), "install") || !strings.Contains(err.Error(), "/n8n.mjs") {
		t.Errorf("without the script beside the program the error is %v", err)
	}
	script := installed(t)
	s, err := load(t, "app: n8n\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"node", script}; !slices.Equal(s.Driver, want) {
		t.Errorf("the driver is %q, want %q, the script beside the program", s.Driver, want)
	}
	if s.Object.ID != "id" || !slices.Contains(s.Object.Keep, "published") || slices.Contains(s.Object.Keep, "updatedAt") {
		t.Errorf("the object is %+v", s.Object)
	}
	if s.Port != 8377 || s.Options.OnConflict != bridge.Nobody {
		t.Errorf("the settings are %+v, want the defaults", s)
	}
	known := s.Object
	s, err = load(t, "app: n8n\nremoveObjects: true\ndriver: [mine, --all]\n")
	if err != nil || !s.Options.RemoveObjects || !slices.Equal(s.Driver, []string{"mine", "--all"}) || !reflect.DeepEqual(s.Object, known) {
		t.Errorf("with a driver of one's own and another setting they are %+v, %v", s, err)
	}
	for content, want := range map[string]string{
		"app: N8N\n": `app: "N8N" is not one that the bridge knows, which are n8n`,
		"app: grafana\ndriver: [mine]\nobject:\n  id: uid\n  keep: [title]\n": `app: "grafana" is not one that the bridge knows, which are n8n`,
		"app: n8n\nobject:\n  id: other\n":                                    "object: it comes with the app",
		"app: n8n\nobject:\n  keep: [name]\n":                                 "object: it comes with the app",
	} {
		_, err := load(t, content)
		if err == nil {
			t.Errorf("%q has no error", content)
		} else if _, got, _ := strings.Cut(err.Error(), "\n"); got != want {
			t.Errorf("for %q the error is\n%s\nwant\n%s", content, got, want)
		}
	}
}
