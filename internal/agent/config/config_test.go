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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/breaker"
	"github.com/treebind/treebind/internal/agent/notify"
)

const (
	nestedSubPath = "team-a/dashboards"
	badSegment    = "must not contain a '..'"

	subject  = "system:serviceaccount:treebind-system:treebind-controller-manager"
	issuer   = "https://kubernetes.default.svc.cluster.local"
	audience = "treebind.example.org/apps/dashboards"
	repoURL  = httpsRepoURL
	sshURL   = "ssh://git@example.com/acme/dashboards.git"
	keyFile  = "/etc/treebind/ssh/id_ed25519"
	hostFile = "/etc/treebind/known-hosts/known_hosts"
	podName  = "dashboards-sync-0"

	branchRelease    = "release/1.2"
	problemScheme    = "must use ssh:// or https://"
	problemControl   = "whitespace or control"
	notADuration     = "soon"
	notANumber       = "many"
	justUnderASecond = "999ms"
	problemLeast     = "must be at least 1s"
	problemDuration  = "must be a duration"

	problemMaxDeletionsLeast   = "must be at least 1"
	problemMaxDeletionsMost    = "must be at most 2147483647"
	problemMaxDeletionsInteger = "must be a whole number"

	problemCommitMaxPerHourLeast   = "must be at least 1"
	problemCommitMaxPerHourMost    = "must be at most 10000"
	problemCommitMaxPerHourInteger = "must be a whole number"
)

func complete() map[string]string {
	return map[string]string{
		EnvNamespace:      "apps",
		EnvName:           "dashboards",
		EnvStatusIssuer:   issuer,
		EnvStatusAudience: audience,
		EnvStatusSubject:  subject,
		EnvRepoURL:        repoURL,
		EnvSyncDirection:  DirectionBidirectional,
		EnvPodName:        podName,
	}
}

func fromMap(env map[string]string) (Config, error) {
	return FromEnv(func(name string) string { return env[name] })
}

func TestFromEnvReadsTheSettingsAndFillsTheDefaults(t *testing.T) {
	config, err := fromMap(complete())

	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Namespace: "apps", Name: "dashboards", MountPath: DefaultMountPath, RepoURL: repoURL,
		SyncInterval: DefaultSyncInterval, SettleTime: DefaultSettleTime, SyncDirection: DirectionBidirectional, PodName: podName,
		ConflictPolicy: DefaultConflictPolicy, CommitMaxPerHour: DefaultCommitMaxPerHour, SecretScan: DefaultSecretScan,
		LargeFiles: DefaultLargeFiles, MaxFileMiB: DefaultLargeFileMiB,
		StatusAddr:     DefaultStatusAddr,
		StatusIssuer:   issuer,
		StatusAudience: audience,
		StatusSubject:  subject,
		StatusKeysFile: DefaultStatusKeys,
	}
	if !reflect.DeepEqual(config, want) {
		t.Errorf("got %+v\nwant %+v", config, want)
	}
}

func TestFromEnvTakesWhatTheOperatorSets(t *testing.T) {
	env := complete()
	env[EnvMountPath] = "/data/dashboards"
	env[EnvStatusAddr] = "127.0.0.1:9000"
	env[EnvStatusKeysFile] = "/keys/jwks.json"
	env[EnvPullFloorFile] = "/keys/pull-floor"

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.MountPath != "/data/dashboards" || config.StatusAddr != "127.0.0.1:9000" || config.StatusKeysFile != "/keys/jwks.json" ||
		config.PullFloorFile != "/keys/pull-floor" {
		t.Errorf("the settings were not taken: %+v", config)
	}
}

func TestFromEnvTakesTheRepositoryTheBranchAndTheFilesOfTheCredentials(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = sshURL
	env[EnvRepoBranch] = branchRelease
	env[EnvSSHKeyFile] = keyFile
	env[EnvKnownHostsFile] = hostFile

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.RepoURL != sshURL || config.RepoBranch != branchRelease || config.SSHKeyFile != keyFile || config.KnownHostsFile != hostFile {
		t.Errorf("the settings were not taken: %+v", config)
	}
}

func TestFromEnvLeavesTheBranchEmptyForTheDefaultBranchAndTakesFilesItDoesNotNeed(t *testing.T) {
	// An https:// repository has no use for the key and the host keys, and the CRD admits both
	// next to it, so the agent does not refuse them.
	env := complete()
	env[EnvSSHKeyFile] = keyFile
	env[EnvKnownHostsFile] = hostFile

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.RepoBranch != "" || config.RepoURL != repoURL {
		t.Errorf("settings = %+v, want the default branch and the address", config)
	}
}

func TestFromEnvRefusesARepositoryThatCannotBeSyncedWith(t *testing.T) {
	tests := []struct {
		name   string
		change map[string]string
		want   string
	}{
		{"no repository", map[string]string{EnvRepoURL: ""}, EnvRepoURL + " is not set"},
		{"a repository of spaces", map[string]string{EnvRepoURL: " \n"}, EnvRepoURL + " is not set"},
		{"plain http", map[string]string{EnvRepoURL: "http://git.internal/acme/dashboards.git"}, "must not use http://"},
		{"another scheme", map[string]string{EnvRepoURL: "git://example.com/acme/dashboards.git"}, problemScheme},
		{"a local path", map[string]string{EnvRepoURL: "file:///srv/dashboards.git"}, problemScheme},
		{"the scp shorthand", map[string]string{EnvRepoURL: "git@example.com:acme/dashboards.git"}, "explicit scheme"},
		{"no scheme", map[string]string{EnvRepoURL: "example.com/acme/dashboards.git"}, problemScheme},
		{"a space inside", map[string]string{EnvRepoURL: "https://example.com/a b.git"}, problemControl},
		{"a control character", map[string]string{EnvRepoURL: "https://example.com/a\x01b.git"}, problemControl},
		{"an ssh repository without a key", map[string]string{EnvRepoURL: sshURL, EnvKnownHostsFile: hostFile}, EnvSSHKeyFile + " is not set"},
		{"an ssh repository without host keys", map[string]string{EnvRepoURL: sshURL, EnvSSHKeyFile: keyFile}, EnvKnownHostsFile + " is not set"},
		{"an ssh repository with neither", map[string]string{EnvRepoURL: sshURL}, EnvSSHKeyFile + " is not set"},
		{"an ssh repository in capitals without a key", map[string]string{
			EnvRepoURL: "SSH://git@example.com/acme/dashboards.git", EnvKnownHostsFile: hostFile,
		}, EnvSSHKeyFile + " is not set"},
		{"a relative CA bundle", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvCABundleFile: "ca.crt",
		}, EnvCABundleFile + " must be an absolute path"},
		{"a CA bundle for an ssh repository", map[string]string{
			EnvRepoURL: sshURL, EnvSSHKeyFile: keyFile, EnvKnownHostsFile: hostFile, EnvCABundleFile: caFile,
		}, EnvCABundleFile + " is set, and only an https:// repository"},
		{"a webhook with no secret", map[string]string{EnvWebhookProvider: webhookProvider}, EnvWebhookSecretFile + " is not set, and the settings of a webhook are set together"},
		{"a webhook with no provider", map[string]string{EnvWebhookSecretFile: webhookSecretFile}, EnvWebhookProvider + " is not set, and the settings of a webhook are set together"},
		{"a webhook of a provider that is not known", map[string]string{
			EnvWebhookProvider: "Bitbucket", EnvWebhookSecretFile: webhookSecretFile,
		}, EnvWebhookProvider + " must be one of GitHub, GitLab, Gitea"},
		{"a webhook provider in lower case", map[string]string{
			EnvWebhookProvider: "github", EnvWebhookSecretFile: webhookSecretFile,
		}, EnvWebhookProvider + " must be one of GitHub, GitLab, Gitea"},
		{"a relative webhook secret", map[string]string{
			EnvWebhookProvider: webhookProvider, EnvWebhookSecretFile: "secret",
		}, EnvWebhookSecretFile + " must be an absolute path"},
		{"a proxy for an ssh repository", map[string]string{
			EnvRepoURL: sshURL, EnvSSHKeyFile: keyFile, EnvKnownHostsFile: hostFile, EnvHTTPSProxy: proxyAddress,
		}, EnvHTTPSProxy + " is set, and only an https:// repository"},
		{"a proxy with no port", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://proxy.example",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy with an https scheme", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "https://proxy.example:3128",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy with a password", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://user:secret@proxy.example:3128",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy with a path", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://proxy.example:3128/x",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy with a trailing slash", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://proxy.example:3128/",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy at port zero", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://proxy.example:0",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy beyond the last port", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "http://proxy.example:65536",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a proxy with no scheme", map[string]string{
			EnvRepoURL: httpsRepoURL, EnvHTTPSProxy: "proxy.example:3128",
		}, EnvHTTPSProxy + " must be http://host:port"},
		{"a relative key file", map[string]string{EnvSSHKeyFile: "id_ed25519"}, EnvSSHKeyFile + " must be an absolute path"},
		{"a key file that climbs out", map[string]string{EnvSSHKeyFile: "/etc/treebind/../id"}, EnvSSHKeyFile + " must be an absolute path"},
		{"relative host keys", map[string]string{EnvKnownHostsFile: "known_hosts"}, EnvKnownHostsFile + " must be an absolute path"},
		{"a branch that starts with a dash", map[string]string{EnvRepoBranch: "-x"}, EnvRepoBranch + " must not start with '-'"},
		{"a branch with a colon", map[string]string{EnvRepoBranch: "a:b"}, EnvRepoBranch + " must not contain whitespace"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := complete()
			maps.Copy(env, test.change)

			_, err := fromMap(env)

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want a problem that says %q", err, test.want)
			}
		})
	}
}

