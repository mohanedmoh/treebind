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
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sshServer is a real sshd on the loopback, run as the user of the test. It lets no one log in: what these tests are
// about comes before a login, and a login that is refused shows that the key of the host was accepted.
type sshServer struct {
	// name is what ssh looks up in known_hosts, and url an address of the server.
	name, url string
	// ed25519 and rsa are the public host keys of the server, as a line of known_hosts has them after the name.
	ed25519, rsa string
	// fingerprint is that of the ed25519 key.
	fingerprint string
}

// newKey makes a key pair at path and returns its public key, as known_hosts has it.
func newKey(t *testing.T, keygen, path, keyType string) string {
	t.Helper()
	if out, err := exec.Command(keygen, "-q", "-t", keyType, "-N", "", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	public, err := os.ReadFile(path + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(public))
	return fields[0] + " " + fields[1]
}

func startSSHServer(t *testing.T) sshServer {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		sshd = "/usr/sbin/sshd"
		if _, err := os.Stat(sshd); err != nil {
			t.Skip("sshd is not installed")
		}
	}
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	// ssh refuses to run for a user that has no passwd entry (ADR 0010).
	if out, err := exec.Command(sshName, "-G", "example.invalid").CombinedOutput(); err != nil {
		t.Skipf("ssh does not run as this user: %v: %s", err, out)
	}

	dir := tempDir(t)
	server := sshServer{
		ed25519: newKey(t, keygen, filepath.Join(dir, "ed25519"), "ed25519"),
		rsa:     newKey(t, keygen, filepath.Join(dir, "rsa"), "rsa"),
	}
	listed, err := exec.Command(keygen, "-l", "-f", filepath.Join(dir, "ed25519.pub")).Output()
	if err != nil {
		t.Fatal(err)
	}
	server.fingerprint = strings.Fields(string(listed))[1]

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on the loopback: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.name = fmt.Sprintf("[127.0.0.1]:%d", port)
	server.url = fmt.Sprintf("ssh://nobody@127.0.0.1:%d/r.git", port)

	config := filepath.Join(dir, "sshd_config")
	if err := os.WriteFile(config, fmt.Appendf(nil, "Port %d\nListenAddress 127.0.0.1\nHostKey %s\nHostKey %s\n"+
		"PidFile %s\nAuthorizedKeysFile /dev/null\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n",
		port, filepath.Join(dir, "ed25519"), filepath.Join(dir, "rsa"), filepath.Join(dir, "sshd.pid")), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	daemon := exec.Command(sshd, "-D", "-e", "-f", config)
	daemon.Stderr = log
	if err := daemon.Start(); err != nil {
		t.Skipf("sshd does not start: %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- daemon.Wait() }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-ended:
			t.Skipf("sshd does not run as this user: %v: %s", err, log)
		default:
		}
		connection, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = connection.Close()
			break
		}
		if time.Now().After(deadline) {
			_ = daemon.Process.Kill()
			<-ended
			t.Fatalf("sshd does not answer: %v: %s", err, log)
		}
	}
	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		<-ended
	})
	return server
}

