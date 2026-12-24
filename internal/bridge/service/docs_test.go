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
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/treebind/treebind/internal/bridge/settings"
)

// page gives a section of the page of the bridge (docs/bridge.md), and the YAML in it.
func page(t *testing.T, section string) (string, []string) {
	t.Helper()
	data, err := os.ReadFile("../../../docs/bridge.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, found := strings.Cut(string(data), "\n## "+section+"\n")
	if !found {
		t.Fatalf("docs/bridge.md has no section called %s", section)
	}
	text, _, _ = strings.Cut(text, "\n## ")
	written := regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(text, -1)
	blocks := make([]string, 0, len(written))
	for _, block := range written {
		blocks = append(blocks, block[1])
	}
	return text, blocks
}

// named gives what the first column of the tables of a text names.
func named(text string) []string {
	rows := regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(text, -1)
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row[1])
	}
	slices.Sort(names)
	return names
}

func TestThePageHasTheSettingsAndTheContainerThatFitThem(t *testing.T) {
	text, blocks := page(t, "The settings")
	path := filepath.Join(t.TempDir(), "bridge.yaml")
	if err := os.WriteFile(path, []byte(blocks[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := settings.Load(path)
	if err != nil {
		t.Fatalf("the settings of the page cannot be read: %v", err)
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(blocks[0]), &fields); err != nil {
		t.Fatal(err)
	}
	object, _ := fields["object"].(map[string]any)
	for name := range object {
		fields["object."+name] = true
	}
	delete(fields, "object")
	if want := slices.Sorted(maps.Keys(fields)); !slices.Equal(named(text), want) {
		t.Errorf("the table has the fields %q, want %q", named(text), want)
	}

	_, blocks = page(t, "How it runs")
	var pod struct {
		Containers []struct {
			Ports        []struct{ ContainerPort int }
			VolumeMounts []struct{ Name, MountPath, SubPath string }
		}
	}
	var hook struct {
		Hooks struct {
			PostPull struct {
				Service struct{ Port int }
				Path    string
			}
		}
	}
	for i, into := range []any{&pod, &hook} {
		if err := yaml.Unmarshal([]byte(blocks[i]), into); err != nil {
			t.Fatal(err)
		}
	}
	if got := pod.Containers[0].Ports[0].ContainerPort; got != s.Port || hook.Hooks.PostPull.Service.Port != s.Port || hook.Hooks.PostPull.Path != agentPath {
		t.Errorf("the container has the port %d and the hook is %+v, want the port %d of the settings and %s", got, hook.Hooks.PostPull, s.Port, agentPath)
	}
	mounts := map[string]bool{}
	for _, m := range pod.Containers[0].VolumeMounts {
		mounts[m.MountPath] = true
	}
	for _, dir := range []string{s.Volume, filepath.Dir(s.TokenFile), "/etc/bridge"} {
		if !mounts[dir] {
			t.Errorf("the container has nothing at %s", dir)
		}
	}
}

func TestThePageHasTheMetricsAndTheReasons(t *testing.T) {
	_, registry, _ := reporting(t)
	want := append(slices.Collect(maps.Values(reasons)), failed)
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		want = append(want, family.GetName())
	}
	// It has no series before the first call.
	want = append(want, "treebind_bridge_driver_duration_seconds")
	slices.Sort(want)
	text, _ := page(t, "See how it is doing")
	if got := named(text); !slices.Equal(got, want) {
		t.Errorf("the page names\n%q\nwant\n%q", got, want)
	}
}