func TestFromEnvSaysTheMissingFilesOfAnSSHRepositoryWhateverElseIsWrongWithIt(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = "ssh://git@example.com:badport/acme/dashboards.git"

	_, err := fromMap(env)

	if err == nil {
		t.Fatal("an address with a bad port was accepted")
	}
	for _, want := range []string{EnvRepoURL, EnvSSHKeyFile + " is not set", EnvKnownHostsFile + " is not set"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q, and a user would have to fix one problem to meet the next:\n%v", want, err)
		}
	}
}

func TestFromEnvDoesNotAskForTheFilesOfAnAddressThatOnlyStartsLikeSSH(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = "ssl://example.com/acme/dashboards.git"

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), problemScheme) || strings.Contains(err.Error(), EnvSSHKeyFile) {
		t.Errorf("error = %v, want the scheme and nothing about the key", err)
	}
}

func TestFromEnvSaysAMissingRepositoryOnce(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = ""

	_, err := fromMap(env)

	if err == nil || strings.Count(err.Error(), EnvRepoURL) != 1 {
		t.Errorf("error = %v, want one problem about %s: an address that is not there has no scheme to complain of", err, EnvRepoURL)
	}
}

func TestCheckRepositoryURL(t *testing.T) {
	tests := []struct {
		name, url, scheme, want string
	}{
		{"ssh", sshURL, SchemeSSH, ""},
		{"ssh with a port", "ssh://git@example.com:2222/acme/d.git", SchemeSSH, ""},
		{"ssh in capitals, which a stored Treebind can have", "SSH://git@example.com/acme/d.git", SchemeSSH, ""},
		{"https", repoURL, SchemeHTTPS, ""},
		{"https in capitals", "HTTPS://example.com/acme/d.git", SchemeHTTPS, ""},
		{"https with a port and no .git", "https://example.com:8443/acme/d", SchemeHTTPS, ""},
		{"an ssh address without a host, which the CRD refuses and a stored Treebind can have", "ssh:///acme/d.git", SchemeSSH, ""},
		{"http", "http://example.com/acme/d.git", "", "NFR-15"},
		{"http in capitals", "HTTP://example.com/acme/d.git", "", "NFR-15"},
		{"git", "git://example.com/acme/d.git", "", "ssh:// or https://"},
		{"ftp", "ftp://example.com/d.git", "", "ssh:// or https://"},
		{"nothing but a scheme", "ssh:", SchemeSSH, ""},
		{"a tab", "https://example.com/\td", "", "whitespace"},
		{"a DEL", "https://example.com/\x7fd", "", problemControl},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme, err := CheckRepositoryURL(tt.url)

			switch {
			case tt.want == "" && (err != nil || scheme != tt.scheme):
				t.Errorf("CheckRepositoryURL(%q) = %q, %v, want %s", tt.url, scheme, err, tt.scheme)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("CheckRepositoryURL(%q) = %q, %v, want a problem that says %q", tt.url, scheme, err, tt.want)
			}
		})
	}
}

func TestFromEnvRefusesWhatCannotWork(t *testing.T) {
	tests := []struct {
		name   string
		change map[string]string
		want   string
	}{
		{"no namespace", map[string]string{EnvNamespace: ""}, EnvNamespace + " is not set"},
		{"no name", map[string]string{EnvName: ""}, EnvName + " is not set"},
		{"no issuer", map[string]string{EnvStatusIssuer: ""}, EnvStatusIssuer + " is not set"},
		{"no audience", map[string]string{EnvStatusAudience: ""}, EnvStatusAudience + " is not set"},
		{"no subject", map[string]string{EnvStatusSubject: ""}, EnvStatusSubject + " is not set"},
		{"a relative mount path", map[string]string{EnvMountPath: "work"}, EnvMountPath + " must be an absolute path"},
		{"a mount path that climbs out", map[string]string{EnvMountPath: "/work/../etc"}, EnvMountPath + " must be an absolute path"},
		{"a mount path with a double slash", map[string]string{EnvMountPath: "//work"}, EnvMountPath + " must be an absolute path"},
		{"a mount path with a slash at the end", map[string]string{EnvMountPath: "/work/"}, EnvMountPath + " must be an absolute path"},
		{"a relative keys file", map[string]string{EnvStatusKeysFile: "jwks.json"}, EnvStatusKeysFile + " must be an absolute path"},
		{"a keys file that climbs out", map[string]string{EnvStatusKeysFile: "/etc/../jwks.json"}, EnvStatusKeysFile + " must be an absolute path"},
		{"a relative floor file", map[string]string{EnvPullFloorFile: "pull-floor"}, EnvPullFloorFile + " must be an absolute path"},
		{"a floor file that climbs out", map[string]string{EnvPullFloorFile: "/etc/../pull-floor"}, EnvPullFloorFile + " must be an absolute path"},
		{"an address with no port", map[string]string{EnvStatusAddr: "localhost"}, EnvStatusAddr + " must be an address with a port"},
		{"an address that is a port only", map[string]string{EnvStatusAddr: "8080"}, EnvStatusAddr + " must be an address with a port"},
		{"an address with an empty port", map[string]string{EnvStatusAddr: "localhost:"}, EnvStatusAddr + " must be an address with a port"},
		{"a port that is a name", map[string]string{EnvStatusAddr: ":http-alt"}, EnvStatusAddr + " must be an address with a port"},
		{"a port that is too large", map[string]string{EnvStatusAddr: ":99999"}, EnvStatusAddr + " must be an address with a port"},
		{"a negative port", map[string]string{EnvStatusAddr: ":-1"}, EnvStatusAddr + " must be an address with a port"},
		{"a subject that is not a service account", map[string]string{EnvStatusSubject: "admin"}, EnvStatusSubject + " must be a service account"},
		{"a subject with no namespace or name", map[string]string{EnvStatusSubject: "system:serviceaccount:"}, EnvStatusSubject + " must be a service account"},
		{"a subject with no name", map[string]string{EnvStatusSubject: "system:serviceaccount:treebind-system"}, EnvStatusSubject + " must be a service account"},
		{"a subject with an empty name", map[string]string{EnvStatusSubject: "system:serviceaccount:treebind-system:"}, EnvStatusSubject + " must be a service account"},
		{"a subject with too many parts", map[string]string{EnvStatusSubject: subject + ":extra"}, EnvStatusSubject + " must be a service account"},
		{"a user, not a service account", map[string]string{EnvStatusSubject: "system:node:worker-1"}, EnvStatusSubject + " must be a service account"},
		{"four parts that are not a service account", map[string]string{EnvStatusSubject: "system:user:treebind-system:operator"}, EnvStatusSubject + " must be a service account"},
		{"a service account of another kind of subject", map[string]string{EnvStatusSubject: "other:serviceaccount:treebind-system:operator"}, EnvStatusSubject + " must be a service account"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := complete()
			maps.Copy(env, test.change)

			_, err := fromMap(env)

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want a problem that says %q", err, test.want)
			}
		})
	}
}