// The words and what ssh does with the lines of known_hosts are those of the ssh that runs the test. docs/host-keys.md
// says what these cases show.
func TestARealSSHAgainstKnownHosts(t *testing.T) {
	server := startSSHServer(t)
	r := newRepo(t, outsideWork)
	known := filepath.Join(r.root, "known_hosts")
	program, err := exec.LookPath(sshName)
	if err != nil {
		t.Skip("ssh is not installed")
	}
	// One Runner for every case: ssh reads the file again at each connection.
	runner := r.runner(func(o *Options) { o.SSH = SSH{Program: program, KnownHostsFile: known} })
	other := newKey(t, "ssh-keygen", filepath.Join(r.root, "other"), "ed25519")
	otherRSA := newKey(t, "ssh-keygen", filepath.Join(r.root, "otherrsa"), "rsa")
	otherECDSA := newKey(t, "ssh-keygen", filepath.Join(r.root, "otherecdsa"), "ecdsa")

	connect := func(lines ...string) error {
		t.Helper()
		var file strings.Builder
		for _, key := range lines {
			file.WriteString(server.name + " " + key + "\n")
		}
		if err := os.WriteFile(known, []byte(file.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := r.run(runner, cmdLsRemote, "--", server.url)
		if err == nil {
			t.Fatal("a server that lets no one in let the command through")
		}
		return err
	}

	mismatch := HostKey{Host: server.name, Mismatch: true, Type: typeED25519, Fingerprint: server.fingerprint}
	unknown := HostKey{Host: server.name, Type: typeED25519}
	for name, c := range map[string]struct {
		lines []string
		// want is nil when ssh accepts the key of the host, which the refused login shows.
		want *HostKey
	}{
		"no line for the host": {nil, &unknown},
		"another key":          {[]string{other}, &mismatch},
		// ssh calls it a changed key although the host never had one of the type that is listed.
		"only a key of a type that the host lacks": {[]string{otherECDSA}, &mismatch},
		"the key":                               {[]string{server.ed25519}, nil},
		"the old key and the new one":           {[]string{other, server.ed25519}, nil},
		"the preferred type right, another old": {[]string{server.ed25519, otherRSA}, nil},
		// ssh settles on a type before it sees a key, and does not go on to another type that is right.
		"the preferred type old, another right": {[]string{other, server.rsa}, &mismatch},
		"only the other type of the host":       {[]string{server.rsa}, nil},
	} {
		err := connect(c.lines...)
		got, refused := HostKeyRefused(err)
		switch {
		case c.want == nil && (refused || !AuthenticationFailed(err)):
			t.Errorf("%s: %v, want ssh to accept the host and the host to refuse the login", name, err)
		case c.want != nil && !refused:
			t.Errorf("%s: %v, want %+v", name, err, *c.want)
		case c.want != nil && *got != *c.want:
			t.Errorf("%s: %+v, want %+v", name, *got, *c.want)
		}
	}
}

// The lines of known_hosts that decide trust in other ways than a key per host: none of them makes ssh accept a host
// that the file does not vouch for (docs/host-keys.md, ADR 0005). An empty file and one that is not there trust nothing, a
// key that is marked @revoked is refused even beside the same key unmarked, a @cert-authority line does not vouch for a
// host that offers a plain key, and a hashed line is the line it hashes.
func TestARealSSHTrustsOnlyWhatKnownHostsVouchesFor(t *testing.T) {
	server := startSSHServer(t)
	r := newRepo(t, outsideWork)
	program, err := exec.LookPath(sshName)
	if err != nil {
		t.Skip("ssh is not installed")
	}
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	known := filepath.Join(r.root, "known_hosts")
	runner := r.runner(func(o *Options) { o.SSH = SSH{Program: program, KnownHostsFile: known} })
	authority := newKey(t, keygen, filepath.Join(r.root, "authority"), "ed25519")

	// connect writes the file, or removes it when content is nil, hashes it when asked, and asks the server.
	connect := func(content []string, hashed bool) error {
		t.Helper()
		if content == nil {
			if err := os.Remove(known); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(known, []byte(strings.Join(content, "")), 0o600); err != nil {
			t.Fatal(err)
		}
		if hashed {
			if out, err := exec.Command(keygen, "-H", "-f", known).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		_, err := r.run(runner, cmdLsRemote, "--", server.url)
		if err == nil {
			t.Fatal("a server that lets no one in let the command through")
		}
		return err
	}
	line := func(prefix, key string) string { return prefix + server.name + " " + key + "\n" }

	for name, c := range map[string]struct {
		content []string
		hashed  bool
		// accepted is true when ssh accepts the key of the host, which the refused login shows.
		accepted bool
	}{
		"an empty file":                          {content: []string{}},
		"no file":                                {content: nil},
		"the key marked revoked":                 {content: []string{line("@revoked ", server.ed25519)}},
		"the key marked revoked, and plain too":  {content: []string{line("@revoked ", server.ed25519), line("", server.ed25519)}},
		"an authority for a host with plain key": {content: []string{line("@cert-authority ", authority)}},
		"the key, hashed":                        {content: []string{line("", server.ed25519)}, hashed: true, accepted: true},
	} {
		err := connect(c.content, c.hashed)
		_, refused := HostKeyRefused(err)
		switch {
		case c.accepted && (refused || !AuthenticationFailed(err)):
			t.Errorf("%s: %v, want ssh to accept the host and the host to refuse the login", name, err)
		case !c.accepted && AuthenticationFailed(err):
			t.Errorf("%s: %v, want ssh to refuse the host before it logs in", name, err)
		}
	}
}
