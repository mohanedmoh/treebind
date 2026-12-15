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

package reach

import (
	"bytes"
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// proxyRequest is what a connection to the proxy of a test sent: the head of its request, which ends at the first empty
// line, and how many bytes came after it before the probe closed the connection.
type proxyRequest struct {
	head string
	rest int64
}

// testProxy is a proxy of the loopback address that answers every request with reply, and then waits for the probe to
// close the connection, or closes it itself when close is set. It writes nothing when reply is empty.
type testProxy struct {
	address  string // http://127.0.0.1:<port>
	port     string
	requests chan proxyRequest
}

func startProxy(t *testing.T, reply string, closeAfterReply bool) *testProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on the loopback address: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	proxy := &testProxy{address: "http://127.0.0.1:" + port, port: port, requests: make(chan proxyRequest, 8)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				var got []byte
				buf := make([]byte, 4096)
				for !bytes.Contains(got, []byte("\r\n\r\n")) {
					_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
					n, err := conn.Read(buf)
					got = append(got, buf[:n]...)
					if err != nil {
						proxy.requests <- proxyRequest{head: string(got)}
						return
					}
				}
				end := bytes.Index(got, []byte("\r\n\r\n")) + len("\r\n\r\n")
				request := proxyRequest{head: string(got[:end]), rest: int64(len(got) - end)}
				if reply != "" {
					_, _ = io.WriteString(conn, reply)
				}
				if !closeAfterReply {
					_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
					n, _ := io.Copy(io.Discard, conn)
					request.rest += n
				}
				proxy.requests <- request
			}()
		}
	}()
	return proxy
}

// request returns what the proxy was sent, once the connection that sent it has ended.
func (p *testProxy) request(t *testing.T) proxyRequest {
	t.Helper()
	select {
	case request := <-p.requests:
		return request
	case <-time.After(3 * time.Second):
		t.Fatal("the proxy was sent nothing, or the probe did not close its connection")
		return proxyRequest{}
	}
}

func TestAProbeThroughAProxyAsksItForTheHostAndSendsNothingMore(t *testing.T) {
	for name, tc := range map[string]struct{ address, head string }{
		"a name":            {"https://git.example.test:8443/owner/repo.git", "CONNECT git.example.test:8443 HTTP/1.1\r\nHost: git.example.test:8443\r\n\r\n"},
		"the port of https": {"https://git.example.test/owner/repo.git", "CONNECT git.example.test:443 HTTP/1.1\r\nHost: git.example.test:443\r\n\r\n"},
		"an IPv6 address":   {"https://[::1]/owner/repo.git", "CONNECT [::1]:443 HTTP/1.1\r\nHost: [::1]:443\r\n\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			proxy := startProxy(t, "HTTP/1.1 200 Connection established\r\n\r\n", false)
			// The name of the Git host goes to the proxy as it is: the probe does not look it up, and the proxy is an
			// address, which needs no lookup either.
			dns := fakeDNS(t, func(query []byte) []byte {
				t.Errorf("a name was looked up through DNS, but the proxy is an address and the host is the proxy's to look up")
				return noSuchName(query)
			})

			got := Prober{StepTimeout: step, Resolver: dns, Proxy: proxy.address}.Probe(context.Background(), tc.address)

			if got.Reason != ReasonReachable || !strings.Contains(got.Message, "the proxy") {
				t.Errorf("Probe = %+v, want Reachable with a message that says the proxy opened it", got)
			}
			request := proxy.request(t)
			if request.head != tc.head || request.rest != 0 {
				t.Errorf("the proxy was sent %q and then %d bytes, want %q and nothing more", request.head, request.rest, tc.head)
			}
		})
	}
}

