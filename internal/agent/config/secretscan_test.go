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
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestTheSecretScanIsOnWhenTheSpecDoesNotSay(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil {
		t.Fatal(err)
	}
	if config.SecretScan != SecretScanLeaveOut || config.SecretScanExclude != nil {
		t.Errorf("the secret scan is %q with %q, want %q with no pattern", config.SecretScan, config.SecretScanExclude, SecretScanLeaveOut)
	}
}

func TestFromEnvTakesTheSettingsOfTheSecretScan(t *testing.T) {
	env := complete()
	env[EnvCommitSecretScan] = SecretScanDisabled
	env[EnvCommitSecretScanExclude] = `["fixtures/**","*.pem"]`
	config, err := fromMap(env)
	if err != nil {
		t.Fatal(err)
	}
	if config.SecretScan != SecretScanDisabled || !slices.Equal(config.SecretScanExclude, []string{"fixtures/**", "*.pem"}) {
		t.Errorf("the secret scan is %q with %q", config.SecretScan, config.SecretScanExclude)
	}
}

func TestFromEnvRefusesASecretScanThatTheCRDDoesNotHave(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"a mode":    {EnvCommitSecretScan: "off"},
		"a pattern": {EnvCommitSecretScanExclude: `["/abs"]`},
		"not JSON":  {EnvCommitSecretScanExclude: `fixtures/**`},
	} {
		all := complete()
		maps.Copy(all, env)
		_, err := fromMap(all)
		for k := range env {
			if err == nil || !strings.Contains(err.Error(), k) {
				t.Errorf("%s: FromEnv = %v, want an error that names %s", name, err, k)
			}
		}
	}
}

func TestTheVariablesOfTheSecretScanHaveTheNamesThatTheDocumentationGives(t *testing.T) {
	if EnvCommitSecretScan != "TREEBIND_COMMIT_SECRET_SCAN" || EnvCommitSecretScanExclude != "TREEBIND_COMMIT_SECRET_SCAN_EXCLUDE" {
		t.Errorf("the variables are called %q and %q", EnvCommitSecretScan, EnvCommitSecretScanExclude)
	}
}
