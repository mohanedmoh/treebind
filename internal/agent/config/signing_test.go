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

package config

import (
	"strings"
	"testing"
)

func TestFromEnvTakesTheKeyThatSignsTheCommits(t *testing.T) {
	env := complete()
	env[EnvCommitSigningKeyFile] = "/etc/treebind/signing/id_ed25519"

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.CommitSigningKeyFile != env[EnvCommitSigningKeyFile] {
		t.Errorf("the key is %q, want %q", config.CommitSigningKeyFile, env[EnvCommitSigningKeyFile])
	}

	env[EnvCommitSigningKeyFile] = "signing/id_ed25519"
	if _, err := fromMap(env); err == nil || !strings.Contains(err.Error(), EnvCommitSigningKeyFile+" must be an absolute path") {
		t.Errorf("a relative path was taken: %v", err)
	}
}