func TestFromEnvTakesTheSubPathAndLeavesItEmptyWithoutOne(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil || config.SubPath != "" {
		t.Errorf("without TREEBIND_SUB_PATH: %+v, %v, want an empty sub path", config, err)
	}

	env := complete()
	env[EnvSubPath] = nestedSubPath
	config, err = fromMap(env)
	if err != nil || config.SubPath != nestedSubPath {
		t.Errorf("with a sub path: %+v, %v", config, err)
	}
}

// The CRD accepts a sub path with spaces in it, and the operator passes it on as it
// is, so the agent must work in the directory the user named and not in a trimmed one.
func TestFromEnvDoesNotTrimTheSubPath(t *testing.T) {
	env := complete()
	env[EnvSubPath] = " a b "

	config, err := fromMap(env)

	if err != nil || config.SubPath != " a b " {
		t.Errorf("sub path = %q, %v, want it untouched", config.SubPath, err)
	}
}

func TestFromEnvRefusesASubPathThatCannotBeOne(t *testing.T) {
	env := complete()
	env[EnvSubPath] = ".treebind/git"

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), EnvSubPath+" must not start with '.treebind'") {
		t.Errorf("got %v, want the refusal to name the variable and the reason", err)
	}
}

func TestCheckSubPath(t *testing.T) {
	long := strings.Repeat("a", MaxSubPathLength)
	tests := []struct {
		name    string
		subPath string
		want    string // "" means accepted, else what the problem says
	}{
		{"none", "", ""},
		{"a directory", "grafana", ""},
		{"nested directories", nestedSubPath, ""},
		{"a dot inside a name", "release-1.2", ""},
		{"a dot-prefixed name that is not reserved", ".config", ""},
		{"a name that starts like the state directory", ".treebindx", ""},
		{"a dash after the state directory's name", ".treebind-old", ""},
		{"the state directory's name below the first segment", "a/.treebind", ""},
		{"a name with a space", "my dashboards", ""},
		{"spaces around the path", " a ", ""},
		{"a letter of more than one byte", "é/ü", ""},
		{"the longest sub path", long, ""},
		{"the longest sub path of letters of two bytes", strings.Repeat("é", MaxSubPathLength), ""},
		{"one character too many", long + "a", "must be at most 1024 characters"},
		{"an absolute path", "/data", "must be relative"},
		{"a dot", ".", "must not be '.'"},
		{"a backslash", `a\b`, "must not contain a backslash"},
		{"a double slash", "a//b", "must not contain '//'"},
		{"a parent segment", "../etc", badSegment},
		{"a parent segment inside", "a/../b", badSegment},
		{"a parent segment at the end", "a/..", badSegment},
		{"a dot segment", "a/./b", badSegment},
		{"a .git segment", "a/.git/b", badSegment},
		{"a .git directory", ".git", badSegment},
		{"a slash at the end", "a/", "must not end with '/'"},
		{"the state directory", ".treebind", "must not start with '.treebind'"},
		{"below the state directory", ".treebind/git", "must not start with '.treebind'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckSubPath(tt.subPath)

			switch {
			case tt.want == "" && err != nil:
				t.Errorf("CheckSubPath(%q) = %v, want it accepted", tt.subPath, err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("CheckSubPath(%q) = %v, want a problem that says %q", tt.subPath, err, tt.want)
			}
		})
	}
}

// What CheckBranch says, in the words that tell one rule from another.
const (
	problemDots       = "'..' or '@{'"
	problemEnding     = "'.lock', '/' or '.'"
	problemCharacters = "whitespace, control characters"
)

func TestCheckBranch(t *testing.T) {
	long := strings.Repeat("a", MaxBranchLength)
	tests := []struct {
		name   string
		branch string
		want   string // "" means accepted, else what the problem says
	}{
		{"none, which is the default branch", "", ""},
		{"a name", "main", ""},
		{"a name with a slash", branchRelease, ""},
		{"a dot and a dash inside", "feature-1.x", ""},
		{"a letter of more than one byte", "é/ü", ""},
		{"the longest branch", long, ""},
		{"one character too many", long + "a", "must be at most 255 characters"},
		{"two dots", "a..b", problemDots},
		{"a reflog selector", "a@{1}", problemDots},
		{"only an at sign", "@", problemDots},
		{"a leading dash, which Git would take for an option", "-x", "'-' or '/'"},
		{"a leading slash", "/a", "'-' or '/'"},
		{"a .lock ending", "a.lock", problemEnding},
		{"a trailing slash", "a/", problemEnding},
		{"a trailing dot", "a.", problemEnding},
		{"a double slash", "a//b", "'//'"},
		{"a space", "a b", problemCharacters},
		{"a tab", "a\tb", problemCharacters},
		{"a newline", "a\nb", problemCharacters},
		{"a NUL", "a\x00b", problemCharacters},
		{"a DEL", "a\x7fb", problemCharacters},
		{"a tilde", "a~1", problemCharacters},
		{"a caret", "a^", problemCharacters},
		{"a colon, which would end the refspec", "a:b", problemCharacters},
		{"a question mark", "a?", problemCharacters},
		{"an asterisk", "a*", problemCharacters},
		{"a bracket", "a[", problemCharacters},
		{"a backslash", `a\b`, problemCharacters},
		{"a component that starts with a dot", "a/.b", "starts with '.'"},
		{"a first component that starts with a dot", ".a", "starts with '.'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckBranch(tt.branch)

			switch {
			case tt.want == "" && err != nil:
				t.Errorf("CheckBranch(%q) = %v, want it accepted", tt.branch, err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("CheckBranch(%q) = %v, want a problem that says %q", tt.branch, err, tt.want)
			}
		})
	}
}

