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

package git

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	hostName    = "git.example.test"
	hostAddress = "ssh://git@git.example.test/srv/sample.git"
	offered     = "SHA256:QV1Ff/hUIJzvGFyuSoNQMxOqRqCTjiY4WMxNPm9AXHI"
	hostOnPort  = "[git.example.test]:2222"
	typeED25519 = "ED25519"

	// gitGaveUp is what Git writes after ssh has ended without a connection.
	gitGaveUp = "fatal: Could not read from remote repository.\n\n" +
		"Please make sure you have the correct access rights\nand the repository exists.\n"
)

// changedKey is what OpenSSH 10.6p2, the ssh of the agent image, wrote for a key that is none of the ones that known_hosts
// lists for the host, taken from a connection to a real sshd. ssh ends its own lines with CR LF, but for the one that
// introduces the fingerprint.
func changedKey(host, keyType, listedType string) string {
	const banner = "@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\r\n"
	return banner +
		"@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\r\n" +
		banner +
		"IT IS POSSIBLE THAT SOMEONE IS DOING SOMETHING NASTY!\r\n" +
		"Someone could be eavesdropping on you right now (man-in-the-middle attack)!\r\n" +
		"It is also possible that a host key has just been changed.\r\n" +
		"The fingerprint for the " + keyType + " key sent by the remote host is\n" +
		offered + ".\r\n" +
		"Please contact your system administrator.\r\n" +
		"Add correct host key in /etc/treebind/known-hosts/known_hosts to get rid of this message.\r\n" +
		"Offending " + listedType + " key in /etc/treebind/known-hosts/known_hosts:1\r\n" +
		"Host key for " + host + " has changed and you have requested strict checking.\r\n" +
		"Host key verification failed.\r\n" +
		gitGaveUp
}

// unknownKey is what it wrote for a host that known_hosts lists no key for.
func unknownKey(host string) string {
	return "No ED25519 host key is known for " + host + " and you have requested strict checking.\r\n" +
		"Host key verification failed.\r\n" + gitGaveUp
}

// revokedKey is what it wrote for a key that known_hosts marks as revoked.
const revokedKey = "@       WARNING: REVOKED HOST KEY DETECTED!               @\r\n" +
	"The ED25519 host key for git.example.test is marked as revoked.\r\n" +
	"ED25519 host key for git.example.test was revoked and you have requested strict checking.\r\n" +
	"Host key verification failed.\r\n" + gitGaveUp

func TestTheWordsOfARefusedHostKey(t *testing.T) {
	mismatch := HostKey{Host: hostName, Mismatch: true, Type: typeED25519, Fingerprint: offered}
	unknown := HostKey{Host: hostName, Type: typeED25519}
	cases := map[string]struct {
		host, stderr string
		want         *HostKey
	}{
		"a key that is not the one listed": {hostName, changedKey(hostName, typeED25519, typeED25519), &mismatch},
		// ssh says "changed" too when the only keys listed are of another type than the one offered.
		"keys of another type are listed": {hostName, changedKey(hostName, typeED25519, "RSA"), &mismatch},
		"an RSA key": {hostName, changedKey(hostName, "RSA", "RSA"),
			&HostKey{Host: hostName, Mismatch: true, Type: "RSA", Fingerprint: offered}},
		"another port": {hostOnPort, changedKey(hostOnPort, typeED25519, typeED25519),
			&HostKey{Host: hostOnPort, Mismatch: true, Type: typeED25519, Fingerprint: offered}},
		"a host that is not listed": {hostName, unknownKey(hostName), &unknown},
		"a warning of ssh before": {hostName, "** WARNING: connection is not using a post-quantum key exchange algorithm.\r\n" +
			unknownKey(hostName), &unknown},
		// A later release could word the lines before the verdict otherwise, which costs the fingerprint and not the reason.
		"a changed key without the fingerprint": {hostName,
			"Host key for git.example.test has changed and you have requested strict checking.\r\n" +
				"Host key verification failed.\r\n" + gitGaveUp,
			&HostKey{Host: hostName, Mismatch: true}},
		"a fingerprint that is no fingerprint": {hostName,
			strings.Replace(changedKey(hostName, typeED25519, typeED25519), offered+".", "hunter2.", 1),
			&HostKey{Host: hostName, Mismatch: true}},

		"a command that asks no ssh host": {"", changedKey(hostName, typeED25519, typeED25519), nil},
		// A host that relays what its own ssh said to a backend names the backend.
		"the words about another host":     {hostName, changedKey("backend.internal", typeED25519, typeED25519), nil},
		"another host without a key":       {hostName, unknownKey("backend.internal"), nil},
		"the host on another port":         {hostOnPort, unknownKey(hostName), nil},
		"a longer name that ends the same": {"example.test", unknownKey(hostName), nil},
		// What the repository sends through Git starts with "remote:", and it is not read.
		"the words from the repository": {hostName, "remote: " + strings.ReplaceAll(
			strings.TrimSuffix(unknownKey(hostName), "\n"), "\n", "\nremote: ") + "\n", nil},
		"the words after the repository spoke": {hostName, "remote: Enumerating objects\n" + unknownKey(hostName), nil},
		"the words after an error that the repository sent": {hostName,
			"fatal: remote error: refused\n" + unknownKey(hostName), nil},
		"the verdict in the middle of a line": {hostName, "ERROR: " + unknownKey(hostName), nil},
		"the verdict without the end of ssh": {hostName,
			"No ED25519 host key is known for git.example.test and you have requested strict checking.\r\n" + gitGaveUp, nil},
		"other words after the verdict": {hostName,
			"No ED25519 host key is known for git.example.test and you have requested strict checking.\r\n" +
				"Connection closed by remote host\r\n" + gitGaveUp, nil},
		"ssh's last words without a verdict": {hostName, "Host key verification failed.\r\n" + gitGaveUp, nil},
		"words after the end of ssh": {hostName,
			"No ED25519 host key is known for git.example.test and you have requested strict checking.\r\n" +
				"Host key verification failed.\r\nfatal: the remote end hung up unexpectedly\n", nil},
		"a host that cannot be reached": {hostName, "ssh: connect to host git.example.test port 22: Connection refused\r\n" +
			gitGaveUp, nil},
		"a revoked key":         {hostName, revokedKey, nil},
		"a key that is refused": {hostName, "git@git.example.test: Permission denied (publickey).\r\n" + gitGaveUp, nil},
		"a login that was refused after the words": {hostName, unknownKey(hostName) +
			"git@git.example.test: Permission denied (publickey).\r\n", nil},
	}
	for name, c := range cases {
		got := refusedHostKey(c.host, c.stderr)
		switch {
		case c.want == nil && got != nil:
			t.Errorf("%s: %+v, want no refused host key", name, *got)
		case c.want != nil && got == nil:
			t.Errorf("%s: no refused host key, want %+v", name, *c.want)
		case c.want != nil && *got != *c.want:
			t.Errorf("%s: %+v, want %+v", name, *got, *c.want)
		}
	}
}

