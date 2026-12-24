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
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestThePageHasEveryFieldAndWhatItIsWhenLeftOut holds the table of docs/bridge.md to the fields of the file and to careful.
func TestThePageHasEveryFieldAndWhatItIsWhenLeftOut(t *testing.T) {
	data, err := os.ReadFile("../../../docs/bridge.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(data), "\n## The settings\n")
	text, _, _ = strings.Cut(text, "\n## ")
	got := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\| (?:`([^`]+)` )?\\|").FindAllStringSubmatch(text, -1) {
		got[row[1]] = row[2]
	}

	written, err := yaml.Marshal(careful)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := yaml.Unmarshal(written, &fields); err != nil {
		t.Fatal(err)
	}
	for name, value := range fields["object"].(map[string]any) {
		fields["object."+name] = value
	}
	delete(fields, "object")
	want := map[string]string{}
	for name, value := range fields {
		if want[name] = fmt.Sprint(value); value == nil {
			want[name] = ""
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the table has\n%q\nwant\n%q", got, want)
	}
}