func TestFromEnvTakesHowToSyncAndWhoThePodIs(t *testing.T) {
	env := complete()
	env[EnvSyncInterval] = "2m"
	env[EnvSyncSettleTime] = "12s"
	env[EnvSyncDirection] = DirectionPull
	env[EnvPodName] = "another-sync-0"

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.SyncInterval != 2*time.Minute || config.SettleTime != 12*time.Second || config.SyncDirection != DirectionPull ||
		config.PodName != "another-sync-0" {
		t.Errorf("the settings were not taken: %+v", config)
	}
}

func TestFromEnvRefusesWhatCannotBeSyncedWith(t *testing.T) {
	tests := []struct {
		name   string
		change map[string]string
		want   string
	}{
		{"no direction", map[string]string{EnvSyncDirection: ""}, EnvSyncDirection + " is not set"},
		{"a direction that is not one", map[string]string{EnvSyncDirection: "push"}, EnvSyncDirection + " must be pull or bidirectional"},
		{"a direction in capitals", map[string]string{EnvSyncDirection: "Pull"}, EnvSyncDirection + " must be pull or bidirectional"},
		{"no pod name", map[string]string{EnvPodName: ""}, EnvPodName + " is not set"},
		{"an interval that is not a duration", map[string]string{EnvSyncInterval: notADuration}, EnvSyncInterval + " must be a duration such as 30s or 5m"},
		{"an interval in days", map[string]string{EnvSyncInterval: "1d"}, EnvSyncInterval + " " + problemDuration},
		{"an interval of nothing but a number", map[string]string{EnvSyncInterval: "30"}, EnvSyncInterval + " " + problemDuration},
		{"an interval below the least", map[string]string{EnvSyncInterval: justUnderASecond}, EnvSyncInterval + " " + problemLeast},
		{"an interval of nothing", map[string]string{EnvSyncInterval: "0s"}, EnvSyncInterval + " " + problemLeast},
		{"a negative interval", map[string]string{EnvSyncInterval: "-30s"}, EnvSyncInterval + " " + problemLeast},
		{"a settle time that is not a duration", map[string]string{EnvSyncSettleTime: notADuration}, EnvSyncSettleTime + " must be a duration such as 5s or 1m"},
		{"a settle time below the least", map[string]string{EnvSyncSettleTime: justUnderASecond}, EnvSyncSettleTime + " " + problemLeast},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := complete()
			maps.Copy(env, test.change)

			_, err := fromMap(env)

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want a problem that says %q", err, test.want)
			}
		})
	}
}

func TestFromEnvSaysABadIntervalWithTheOtherProblems(t *testing.T) {
	env := complete()
	env[EnvSyncInterval] = notADuration
	env[EnvNamespace] = ""

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), EnvSyncInterval) || !strings.Contains(err.Error(), EnvNamespace+" is not set") {
		t.Errorf("error = %v, want both problems at once", err)
	}
}

func TestCheckSyncInterval(t *testing.T) {
	tests := []struct {
		raw  string
		want time.Duration
		err  string
	}{
		{"", DefaultSyncInterval, ""},
		{"30s", 30 * time.Second, ""},
		{"1s", time.Second, ""},
		{"1.5s", 1500 * time.Millisecond, ""},
		{"1m0s", time.Minute, ""},
		{"1h30m", 90 * time.Minute, ""},
		{"2562047h47m16.854775807s", time.Duration(1<<63 - 1), ""},
		{"1000ms", time.Second, ""},
		{justUnderASecond, 0, problemLeast},
		{"0s", 0, problemLeast},
		{"-1s", 0, problemLeast},
		{"0", 0, problemLeast},
		{"30", 0, problemDuration},
		{"1d", 0, problemDuration},
		{" 30s", 0, problemDuration},
		{"30 s", 0, problemDuration},
		{"s", 0, problemDuration},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := CheckSyncInterval(tt.raw)

			switch {
			case tt.err == "" && (err != nil || got != tt.want):
				t.Errorf("CheckSyncInterval(%q) = %v, %v, want %v", tt.raw, got, err, tt.want)
			case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
				t.Errorf("CheckSyncInterval(%q) = %v, %v, want a problem that says %q", tt.raw, got, err, tt.err)
			}
		})
	}
}

func TestCheckSettleTime(t *testing.T) {
	tests := []struct {
		raw  string
		want time.Duration
		err  string
	}{
		{"", DefaultSettleTime, ""},
		{"5s", 5 * time.Second, ""},
		{"1s", time.Second, ""},
		{"1.5s", 1500 * time.Millisecond, ""},
		{"2m", 2 * time.Minute, ""},
		{"2562047h47m16.854775807s", time.Duration(1<<63 - 1), ""},
		{justUnderASecond, 0, problemLeast},
		{"0s", 0, problemLeast},
		{"-5s", 0, problemLeast},
		{"5", 0, problemDuration},
		{"1d", 0, problemDuration},
		{" 5s", 0, problemDuration},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := CheckSettleTime(tt.raw)

			switch {
			case tt.err == "" && (err != nil || got != tt.want):
				t.Errorf("CheckSettleTime(%q) = %v, %v, want %v", tt.raw, got, err, tt.want)
			case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
				t.Errorf("CheckSettleTime(%q) = %v, %v, want a problem that says %q", tt.raw, got, err, tt.err)
			}
		})
	}
}

func TestCheckSyncDirection(t *testing.T) {
	for _, accepted := range []string{DirectionPull, DirectionBidirectional, "pull", "bidirectional"} {
		if err := CheckSyncDirection(accepted); err != nil {
			t.Errorf("CheckSyncDirection(%q) = %v, want it accepted", accepted, err)
		}
	}
	for _, refused := range []string{"", "push", "Pull", " pull", "pull ", "both", "bidirectional "} {
		if err := CheckSyncDirection(refused); err == nil {
			t.Errorf("CheckSyncDirection(%q) was accepted", refused)
		}
	}
}

func TestFromEnvReportsEveryProblemAtOnce(t *testing.T) {
	_, err := fromMap(map[string]string{EnvMountPath: "work", EnvStatusAddr: "nope"})

	if err == nil {
		t.Fatal("an empty environment was accepted")
	}
	for _, want := range []string{
		EnvNamespace + " is not set", EnvName + " is not set", EnvStatusIssuer + " is not set",
		EnvStatusAudience + " is not set", EnvStatusSubject + " is not set",
		EnvMountPath + " must be an absolute path", EnvStatusAddr + " must be an address with a port",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q:\n%v", want, err)
		}
	}
}

func TestFromEnvTrimsWhatAFileOrAManifestLeavesAround(t *testing.T) {
	env := complete()
	env[EnvStatusAudience] = " treebind.example.org/apps/dashboards\n"
	env[EnvStatusSubject] = subject + "\r\n"
	env[EnvStatusIssuer] = "\thttps://kubernetes.default.svc.cluster.local "

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.StatusAudience != audience || config.StatusSubject != subject ||
		config.StatusIssuer != issuer {
		t.Errorf("the values were not trimmed: %+v", config)
	}

	env[EnvName] = " \n"
	if _, err := fromMap(env); err == nil || !strings.Contains(err.Error(), EnvName+" is not set") {
		t.Errorf("a value of only whitespace counts as set: %v", err)
	}
}

