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
	"os"
	"path/filepath"

	"github.com/treebind/treebind/integrations/n8n"
	"github.com/treebind/treebind/internal/canonical"
)

// App is an application that the bridge knows: its driver comes with the program.
type App struct {
	// File is the name of the script, which install puts beside the program.
	File   string
	Script []byte
	// runs is the command that runs the script, in the image of the application.
	runs   string
	object canonical.Form
}

// Apps has the applications by the name that a person writes in the settings.
var Apps = map[string]App{
	"n8n": {
		File: "n8n.mjs", Script: n8n.Driver, runs: "node",
		// What people make. The file has no times, no counters, no test data that was pinned in the editor, and no name of the owner.
		object: canonical.Form{ID: "id", Keep: []string{"name", "nodes", "connections", "nodeGroups", "settings", "tags", "published"}},
	},
}

// driver is the command of the script that is beside this program.
func (a App) driver() ([]string, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	script := filepath.Join(filepath.Dir(program), a.File)
	if _, err := os.Stat(script); err != nil {
		return nil, fmt.Errorf("the driver is not beside the program, where the command install puts it: %w", err)
	}
	return []string{a.runs, script}, nil
}
