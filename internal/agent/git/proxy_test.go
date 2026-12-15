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
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// connectProxy is a proxy of the test: it records the head of each request, and either opens a tunnel to the host that
// the request names or, with refuse set to a status such as "403 Forbidden", answers with it.
type connectProxy struct {
	listener net.Listener
	refuse   string

	mu    sync.Mutex
	heads []string
}

func newConnectProxy(t *testing.T, refuse string) *connectProxy {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(hostA, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", hostA, err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &connectProxy{listener: listener, refuse: refuse}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go p.handle(conn)
		}
	}()
	return p
}

// address is how a Treebind names the proxy.
func (p *connectProxy) address() string { return "http://" + p.listener.Addr().String() }

// requests returns the heads of the requests so far.
func (p *connectProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.heads...)
}

func (p *connectProxy) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	var head strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		head.WriteString(line)
		if line == "\r\n" {
			break
		}
	}
	p.mu.Lock()
	p.heads = append(p.heads, head.String())
	p.mu.Unlock()
	if p.refuse != "" {
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", p.refuse)
		return
	}
	words := strings.Fields(head.String())
	if len(words) < 2 || words[0] != "CONNECT" {
		return
	}
	upstream, err := net.Dial("tcp", words[1])
	if err != nil {
		_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer func() { _ = upstream.Close() }()
	_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	ended := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, reader); ended <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); ended <- struct{}{} }()
	<-ended
}

// listenerThatCounts takes connections on the loopback address and closes them, and counts them.
func listenerThatCounts(t *testing.T) (address string, connections *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(hostA, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", hostA, err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	connections = new(atomic.Int32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = conn.Close()
		}
	}()
	return listener.Addr().String(), connections
}

func TestGitReachesTheHostThroughTheProxyWithAConnectOnly(t *testing.T) {
	f := newTokenFixture(t)
	proxy := newConnectProxy(t, "")
	runner := f.runner(func(o *Options) { o.HTTPSProxy = proxy.address() })

	if err := f.run(runner, cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}

	heads := proxy.requests()
	if len(heads) == 0 {
		t.Fatal("nothing went through the proxy")
	}
	want := "CONNECT " + f.server.Listener.Addr().String() + " HTTP/1.1"
	for _, head := range heads {
		if first, _, _ := strings.Cut(head, "\r\n"); first != want {
			t.Errorf("the proxy was sent %q, want %q", first, want)
		}
		lower := strings.ToLower(head)
		if strings.Contains(lower, "authorization") || strings.Contains(head, "r.git") || strings.Contains(head, tokenRight) {
			t.Errorf("the proxy was sent more than the host to open a tunnel to: %q", head)
		}
	}
	if !f.server.gotToken(tokenRight) {
		t.Error("the host did not get the token through the tunnel")
	}
}

func TestWithoutAProxyNothingGoesThroughOne(t *testing.T) {
	f := newTokenFixture(t)
	proxy := newConnectProxy(t, "")

	if err := f.run(f.runner(), cmdLsRemote, "--", f.url()); err != nil {
		t.Fatal(err)
	}

	if heads := proxy.requests(); len(heads) != 0 {
		t.Errorf("the proxy that was not given was sent %q", heads)
	}
}