func TestPortsFrom0To65535AreValid(t *testing.T) {
	for _, address := range []string{":0", ":1", ":8080", "127.0.0.1:65535", "[::1]:9000", "localhost:80"} {
		env := complete()
		env[EnvStatusAddr] = address
		if _, err := fromMap(env); err != nil {
			t.Errorf("%s was refused: %v", address, err)
		}
	}
}

func TestFromEnvReadsTheCapOnDeletionsAndLeavesItUnsetWhenThereIsNone(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil || config.MaxDeletions != 0 {
		t.Fatalf("MaxDeletions = %d, %v, want 0: the pull has a cap of its own when the setting is not there", config.MaxDeletions, err)
	}

	env := complete()
	env[EnvSyncMaxDeletions] = " 250 "
	config, err = fromMap(env)

	if err != nil || config.MaxDeletions != 250 {
		t.Errorf("MaxDeletions = %d, %v, want 250", config.MaxDeletions, err)
	}
}

func TestFromEnvSaysABadCapOnDeletionsWithTheOtherProblems(t *testing.T) {
	env := complete()
	env[EnvSyncMaxDeletions] = notANumber
	env[EnvNamespace] = ""

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), EnvSyncMaxDeletions) || !strings.Contains(err.Error(), EnvNamespace+" is not set") {
		t.Errorf("error = %v, want both problems at once", err)
	}
}

func TestCheckMaxDeletions(t *testing.T) {
	tests := []struct {
		raw  string
		want int
		err  string
	}{
		{"", 0, ""},
		{"1", 1, ""},
		{"100", 100, ""},
		{"0100", 100, ""},
		{"2147483647", MaxMaxDeletions, ""},
		{"0", 0, problemMaxDeletionsLeast},
		{"00", 0, problemMaxDeletionsLeast},
		{"-1", 0, problemMaxDeletionsInteger},
		{"+5", 0, problemMaxDeletionsInteger},
		{"2147483648", 0, problemMaxDeletionsMost},
		{"99999999999999999999", 0, problemMaxDeletionsMost},
		{"1.5", 0, problemMaxDeletionsInteger},
		{"1e3", 0, problemMaxDeletionsInteger},
		{"0x10", 0, problemMaxDeletionsInteger},
		{"1_000", 0, problemMaxDeletionsInteger},
		{notANumber, 0, problemMaxDeletionsInteger},
		{"5 0", 0, problemMaxDeletionsInteger},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := CheckMaxDeletions(tt.raw)

			switch {
			case tt.err == "" && (err != nil || got != tt.want):
				t.Errorf("CheckMaxDeletions(%q) = %v, %v, want %v", tt.raw, got, err, tt.want)
			case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
				t.Errorf("CheckMaxDeletions(%q) = %v, %v, want a problem that says %q", tt.raw, got, err, tt.err)
			}
		})
	}
}

func TestTheLeastAndTheMostOfTheCapOnDeletionsAreTheOnesOfTheAPI(t *testing.T) {
	if MinMaxDeletions != 1 || MaxMaxDeletions != 1<<31-1 {
		t.Errorf("least = %d, most = %d, want 1 and 2147483647, which the CRD puts on spec.sync.maxDeletions", MinMaxDeletions, MaxMaxDeletions)
	}
}

func TestFromEnvReadsTheConflictPolicyAndDefaultsToFollowRemote(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil || config.ConflictPolicy != ConflictFollowRemote || DefaultConflictPolicy != ConflictFollowRemote {
		t.Fatalf("ConflictPolicy = %q, %v, want followRemote, the default of the CRD, when the operator does not set it", config.ConflictPolicy, err)
	}

	env := complete()
	env[EnvSyncConflictPolicy] = " followLocal\n"
	config, err = fromMap(env)

	if err != nil || config.ConflictPolicy != ConflictFollowLocal {
		t.Errorf("ConflictPolicy = %q, %v, want followLocal", config.ConflictPolicy, err)
	}
}

func TestFromEnvSaysABadConflictPolicyWithTheOtherProblems(t *testing.T) {
	env := complete()
	env[EnvSyncConflictPolicy] = "merge"
	env[EnvNamespace] = ""

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), EnvSyncConflictPolicy+" must be followRemote or followLocal") ||
		!strings.Contains(err.Error(), EnvNamespace+" is not set") {
		t.Errorf("error = %v, want both problems at once", err)
	}
}

func TestCheckConflictPolicy(t *testing.T) {
	for _, accepted := range []string{ConflictFollowRemote, ConflictFollowLocal, "followRemote", "followLocal"} {
		if err := CheckConflictPolicy(accepted); err != nil {
			t.Errorf("CheckConflictPolicy(%q) = %v, want it accepted", accepted, err)
		}
	}
	for _, refused := range []string{"", "followremote", "FollowLocal", " followLocal", "followLocal ", "merge", "local"} {
		if err := CheckConflictPolicy(refused); err == nil {
			t.Errorf("CheckConflictPolicy(%q) was accepted", refused)
		}
	}
}

func TestFromEnvReadsTheLimitOfCommitsInAnHourAndDefaultsToSixty(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil || config.CommitMaxPerHour != 60 || DefaultCommitMaxPerHour != 60 {
		t.Fatalf("CommitMaxPerHour = %d, %v, want 60, the default of the CRD, when the operator does not set it", config.CommitMaxPerHour, err)
	}

	env := complete()
	env[EnvCommitMaxPerHour] = " 12\n"
	config, err = fromMap(env)

	if err != nil || config.CommitMaxPerHour != 12 {
		t.Errorf("CommitMaxPerHour = %d, %v, want 12", config.CommitMaxPerHour, err)
	}
}

func TestFromEnvSaysABadLimitOfCommitsInAnHourWithTheOtherProblems(t *testing.T) {
	env := complete()
	env[EnvCommitMaxPerHour] = notANumber
	env[EnvNamespace] = ""

	_, err := fromMap(env)

	if err == nil || !strings.Contains(err.Error(), EnvCommitMaxPerHour+" "+problemCommitMaxPerHourInteger) ||
		!strings.Contains(err.Error(), EnvNamespace+" is not set") {
		t.Errorf("error = %v, want both problems at once", err)
	}
}

func TestCheckCommitMaxPerHour(t *testing.T) {
	tests := []struct {
		raw  string
		want int
		err  string
	}{
		{"", DefaultCommitMaxPerHour, ""},
		{"1", 1, ""},
		{"60", 60, ""},
		{"0100", 100, ""},
		{"10000", 10000, ""},
		{"0", 0, problemCommitMaxPerHourLeast},
		{"00", 0, problemCommitMaxPerHourLeast},
		{"10001", 0, problemCommitMaxPerHourMost},
		{"99999999999999999999", 0, problemCommitMaxPerHourMost},
		{"-1", 0, problemCommitMaxPerHourInteger},
		{"+5", 0, problemCommitMaxPerHourInteger},
		{"1.5", 0, problemCommitMaxPerHourInteger},
		{"1e3", 0, problemCommitMaxPerHourInteger},
		{"0x10", 0, problemCommitMaxPerHourInteger},
		{"1_000", 0, problemCommitMaxPerHourInteger},
		{notANumber, 0, problemCommitMaxPerHourInteger},
		{"5 0", 0, problemCommitMaxPerHourInteger},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, err := CheckCommitMaxPerHour(tt.raw)

			switch {
			case tt.err == "" && (err != nil || got != tt.want):
				t.Errorf("CheckCommitMaxPerHour(%q) = %v, %v, want %v", tt.raw, got, err, tt.want)
			case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
				t.Errorf("CheckCommitMaxPerHour(%q) = %v, %v, want a problem that says %q", tt.raw, got, err, tt.err)
			}
		})
	}
}

