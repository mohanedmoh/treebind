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
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// HostKey is the key of the repository's host that ssh did not accept. Only values of fixed shapes are in it, so that
// it can go into a message whatever else the connection said.
type HostKey struct {
	// Host is the name under which ssh looked in known_hosts: the host of the address in lower case, and
	// "[host]:port" for a port other than 22.
	Host string
	// Mismatch means that known_hosts lists keys for the host and the one that was offered is none of them. Without
	// it known_hosts lists no key for the host.
	Mismatch bool
	// Type is the type of the key that was offered, as ssh names it, such as ED25519.
	Type string
	// Fingerprint is the SHA256 fingerprint of that key. ssh says it only with Mismatch.
	Fingerprint string
}

// HostKeyRefused returns what ssh said of the host key when err is the Error of a command whose connection ssh ended
// because known_hosts does not have the key that the host offered, and false otherwise. A key that known_hosts marks
// as revoked is not one of these (docs/adr/0056).
func HostKeyRefused(err error) (*HostKey, bool) {
	e, ok := errors.AsType[*Error](err)
	if !ok || e.HostKey == nil {
		return nil, false
	}
	return e.HostKey, true
}

// The words of OpenSSH with StrictHostKeyChecking=yes and of Git after it, with LC_ALL=C, as the ssh of the agent
// image writes them.
const (
	sshVerificationFailed = "Host key verification failed."
	gitCouldNotRead       = "fatal: Could not read from remote repository."
)

var (
	unknownHostKey     = regexp.MustCompile(`^No ([A-Z0-9-]+) host key is known for (\S+) and you have requested strict checking\.$`)
	offeredKeyType     = regexp.MustCompile(`^The fingerprint for the ([A-Z0-9-]+) key sent by the remote host is$`)
	offeredFingerprint = regexp.MustCompile(`^(SHA256:[A-Za-z0-9+/]{43})\.$`)
)

// refusedHostKey says whether the standard error of a command that asked host over ssh ends a connection for its host
// key, and returns nil when it does not.
//
// A remote writes part of the standard error, so the words are only read where ssh writes them: the verdict is a
// whole line that names the host of the repository, with the last words of ssh and of Git in the two lines after it.
// Nothing is read when the repository spoke through Git, with a "remote:" line or an error that it sent, or when the
// host refused a login: ssh had accepted its key then. A host whose key was accepted can still write the same lines
// to its error stream, which says no more than that its key should be checked (docs/adr/0056).
func refusedHostKey(host, stderr string) *HostKey {
	if host == "" || authenticationFailed("", stderr) {
		return nil
	}
	lines := strings.Split(stderr, "\n")
	for i, line := range lines {
		// ssh ends its own lines with CR LF, and Git with LF.
		lines[i] = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "remote:") || strings.HasPrefix(line, "fatal: remote error:") {
			return nil
		}
	}
	changed := "Host key for " + host + " has changed and you have requested strict checking."
	for i := 0; i+2 < len(lines); i++ {
		if lines[i+1] != sshVerificationFailed || lines[i+2] != gitCouldNotRead {
			continue
		}
		if lines[i] == changed {
			key := &HostKey{Host: host, Mismatch: true}
			key.Type, key.Fingerprint = offeredKey(lines[:i])
			return key
		}
		if m := unknownHostKey.FindStringSubmatch(lines[i]); m != nil && m[2] == host {
			return &HostKey{Host: host, Type: m[1]}
		}
	}
	return nil
}

// offeredKey returns the type and the fingerprint of the key that ssh says the host sent, both empty when it does not
// say both in the shape that is known.
func offeredKey(lines []string) (keyType, fingerprint string) {
	for i := 0; i+1 < len(lines); i++ {
		of := offeredKeyType.FindStringSubmatch(lines[i])
		is := offeredFingerprint.FindStringSubmatch(lines[i+1])
		if of != nil && is != nil {
			return of[1], is[1]
		}
	}
	return "", ""
}

// sshHostName returns the name under which ssh looks in known_hosts for the host of the repository that a command of
// these arguments asks, or "" for a command that asks no repository over ssh.
func sshHostName(args []string) string {
	// Only a command that asks a repository has an address after its "--": what another command has there is a path or
	// a revision, which has no scheme.
	i := slices.Index(args, "--")
	if i < 0 || i+1 >= len(args) {
		return ""
	}
	address, err := url.Parse(args[i+1])
	if err != nil || address.Scheme != "ssh" || address.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(address.Hostname())
	if port := address.Port(); port != "" && port != "22" {
		return "[" + host + "]:" + port
	}
	return host
}
