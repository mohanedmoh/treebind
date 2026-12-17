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

func TestFromEnvTakesTheFileOfTheSignersThatThePulledCommitsAreVerifiedWith(t *testing.T) {
	env := complete()
	env[EnvVerifyAllowedSignersFile] = "/etc/treebind/verify/allowed_signers"

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.VerifyAllowedSignersFile != env[EnvVerifyAllowedSignersFile] {
		t.Errorf("the file is %q, want %q", config.VerifyAllowedSignersFile, env[EnvVerifyAllowedSignersFile])
	}

	env[EnvVerifyAllowedSignersFile] = "verify/allowed_signers"
	if _, err := fromMap(env); err == nil || !strings.Contains(err.Error(), EnvVerifyAllowedSignersFile+" must be an absolute path") {
		t.Errorf("a relative path was taken: %v", err)
	}
}

func TestFromEnvVerifiesNothingWithoutTheFile(t *testing.T) {
	config, err := fromMap(complete())

	if err != nil {
		t.Fatal(err)
	}
	if config.VerifyAllowedSignersFile != "" {
		t.Errorf("the file is %q, want none", config.VerifyAllowedSignersFile)
	}
}

func TestFromEnvTakesTheFileOfTheOpenPGPKeys(t *testing.T) {
	env := complete()
	env[EnvVerifyOpenPGPKeysFile] = "/etc/treebind/verify-keys/keys.asc"

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.VerifyOpenPGPKeysFile != env[EnvVerifyOpenPGPKeysFile] || config.VerifyAllowedSignersFile != "" {
		t.Errorf("the files are %q and %q, want the keys alone", config.VerifyOpenPGPKeysFile, config.VerifyAllowedSignersFile)
	}

	env[EnvVerifyOpenPGPKeysFile] = "verify-keys/keys.asc"
	if _, err := fromMap(env); err == nil || !strings.Contains(err.Error(), EnvVerifyOpenPGPKeysFile+" must be an absolute path") {
		t.Errorf("a relative path was taken: %v", err)
	}
}