func TestTheLeastTheMostAndTheDefaultOfTheLimitOfCommitsAreTheOnesOfTheAPIAndTheBreaker(t *testing.T) {
	if MinCommitMaxPerHour != 1 || MaxCommitMaxPerHour != 10000 || DefaultCommitMaxPerHour != 60 {
		t.Errorf("least = %d, most = %d, default = %d, want 1, 10000 and 60, which the CRD puts on spec.commit.maxPerHour",
			MinCommitMaxPerHour, MaxCommitMaxPerHour, DefaultCommitMaxPerHour)
	}
	if MinCommitMaxPerHour != breaker.MinLimit || MaxCommitMaxPerHour != breaker.MaxLimit || DefaultCommitMaxPerHour != breaker.DefaultLimit {
		t.Errorf("the breaker takes from %d to %d and defaults to %d, want the same as the settings", breaker.MinLimit, breaker.MaxLimit, breaker.DefaultLimit)
	}
}

func TestFromEnvTakesATokenFileOnlyForAnHTTPSRepository(t *testing.T) {
	const tokenFile = "/etc/treebind/token/token"
	env := complete()
	env[EnvRepoURL] = "https://git.example.com/team/r.git"
	env[EnvTokenFile] = tokenFile
	config, err := fromMap(env)
	if err != nil || config.TokenFile != tokenFile || config.TokenUsername != "" {
		t.Fatalf("FromEnv = %+v, %v, want the token file taken", config, err)
	}
	for _, name := range []string{"a", "x-token-auth", "gitlab+deploy-token-7", "someone@example.com", strings.Repeat("a", 255)} {
		env[EnvTokenUsername] = name
		if config, err = fromMap(env); err != nil || config.TokenUsername != name {
			t.Errorf("FromEnv = %q, %v, want the user name %q taken", config.TokenUsername, err, name)
		}
	}
	for _, name := range []string{"user:b", "user b", "a\npassword=b", "a\x00", "\u00e4", strings.Repeat("a", 256)} {
		env[EnvTokenUsername] = name
		if _, err = fromMap(env); err == nil || !strings.Contains(err.Error(), EnvTokenUsername) {
			t.Errorf("FromEnv = %v, want a problem that names %s for the user name %q", err, EnvTokenUsername, name)
		}
	}

	for name, change := range map[string]func(map[string]string){
		"an ssh repository": func(env map[string]string) {
			env[EnvRepoURL], env[EnvSSHKeyFile], env[EnvKnownHostsFile] = sshURL, keyFile, hostFile
		},
		"a relative file":               func(env map[string]string) { env[EnvTokenFile] = "token" },
		"an ssh key beside":             func(env map[string]string) { env[EnvSSHKeyFile] = keyFile },
		"a user name without the token": func(env map[string]string) { env[EnvTokenUsername] = "a"; delete(env, EnvTokenFile) },
	} {
		t.Run(name, func(t *testing.T) {
			env := complete()
			env[EnvRepoURL] = "https://git.example.com/team/r.git"
			env[EnvTokenFile] = tokenFile
			change(env)
			_, err := fromMap(env)
			if err == nil || !strings.Contains(err.Error(), EnvTokenFile) {
				t.Errorf("FromEnv = %v, want a problem that names %s", err, EnvTokenFile)
			}
		})
	}
}

// exponent is a number that is written with one, which the settings of an App do not take.
const exponent = "1e3"

func TestFromEnvTakesAGitHubAppOnlyWholeAndOnlyForAnHTTPSRepositoryOfOwnerAndName(t *testing.T) {
	const appKeyFile = "/etc/treebind/github-app/private-key.pem"
	app := func(env map[string]string) {
		env[EnvRepoURL] = "https://github.com/acme/dashboards.git"
		env[EnvGitHubAppID], env[EnvGitHubAppInstallationID], env[EnvGitHubAppKeyFile] = "123456", "7890123", appKeyFile
	}
	env := complete()
	app(env)
	config, err := fromMap(env)
	if err != nil || config.GitHubAppID != 123456 || config.GitHubAppInstallationID != 7890123 || config.GitHubAppKeyFile != appKeyFile {
		t.Fatalf("FromEnv = %+v, %v, want the App taken", config, err)
	}
	if plain, err := fromMap(complete()); err != nil || plain.GitHubAppID != 0 || plain.GitHubAppKeyFile != "" {
		t.Errorf("FromEnv with no App = %+v, %v", plain, err)
	}

	for name, test := range map[string]struct {
		change func(map[string]string)
		names  string
	}{
		"no App id":                   {func(e map[string]string) { delete(e, EnvGitHubAppID) }, EnvGitHubAppID},
		"no installation":             {func(e map[string]string) { delete(e, EnvGitHubAppInstallationID) }, EnvGitHubAppInstallationID},
		"no key file":                 {func(e map[string]string) { delete(e, EnvGitHubAppKeyFile) }, EnvGitHubAppKeyFile},
		"an App id of zero":           {func(e map[string]string) { e[EnvGitHubAppID] = "0" }, EnvGitHubAppID},
		"an App id below zero":        {func(e map[string]string) { e[EnvGitHubAppID] = "-3" }, EnvGitHubAppID},
		"an App id of text":           {func(e map[string]string) { e[EnvGitHubAppID] = "abc" }, EnvGitHubAppID},
		"an installation of 1e3":      {func(e map[string]string) { e[EnvGitHubAppInstallationID] = exponent }, EnvGitHubAppInstallationID},
		"a key file that is relative": {func(e map[string]string) { e[EnvGitHubAppKeyFile] = "key.pem" }, EnvGitHubAppKeyFile},
		"an ssh repository": {func(e map[string]string) {
			e[EnvRepoURL], e[EnvSSHKeyFile], e[EnvKnownHostsFile] = sshURL, keyFile, hostFile
		}, EnvGitHubAppKeyFile},
		// Its own message: the ssh key beside would be a problem too, so the case above does not say that the address is.
		"an ssh address with the files that ssh needs, and the App alone": {func(e map[string]string) {
			e[EnvRepoURL], e[EnvKnownHostsFile] = sshURL, hostFile
		}, "only an https:// repository takes a GitHub App"},
		"a token beside":              {func(e map[string]string) { e[EnvTokenFile] = "/etc/treebind/token/token" }, EnvGitHubAppKeyFile},
		"an ssh key beside":           {func(e map[string]string) { e[EnvSSHKeyFile] = keyFile }, EnvGitHubAppKeyFile},
		"an address of no repository": {func(e map[string]string) { e[EnvRepoURL] = "https://github.com/acme" }, EnvGitHubAppKeyFile},
	} {
		t.Run(name, func(t *testing.T) {
			env := complete()
			app(env)
			test.change(env)

			_, err := fromMap(env)

			if err == nil || !strings.Contains(err.Error(), test.names) {
				t.Errorf("FromEnv = %v, want a problem that names %s", err, test.names)
			}
		})
	}
}