func TestAProxyThatRefusesTheTunnelIsProxyRefused(t *testing.T) {
	long := strings.Repeat("a", 200)
	for name, tc := range map[string]struct {
		reply string
		// closes is set for a proxy that closes the connection after its reply.
		closes bool
		// within is the longest that the probe may take: the line that never ends does not hold it for the step.
		within time.Duration
		// quoted is a part of the status line that the message has to quote.
		quoted string
	}{
		"403":                    {"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n", false, timedStep / 2, "403"},
		"407":                    {"HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"p\"\r\n\r\n", false, timedStep / 2, "407"},
		"502":                    {"HTTP/1.1 502 Bad Gateway\r\n\r\n", true, timedStep / 2, "502"},
		"HTTP/1.0 and 503":       {"HTTP/1.0 503 Service Unavailable\r\n\r\n", false, timedStep / 2, "503"},
		"something else":         {"SSH-2.0-OpenSSH_9.6\r\n", false, timedStep / 2, "SSH-2.0"},
		"a closed connection":    {"", true, timedStep / 2, ""},
		"a line that never ends": {strings.Repeat("x", 600), false, timedStep / 2, ""},
		"a long status line":     {"HTTP/1.1 403 " + long + "\r\n\r\n", false, timedStep / 2, "403"},
		"control characters":     {"HTTP/1.1 403 \x01\x1b[31mForbidden\x7f\xff\r\n\r\n", false, timedStep / 2, "403"},
	} {
		t.Run(name, func(t *testing.T) {
			proxy := startProxy(t, tc.reply, tc.closes)
			began := time.Now()

			got := Prober{StepTimeout: timedStep, Proxy: proxy.address}.Probe(context.Background(), "https://git.example.test/x.git")

			if got.Reason != ReasonProxyRefused || !strings.Contains(got.Message, "the proxy") {
				t.Errorf("Probe = %+v, want ProxyRefused with a message that says the proxy", got)
			}
			if took := time.Since(began); took > tc.within {
				t.Errorf("the probe took %v, want it to end with the answer, within %v", took, tc.within)
			}
			if !strings.Contains(got.Message, tc.quoted) {
				t.Errorf("the message %q does not quote %q of the answer", got.Message, tc.quoted)
			}
			for i := 0; i < len(got.Message); i++ {
				if c := got.Message[i]; c < 0x20 || c > 0x7e {
					t.Errorf("the message %q holds the byte 0x%02x, which a log line of the agent cannot take as it is", got.Message, c)
					break
				}
			}
			if name == "a long status line" {
				// The line is cut to 100 characters: "HTTP/1.1 403 " and 87 more.
				if !strings.Contains(got.Message, strings.Repeat("a", 87)) || strings.Contains(got.Message, strings.Repeat("a", 88)) {
					t.Errorf("the message %q does not quote the line cut to 100 characters", got.Message)
				}
			}
			proxy.request(t)
		})
	}
}

func TestAProxyThatNeverAnswersIsConnectionTimedOut(t *testing.T) {
	const limit = 150 * time.Millisecond
	proxy := startProxy(t, "", false)
	began := time.Now()

	got := Prober{StepTimeout: limit, Proxy: proxy.address}.Probe(context.Background(), "https://git.example.test/x.git")

	took := time.Since(began)
	if got.Reason != ReasonConnectionTimedOut || !strings.Contains(got.Message, "the proxy") || !strings.Contains(got.Message, "did not answer") {
		t.Errorf("Probe = %+v, want ConnectionTimedOut with a message that says that the proxy did not answer", got)
	}
	if took < limit || took > limit+time.Second {
		t.Errorf("the probe took %v, want the step of %v for the answer", took, limit)
	}
	if request := proxy.request(t); request.rest != 0 {
		t.Errorf("the probe sent %d bytes after its request", request.rest)
	}
}