func TestAProxyThatTheEnvironmentOrTheRepositoryNamesIsNeverUsed(t *testing.T) {
	for name, tc := range map[string]struct {
		// set puts the hostile proxy where the test says, and returns the environment that plain Git has to be given to
		// show that Git would use it there.
		set func(f *tokenFixture, hostile string) []string
		// scoped is set for a setting that a proxy of the Runner does not beat: Git lets a setting for the address win
		// over one for every address, wherever each is set. The Git directory check refuses the section that holds it,
		// before Git starts, and the agent turns that check on for every Runner.
		scoped bool
	}{
		"the repository config": {set: func(f *tokenFixture, hostile string) []string {
			f.repo.config("http.proxy", "http://"+hostile)
			return nil
		}},
		"the repository config for the address": {scoped: true, set: func(f *tokenFixture, hostile string) []string {
			f.repo.config("http."+f.server.origin()+"/.proxy", "http://"+hostile)
			return nil
		}},
		"the repository config for the remote of the address": {scoped: true, set: func(f *tokenFixture, hostile string) []string {
			f.repo.config("remote."+f.url()+".proxy", "http://"+hostile)
			return nil
		}},
		"the environment of the agent": {set: func(f *tokenFixture, hostile string) []string {
			// The test binary has them, as the agent could have them, and a Runner builds its environment from nothing.
			for _, variable := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
				t.Setenv(variable, "http://"+hostile)
			}
			return []string{"HTTPS_PROXY=http://" + hostile}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)
			hostile, connections := listenerThatCounts(t)
			env := tc.set(f, hostile)

			_, _ = f.repo.plainErr(f.repo.env(append([]string{"GIT_SSL_CAINFO=" + f.ca.bundle}, env...)...), cmdLsRemote, f.url())
			if connections.Load() == 0 {
				t.Fatal("plain Git did not use the proxy, so the test proves nothing")
			}

			for _, given := range []bool{false, true} {
				connections.Store(0)
				good := newConnectProxy(t, "")
				runner := f.runner(func(o *Options) {
					o.VerifyGitDir = tc.scoped
					if given {
						o.HTTPSProxy = good.address()
					}
				})
				err := f.run(runner, cmdLsRemote, "--", f.url())
				if tc.scoped {
					if _, ok := errors.AsType[*GitDirError](err); !ok {
						t.Errorf("proxy given: %v: got %v, want the Git directory refused before Git starts", given, err)
					}
				} else if err != nil {
					t.Errorf("proxy given: %v: %v", given, err)
				}
				if n := connections.Load(); n != 0 {
					t.Errorf("proxy given: %v: %d connections went to the proxy that the %s names", given, n, name)
				}
				if wantThrough := given && !tc.scoped; wantThrough != (len(good.requests()) != 0) {
					t.Errorf("proxy given: %v: the proxy that was given was sent %d requests", given, len(good.requests()))
				}
			}
		})
	}
}

func TestAProxyThatRefusesTheTunnelIsUnexplained(t *testing.T) {
	for _, refuse := range []string{"403 Forbidden", "407 Proxy Authentication Required", "502 Bad Gateway"} {
		t.Run(refuse, func(t *testing.T) {
			f := newTokenFixture(t)
			proxy := newConnectProxy(t, refuse)
			runner := f.runner(func(o *Options) { o.HTTPSProxy = proxy.address() })

			err := f.run(runner, cmdLsRemote, "--", f.url())

			wantGitFailure(t, err, "")
			if got := AnswerOf(err); got != HostUnexplained {
				t.Errorf("AnswerOf = %v, want HostUnexplained: the host did not answer, and a probe tells why", got)
			}
			if CertificateNotTrusted(err) || AuthenticationFailed(err) {
				t.Errorf("a proxy that refuses is told for a certificate or a credential: %v", err)
			}
			if n := len(f.server.seen()); n != 0 {
				t.Errorf("the host was asked %d times through a proxy that refused", n)
			}
		})
	}
}

func TestNewRefusesAProxyAddressThatIsNotOne(t *testing.T) {
	r := newRepo(t, outsideWork)
	for _, address := range []string{
		"proxy:3128", "http://proxy", "https://proxy:3128", "http://u:p@proxy:3128", "http://proxy:3128/", "http://proxy:0",
		"http://proxy:3128 -c core.sshCommand=x",
	} {
		_, err := New(Options{GitDir: r.gitDir, WorkTree: r.work, Git: r.git, HTTPSProxy: address, AllowGitDirInWorkTree: true})
		if err == nil || !strings.Contains(err.Error(), "HTTPSProxy") {
			t.Errorf("New with the proxy %q: %v, want an error that names HTTPSProxy", address, err)
		}
	}
}