// pullRequestBranch is the branch that the commits of a Treebind that makes pull requests are sent to.
const (
	pullRequestBranch = "treebind/apps/team"
	// followedBranch is the branch that the agent follows in the tests of pull requests.
	followedBranch = "main"
)

func TestFromEnvTakesTheBranchOfPullRequestsOnlyForABidirectionalGitHubAppOfTheWholeRepository(t *testing.T) {
	asked := func(env map[string]string) {
		env[EnvRepoURL] = "https://github.com/acme/dashboards.git"
		env[EnvGitHubAppID], env[EnvGitHubAppInstallationID] = "123456", "7890123"
		env[EnvGitHubAppKeyFile] = "/etc/treebind/github-app/private-key.pem"
		env[EnvPullRequestBranch] = pullRequestBranch
	}
	env := complete()
	asked(env)
	config, err := fromMap(env)
	if err != nil || config.PullRequestBranch != pullRequestBranch {
		t.Fatalf("FromEnv = %+v, %v, want the branch of the pull requests taken", config, err)
	}
	// With a followed branch of its own, the branch is still taken.
	env[EnvRepoBranch] = followedBranch
	if config, err := fromMap(env); err != nil || config.PullRequestBranch != pullRequestBranch {
		t.Errorf("FromEnv with a followed branch = %+v, %v, want the branch taken", config, err)
	}
	if plain, err := fromMap(complete()); err != nil || plain.PullRequestBranch != "" {
		t.Errorf("FromEnv with no setting = %+v, %v, want no pull requests", plain, err)
	}

	for name, test := range map[string]struct {
		change func(map[string]string)
		names  string
	}{
		"a Treebind that only pulls": {func(e map[string]string) { e[EnvSyncDirection] = DirectionPull }, "pull requests need " + EnvSyncDirection},
		"no GitHub App": {func(e map[string]string) {
			delete(e, EnvGitHubAppID)
			delete(e, EnvGitHubAppInstallationID)
			delete(e, EnvGitHubAppKeyFile)
			e[EnvTokenFile] = "/etc/treebind/token/token"
		}, "pull requests need a GitHub App"},
		"a directory of the repository":  {func(e map[string]string) { e[EnvRepoPath] = "docs" }, "do not go with " + EnvRepoPath},
		"a branch that is no branch":     {func(e map[string]string) { e[EnvPullRequestBranch] = "x..y" }, EnvPullRequestBranch},
		"a branch that starts with dash": {func(e map[string]string) { e[EnvPullRequestBranch] = "-x" }, EnvPullRequestBranch},
		"a branch that ends with .lock":  {func(e map[string]string) { e[EnvPullRequestBranch] = "x.lock" }, EnvPullRequestBranch},
		"the followed branch": {func(e map[string]string) {
			e[EnvRepoBranch], e[EnvPullRequestBranch] = followedBranch, followedBranch
		}, "clashes with " + EnvRepoBranch},
		"the followed branch in another case": {func(e map[string]string) {
			e[EnvRepoBranch], e[EnvPullRequestBranch] = followedBranch, strings.ToUpper(followedBranch)
		}, "clashes with " + EnvRepoBranch},
		"a branch in the directory of the followed one": {func(e map[string]string) {
			e[EnvRepoBranch], e[EnvPullRequestBranch] = followedBranch, followedBranch+"/pr"
		}, "clashes with " + EnvRepoBranch},
		"a followed branch in the directory of it": {func(e map[string]string) {
			e[EnvRepoBranch], e[EnvPullRequestBranch] = "feature/x", "feature"
		}, "clashes with " + EnvRepoBranch},
	} {
		t.Run(name, func(t *testing.T) {
			env := complete()
			asked(env)
			test.change(env)

			_, err := fromMap(env)

			if err == nil || !strings.Contains(err.Error(), test.names) {
				t.Errorf("FromEnv = %v, want a problem that says %q", err, test.names)
			}
		})
	}
}

const caFile = "/etc/treebind/ca/ca.crt"

func TestFromEnvTakesTheCertificateAuthoritiesOfAnHTTPSRepository(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = httpsRepoURL
	env[EnvCABundleFile] = caFile

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.CABundleFile != caFile {
		t.Errorf("CABundleFile = %q, want %q", config.CABundleFile, caFile)
	}
}

const (
	webhookSecretFile = "/etc/treebind/webhook/secret"
	webhookProvider   = "GitHub"
)

func TestFromEnvTakesTheWebhookOfAProvider(t *testing.T) {
	for _, provider := range []string{"GitHub", "GitLab", "Gitea"} {
		env := complete()
		env[EnvWebhookProvider] = provider
		env[EnvWebhookSecretFile] = webhookSecretFile

		config, err := fromMap(env)

		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if config.WebhookProvider != provider || config.WebhookSecretFile != webhookSecretFile {
			t.Errorf("%s: webhook = %q, %q, want the provider and the secret file", provider, config.WebhookProvider, config.WebhookSecretFile)
		}
	}
}

func TestFromEnvHasNoWebhookWhenNoneIsSet(t *testing.T) {
	config, err := fromMap(complete())

	if err != nil {
		t.Fatal(err)
	}
	if config.WebhookProvider != "" || config.WebhookSecretFile != "" {
		t.Errorf("webhook = %q, %q, want none", config.WebhookProvider, config.WebhookSecretFile)
	}
}

// anyHookSetting is how an error names the settings of the hook when the call itself refuses them.
const anyHookSetting = "TREEBIND_HOOK_*"

// withHook is a complete environment with a hook after a pull, and with the changes.
func withHook(changes map[string]string) map[string]string {
	env := complete()
	env[EnvHookService], env[EnvHookPort], env[EnvHookPath] = "node-red", "1880", "/flows"
	maps.Copy(env, changes)
	return env
}

func TestFromEnvTakesTheHookAfterAPull(t *testing.T) {
	least := notify.Options{
		Namespace: complete()[EnvNamespace], Name: complete()[EnvName], Service: "node-red", Port: 1880, Path: "/flows", Method: "POST", Timeout: DefaultHookTimeout,
	}
	config, err := fromMap(withHook(nil))
	if err != nil {
		t.Fatal(err)
	}
	if config.PostPull == nil || !reflect.DeepEqual(*config.PostPull, least) {
		t.Errorf("hook = %+v, want %+v", config.PostPull, least)
	}

	config, err = fromMap(withHook(map[string]string{
		EnvHookMethod: "PUT", EnvHookTimeout: "30s", EnvHookPayload: HookPayloadChangedPaths,
		EnvHookHeaders: `[{"name":"X-A","value":"$(HOME) a"},{"name":"X-B","value":""}]`, EnvHookPaths: `["flows.json"]`,
		EnvHookTokenFile: "/etc/treebind/hook/token",
	}))
	if err != nil {
		t.Fatal(err)
	}
	all := least
	all.Method, all.Timeout, all.ChangedPaths, all.TokenFile = "PUT", 30*time.Second, true, "/etc/treebind/hook/token"
	all.Headers, all.Paths = []notify.Header{{Name: "X-A", Value: "$(HOME) a"}, {Name: "X-B"}}, []string{"flows.json"}
	if config.PostPull == nil || !reflect.DeepEqual(*config.PostPull, all) {
		t.Errorf("hook = %+v, want %+v", config.PostPull, all)
	}

	config, err = fromMap(withHook(map[string]string{EnvHookUsernameFile: "/etc/treebind/hook/username", EnvHookPasswordFile: "/etc/treebind/hook/password"}))
	if err != nil {
		t.Fatal(err)
	}
	if config.PostPull.UsernameFile != "/etc/treebind/hook/username" || config.PostPull.PasswordFile != "/etc/treebind/hook/password" {
		t.Errorf("hook = %+v, want it with the files of the user", config.PostPull)
	}
}