func TestAProxyThatCannotBeReachedSaysTheProxy(t *testing.T) {
	t.Run("a port that nothing listens on", func(t *testing.T) {
		got := Prober{StepTimeout: step, Proxy: "http://127.0.0.1:" + closedPort(t)}.Probe(context.Background(), "https://git.example.test/x.git")
		if got.Reason != ReasonConnectionRefused || !strings.Contains(got.Message, "the proxy") {
			t.Errorf("Probe = %+v, want ConnectionRefused with a message that says the proxy", got)
		}
	})
	t.Run("a name that does not resolve", func(t *testing.T) {
		dns := fakeDNS(t, noSuchName)
		got := Prober{StepTimeout: 5 * time.Second, Resolver: dns, Proxy: "http://proxy.example.invalid:3128"}.
			Probe(context.Background(), "https://git.example.test/x.git")
		if got.Reason != ReasonHostNotResolved || !strings.Contains(got.Message, "the proxy proxy.example.invalid") {
			t.Errorf("Probe = %+v, want HostNotResolved for the name of the proxy and not the one of the host", got)
		}
		if strings.Contains(got.Message, "git.example.test") {
			t.Errorf("the message %q names the host of the repository, which the proxy was not asked about", got.Message)
		}
	})
}

func TestAProxyAddressThatIsNotOneIsNotProbed(t *testing.T) {
	got := Prober{StepTimeout: step, Proxy: "http://proxy.example.test"}.Probe(context.Background(), "https://git.example.test/x.git")
	if got.Reason != "" || got.Message == "" {
		t.Errorf("Probe = %+v, want no reason and a message: the probe cannot tell", got)
	}
}

func TestTheGrammarOfAProxyAddress(t *testing.T) {
	for _, tc := range []struct{ address, host, port string }{
		{"http://proxy.corp.example:3128", "proxy.corp.example", "3128"},
		{"http://10.0.0.1:1", "10.0.0.1", "1"},
		{"http://[::1]:65535", "::1", "65535"},
		{"http://proxy:8080", "proxy", "8080"},
		{"http://squid-1.proxy.svc.cluster.local:3128", "squid-1.proxy.svc.cluster.local", "3128"},
		{"http://a:80", "a", "80"},
		{"http://0.0.0.0:80", "0.0.0.0", "80"},
		{"http://255.255.255.255:80", "255.255.255.255", "80"},
		{"http://[" + documentationV6 + "]:3128", documentationV6, "3128"},
		{"http://[::ffff:10.0.0.1]:3128", "::ffff:10.0.0.1", "3128"},
		{"http://[::]:3128", "::", "3128"},
	} {
		host, port, err := ProxyTarget(tc.address)
		if err != nil || host != tc.host || port != tc.port {
			t.Errorf("ProxyTarget(%q) = %q, %q, %v; want %q, %q", tc.address, host, port, err, tc.host, tc.port)
		}
	}
	for _, address := range []string{
		"http://proxy:3128/", "http://u:p@proxy:3128", "http://proxy", "https://proxy:3128", "http://proxy:0",
		"http://proxy:65536", "http://proxy:3128/x", "proxy:3128", "", "http://:3128", "http://proxy:3128?x=1",
		"http://proxy:3128#x", "http://-proxy:3128", "http://proxy.:3128", "http://[::1]:", "http://proxy:+80",
		// Numbers that libcurl reads as an address of another form than the dotted quad that it was written in:
		// 010.0.0.1 is 8.0.0.1, and the probe would look the same text up as a name.
		"http://010.0.0.1:3128", "http://2130706433:3128", "http://127.1:3128", "http://1.2.3:3128",
		"http://0x7f000001:3128", "http://0x7f.0.0.1:3128", "http://256.1.1.1:3128", "http://1.2.3.4.5:3128",
		"http://proxy.1:3128",
		// Names with an empty part, and brackets that hold no IPv6 address.
		"http://a..b:3128", "http://.a:3128", "http://[:]:3128", "http://[.]:3128", "http://[1:2]:3128", "http://[]:3128",
	} {
		if host, port, err := ProxyTarget(address); err == nil {
			t.Errorf("ProxyTarget(%q) = %q, %q, want an error", address, host, port)
		}
	}
}

func TestTheTimeoutOfAProbeCoversTheAnswerOfAProxy(t *testing.T) {
	if Timeout != 3*StepTimeout {
		t.Errorf("Timeout = %v, want three steps: the lookup, the connection and the answer of a proxy", Timeout)
	}
}