func TestTheNameThatSSHLooksUpIsTheOneOfTheAddress(t *testing.T) {
	// The names are the ones that OpenSSH 10.6p2 wrote for these addresses.
	for address, want := range map[string]string{
		hostAddress:                          hostName,
		"ssh://git.example.test/r.git":       hostName,
		"ssh://git@GIT.Example.TEST/r.git":   hostName,
		"ssh://git@git.example.test:22/r":    hostName,
		"ssh://git@git.example.test:2222/r":  hostOnPort,
		"ssh://git@git.example.test./r":      "git.example.test.",
		"ssh://git@192.0.2.7/r":              "192.0.2.7",
		"ssh://git@[2001:DB8::1]/r":          "2001:db8::1",
		"ssh://git@[2001:db8::1]:2222/r":     "[2001:db8::1]:2222",
		"https://git.example.test/r.git":     "",
		"git@git.example.test:acme/r.git":    "",
		"/srv/sample.git":                    "",
		"ssh:///r":                           "",
		"ssh://git@git.example.test:port/r2": "",
	} {
		for _, command := range []string{cmdLsRemote, cmdFetch, cmdPush} {
			if got := sshHostName([]string{command, "--", address, branchSide}); got != want {
				t.Errorf("sshHostName(%s -- %q) = %q, want %q", command, address, got, want)
			}
		}
	}
	for _, args := range [][]string{{cmdCheckout, "--", "dashboards/a.json"}, {cmdStatus}, {cmdFetch, "--"}, nil} {
		if got := sshHostName(args); got != "" {
			t.Errorf("sshHostName(%q) = %q, want none", args, got)
		}
	}
}

func TestACommandThatSSHRefusedTheHostKeyOfSaysSo(t *testing.T) {
	r := newRepo(t, outsideWork)
	// An ssh that writes what OpenSSH writes for the host that it is asked for, and ends as OpenSSH does.
	program := r.root + "/fake/" + sshName
	r.scriptAt(program, fmt.Sprintf("printf '%%s' '%s' >&2\nexit 255", changedKey(hostName, typeED25519, typeED25519)))
	runner := r.runner(func(o *Options) { o.SSH = SSH{Program: program} })

	for _, args := range [][]string{
		{cmdLsRemote, "--", hostAddress},
		{cmdFetch, "--", hostAddress},
		{cmdPush, flagPorcelain, "--", hostAddress, "HEAD:refs/heads/main"},
	} {
		_, err := r.run(runner, args...)
		wantGitFailure(t, err, "Host key verification failed.")
		got, ok := HostKeyRefused(err)
		if want := (HostKey{Host: hostName, Mismatch: true, Type: typeED25519, Fingerprint: offered}); !ok || *got != want {
			t.Errorf("%s: HostKeyRefused = %+v, %v, want %+v", args[0], got, ok, want)
		}
		if AuthenticationFailed(err) {
			t.Errorf("%s: a refused host key is an authentication failure: %v", args[0], err)
		}
	}

	if _, ok := HostKeyRefused(errors.New("Host key verification failed.")); ok {
		t.Error("an error that is not a Git command's is a refused host key")
	}
}