// A setting of the call without the Service is one that would be passed over in silence.
func TestFromEnvRefusesEachSettingOfAHookWithNoService(t *testing.T) {
	for _, env := range []string{EnvHookPort, EnvHookPath, EnvHookMethod, EnvHookHeaders, EnvHookTokenFile, EnvHookUsernameFile, EnvHookPasswordFile,
		EnvHookPaths, EnvHookPayload, EnvHookTimeout} {
		settings := complete()
		settings[env] = "x"
		if _, err := fromMap(settings); err == nil || !strings.Contains(err.Error(), EnvHookService+" is not set, and "+env+" is") {
			t.Errorf("%s alone: got %v, want an error that names it", env, err)
		}
	}
}

func TestFromEnvRefusesAHookThatCannotBeRight(t *testing.T) {
	for name, test := range map[string]struct {
		changes map[string]string
		says    string
	}{
		"no Service":              {map[string]string{EnvHookService: ""}, EnvHookService + " is not set"},
		"only a token":            {map[string]string{EnvHookService: "", EnvHookPort: "", EnvHookPath: "", EnvHookTokenFile: "/a"}, EnvHookService + " is not set"},
		"a port that is a name":   {map[string]string{EnvHookPort: "http"}, EnvHookPort + " must be a whole number"},
		"a port that is too high": {map[string]string{EnvHookPort: "70000"}, anyHookSetting},
		"a Service elsewhere":     {map[string]string{EnvHookService: "a.b"}, anyHookSetting},
		"a time that is none":     {map[string]string{EnvHookTimeout: "soon"}, EnvHookTimeout + " must be a duration"},
		"a time that is too long": {map[string]string{EnvHookTimeout: "2m"}, anyHookSetting},
		"another payload":         {map[string]string{EnvHookPayload: "Everything"}, EnvHookPayload + " must be"},
		"headers that are none":   {map[string]string{EnvHookHeaders: `{"a":"b"}`}, EnvHookHeaders + " must be a JSON array"},
		"a header with a typo":    {map[string]string{EnvHookHeaders: `[{"name":"X","valeu":"y"}]`}, EnvHookHeaders + " must be a JSON array"},
		"headers and more":        {map[string]string{EnvHookHeaders: `[] []`}, EnvHookHeaders + " must be a JSON array"},
		"a relative user":         {map[string]string{EnvHookUsernameFile: "a", EnvHookPasswordFile: "/b"}, EnvHookUsernameFile + " must be an absolute path"},
		"a relative password":     {map[string]string{EnvHookUsernameFile: "/a", EnvHookPasswordFile: "b"}, EnvHookPasswordFile + " must be an absolute path"},
		"a header of the agent":   {map[string]string{EnvHookHeaders: `[{"name":"Treebind-Name","value":"x"}]`}, anyHookSetting},
		"patterns that are none":  {map[string]string{EnvHookPaths: `["/a"]`}, EnvHookPaths + " has a pattern"},
		"a relative token":        {map[string]string{EnvHookTokenFile: "token"}, EnvHookTokenFile + " must be an absolute path"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fromMap(withHook(test.changes))
			if err == nil || !strings.Contains(err.Error(), test.says) {
				t.Errorf("got the error %v, want one that says %q", err, test.says)
			}
		})
	}
}

const (
	proxyAddress = "http://proxy.example:3128"
	httpsRepoURL = "https://example.com/acme/dashboards.git"
)

func TestFromEnvTakesTheProxyOfAnHTTPSRepository(t *testing.T) {
	env := complete()
	env[EnvRepoURL] = httpsRepoURL
	env[EnvHTTPSProxy] = proxyAddress

	config, err := fromMap(env)

	if err != nil {
		t.Fatal(err)
	}
	if config.HTTPSProxy != proxyAddress {
		t.Errorf("HTTPSProxy = %q, want %q", config.HTTPSProxy, proxyAddress)
	}
}

func TestFromEnvReadsTheLimitOfAFileThatIsCommittedAndDefaultsToLeavingOutAbove100MiB(t *testing.T) {
	config, err := fromMap(complete())
	if err != nil || config.LargeFiles != LargeFilesLeaveOut || config.MaxFileMiB != 100 || DefaultLargeFileMiB != 100 {
		t.Fatalf("LargeFiles = %q, MaxFileMiB = %d, %v, want leaveOut and 100, the defaults of the CRD, when the operator does not set them",
			config.LargeFiles, config.MaxFileMiB, err)
	}

	env := complete()
	env[EnvCommitLargeFiles] = LargeFilesDisabled
	env[EnvCommitMaxFileMiB] = " 250\n"
	config, err = fromMap(env)

	if err != nil || config.LargeFiles != LargeFilesDisabled || config.MaxFileMiB != 250 {
		t.Errorf("LargeFiles = %q, MaxFileMiB = %d, %v, want disabled and 250", config.LargeFiles, config.MaxFileMiB, err)
	}
}

func TestFromEnvSaysABadLimitOfAFileWithTheOtherProblems(t *testing.T) {
	env := complete()
	env[EnvCommitLargeFiles] = "warn"
	env[EnvCommitMaxFileMiB] = notANumber
	env[EnvNamespace] = ""

	_, err := fromMap(env)

	for _, want := range []string{EnvCommitLargeFiles + " must be leaveOut or disabled", EnvCommitMaxFileMiB + " " + problemMaxDeletionsInteger,
		EnvNamespace + " is not set"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q among the problems", err, want)
		}
	}
}

func TestCheckLargeFiles(t *testing.T) {
	for _, ok := range []string{LargeFilesLeaveOut, LargeFilesDisabled} {
		if err := CheckLargeFiles(ok); err != nil {
			t.Errorf("CheckLargeFiles(%q) = %v", ok, err)
		}
	}
	for _, refused := range []string{"", "warn", "LeaveOut", " leaveOut", "off"} {
		if err := CheckLargeFiles(refused); err == nil {
			t.Errorf("CheckLargeFiles(%q) was accepted", refused)
		}
	}
}

func TestCheckMaxFileMiB(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
		err  string
	}{
		{"", DefaultLargeFileMiB, ""},
		{"1", 1, ""},
		{"100", 100, ""},
		{"1024", 1024, ""},
		{"0", 0, "must be at least 1"},
		{"1025", 0, "must be at most 1024"},
		{"99999999999", 0, "must be at most 1024"},
		{"-1", 0, problemMaxDeletionsInteger},
		{"+5", 0, problemMaxDeletionsInteger},
		{"1e2", 0, problemMaxDeletionsInteger},
		{"0x10", 0, problemMaxDeletionsInteger},
		{"1_0", 0, problemMaxDeletionsInteger},
		{"ten", 0, problemMaxDeletionsInteger},
	} {
		got, err := CheckMaxFileMiB(tc.raw)
		if tc.err == "" && (err != nil || got != tc.want) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("CheckMaxFileMiB(%q) = %d, %v, want %d, %q", tc.raw, got, err, tc.want, tc.err)
		}
	}
}
