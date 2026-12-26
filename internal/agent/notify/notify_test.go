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

package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/agent/leak"
)

const (
	commit = "0123456789abcdef0123456789abcdef01234567"
	token  = "not-a-real-token"
	// serviceAddress is the address of the Service of the options in the domain of the cluster that testdata/resolv.conf has.
	serviceAddress = "node-red.home.svc.cluster.example.:1880"
	// clusterLocal is the domain that most clusters have.
	clusterLocal = "cluster.local"
	dialOp       = "dial"

	flowsFile = "flows.json"
	otherFile = "a.txt"

	network  = "tcp"
	closedIt = "closed the connection"
)

// request is what the application saw of one call.
type request struct {
	method, uri, host, body string
	length                  int64
	header                  http.Header
	// last says that the connection ends with the request.
	last bool
}

// application is a server that stands for the application behind the Service, and keeps what it was asked.
type application struct {
	*httptest.Server
	mu       sync.Mutex
	requests []request
	dialled  []string
}

// serve starts an application that answers with the handler, after it kept the request.
func serve(t *testing.T, answer http.HandlerFunc) *application {
	t.Helper()
	a := &application{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.requests = append(a.requests, request{
			method: r.Method, uri: r.RequestURI, host: r.Host, body: string(body), length: r.ContentLength, header: r.Header.Clone(), last: r.Close,
		})
		a.mu.Unlock()
		if answer != nil {
			answer(w, r)
		}
	}))
	t.Cleanup(a.Close)
	return a
}

// dial goes to the application whatever the address is, and keeps the address.
func (a *application) dial(ctx context.Context, network, address string) (net.Conn, error) {
	a.mu.Lock()
	a.dialled = append(a.dialled, address)
	a.mu.Unlock()
	return new(net.Dialer).DialContext(ctx, network, a.Listener.Addr().String())
}

func (a *application) seen() []request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// options is a hook of the Service node-red, to be changed by a test.
func options(a *application) Options {
	o := Options{
		Namespace: "home", Name: "flows", Service: "node-red", Port: 1880, Path: "/flows", Timeout: 10 * time.Second,
		ResolvConf: filepath.Join("testdata", "resolv.conf"),
	}
	if a != nil {
		o.Dial = a.dial
	}
	return o
}

func caller(t *testing.T, o Options) *Caller {
	t.Helper()
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// failure is the *Error of a call that is to fail with the reason.
func failure(t *testing.T, err error, reason string) *Error {
	t.Helper()
	failed, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("got the error %v, want an *Error with the reason %s", err, reason)
	}
	if failed.Reason != reason {
		t.Fatalf("got the reason %s (%s), want %s", failed.Reason, failed.Message, reason)
	}
	return failed
}

func file(t *testing.T, content string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "secret")
	write(t, name, content)
	return name
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheCallIsOneRequestToTheServiceOfTheNamespace(t *testing.T) {
	// A proxy of the environment is not for a Service of the cluster.
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	t.Setenv("http_proxy", "http://proxy.invalid:3128")
	a := serve(t, nil)
	o := options(a)
	o.Path = "/flows?full=1"
	o.Headers = []Header{{Name: "Node-RED-Deployment-Type", Value: "reload"}}
	answer, err := caller(t, o).Call(t.Context(), Change{Commit: commit, Paths: []string{flowsFile}})
	if err != nil {
		t.Fatal(err)
	}
	if !answer.Called || answer.Status != http.StatusOK {
		t.Errorf("got the answer %+v, want a call that was answered with 200", answer)
	}
	requests := a.seen()
	if len(requests) != 1 {
		t.Fatalf("the application got %d requests, want 1", len(requests))
	}
	got := requests[0]
	if got.method != http.MethodPost || got.uri != "/flows?full=1" || got.host != "node-red.home.svc:1880" {
		t.Errorf("got %s %s of the host %s, want POST /flows?full=1 of node-red.home.svc:1880", got.method, got.uri, got.host)
	}
	if got.body != "" || got.length != 0 {
		t.Errorf("got a body of %d bytes %q, want none", got.length, got.body)
	}
	for name, want := range map[string]string{
		"Node-Red-Deployment-Type": "reload", HeaderCommit: commit, HeaderName: "home/flows", "User-Agent": "treebind-agent",
	} {
		if values := got.header.Values(name); !slices.Equal(values, []string{want}) {
			t.Errorf("the header %s is %q, want %q", name, values, want)
		}
	}
	if !got.last {
		t.Error("the connection is kept after the call, and nothing makes a second one on it")
	}
	for _, name := range []string{"Authorization", "Content-Type", "Accept-Encoding"} {
		if values, there := got.header[name]; there {
			t.Errorf("the request has the header %s %q, want none", name, values)
		}
	}
	if !slices.Equal(a.dialled, []string{serviceAddress}) {
		t.Errorf("the agent connected to %q, want the Service alone", a.dialled)
	}
}

func TestACallWithNoKnownCommitHasNoHeaderOfIt(t *testing.T) {
	a := serve(t, nil)
	o := options(a)
	o.Method = http.MethodPut
	if _, err := caller(t, o).Call(t.Context(), Change{}); err != nil {
		t.Fatal(err)
	}
	got := a.seen()[0]
	if values, there := got.header[HeaderCommit]; there || got.method != http.MethodPut {
		t.Errorf("got %s with the commit %q, want PUT with none", got.method, values)
	}
}

func TestTheCredentialsAreReadAtEachCall(t *testing.T) {
	bearer, username, password := file(t, "first\n"), file(t, "admin"), file(t, "a pass:word\r\n")
	for name, test := range map[string]struct {
		set    func(*Options)
		change string
		want   []string
	}{
		"a token": {
			set: func(o *Options) { o.TokenFile = bearer }, change: bearer,
			want: []string{"Bearer first", "Bearer second"},
		},
		"a user": {
			set: func(o *Options) { o.UsernameFile, o.PasswordFile = username, password }, change: password,
			want: []string{"Basic YWRtaW46YSBwYXNzOndvcmQ=", "Basic YWRtaW46c2Vjb25k"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, nil)
			o := options(a)
			test.set(&o)
			c := caller(t, o)
			if _, err := c.Call(t.Context(), Change{Commit: commit}); err != nil {
				t.Fatal(err)
			}
			write(t, test.change, "second")
			if _, err := c.Call(t.Context(), Change{Commit: commit}); err != nil {
				t.Fatal(err)
			}
			for i, got := range a.seen() {
				if value := got.header.Get("Authorization"); value != test.want[i] {
					t.Errorf("call %d had the Authorization %q, want %q", i+1, value, test.want[i])
				}
			}
		})
	}
}

func TestCredentialsThatCannotBeUsedSendNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "token")
	for name, set := range map[string]func(*Options){
		"no Secret":                    func(o *Options) { o.TokenFile = missing },
		"an empty token":               func(o *Options) { o.TokenFile = file(t, "\n") },
		"a token of two lines":         func(o *Options) { o.TokenFile = file(t, token+"\nmore") },
		"a token with a space":         func(o *Options) { o.TokenFile = file(t, "Bearer "+token) },
		"a token that is a binary":     func(o *Options) { o.TokenFile = file(t, token+"\x00") },
		"a token that is a large file": func(o *Options) { o.TokenFile = file(t, strings.Repeat("a", maxSecret+1)) },
		"no user":                      func(o *Options) { o.UsernameFile, o.PasswordFile = missing, file(t, token) },
		"no password":                  func(o *Options) { o.UsernameFile, o.PasswordFile = file(t, "admin"), missing },
		"a user with a colon":          func(o *Options) { o.UsernameFile, o.PasswordFile = file(t, "ad:min"), file(t, token) },
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, nil)
			o := options(a)
			set(&o)
			_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
			failed := failure(t, err, ReasonUnauthorized)
			if strings.Contains(failed.Error(), token) || strings.Contains(failed.Error(), "ad:min") {
				t.Errorf("the error holds the credential: %s", failed)
			}
			if n := len(a.seen()); n != 0 {
				t.Errorf("the application got %d requests, want none", n)
			}
		})
	}
}

// Where a redirect leads to is not read, so one that leads nowhere is a refusal like any other.
func TestARedirectThatCannotBeReadIsARefusal(t *testing.T) {
	for _, location := range []string{"", "http://[bad/login", "/%zz", "http://node-red:port/"} {
		a := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		})
		answer, err := caller(t, options(a)).Call(t.Context(), Change{Commit: commit})
		if failed := failure(t, err, ReasonRefused); !answer.Called || !strings.Contains(failed.Message, "302") {
			t.Errorf("Location %q: got the answer %+v and the message %q, want a call that was answered with 302", location, answer, failed.Message)
		}
	}
}

func TestTheStatusOfTheAnswerDecides(t *testing.T) {
	for status, reason := range map[int]string{
		200: "", 202: "", 204: "", 299: "",
		300: ReasonRefused, 301: ReasonRefused, 307: ReasonRefused, 399: ReasonRefused, 400: ReasonRefused, 404: ReasonRefused, 405: ReasonRefused, 500: ReasonRefused, 503: ReasonRefused,
		401: ReasonUnauthorized, 403: ReasonUnauthorized,
	} {
		t.Run(http.StatusText(status)+" "+reason, func(t *testing.T) {
			a := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(status)
			})
			answer, err := caller(t, options(a)).Call(t.Context(), Change{Commit: commit})
			if n := len(a.seen()); n != 1 {
				t.Errorf("the application got %d requests, want 1: no redirect is followed and nothing is tried twice", n)
			}
			if !answer.Called || answer.Status != status {
				t.Errorf("got the answer %+v, want a call that was answered with %d", answer, status)
			}
			if reason == "" {
				if err != nil {
					t.Fatalf("the call failed: %v", err)
				}
				return
			}
			failed := failure(t, err, reason)
			if strings.Contains(failed.Message, "elsewhere") {
				t.Errorf("the message has what the application said: %s", failed.Message)
			}
			if got, want := strings.Contains(failed.Message, "redirects are not followed"), status < 400; got != want {
				t.Errorf("the message says that redirects are not followed = %t, want %t: %s", got, want, failed.Message)
			}
		})
	}
}

// The query of the path is where somebody may have put a key, and the message is in the status of the Treebind.
func TestTheMessageOfARefusalSaysWhatToLookAt(t *testing.T) {
	for name, test := range map[string]struct {
		set  func(*Options)
		says string
	}{
		"no credentials": {func(*Options) {}, "the hook has no credentials"},
		"a token":        {func(o *Options) { o.TokenFile = file(t, token) }, "check the credentials"},
		"a user":         {func(o *Options) { o.UsernameFile, o.PasswordFile = file(t, "admin"), file(t, token) }, "check the credentials"},
	} {
		a := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
		o := options(a)
		o.Path = "/reload?key=of-the-query"
		test.set(&o)
		_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
		failed := failure(t, err, ReasonUnauthorized)
		if !strings.HasPrefix(failed.Message, "POST /reload of node-red.home.svc:1880 was answered with 403 Forbidden: ") ||
			!strings.Contains(failed.Message, test.says) || strings.Contains(failed.Message, "of-the-query") {
			t.Errorf("%s: got the message %q, want the call without its query, and %q", name, failed.Message, test.says)
		}
	}
}

func TestAnApplicationThatDoesNotAnswerIsGivenUp(t *testing.T) {
	release := make(chan struct{})
	a := serve(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	o := options(a)
	c := caller(t, o)
	c.timeout = 50 * time.Millisecond
	_, err := c.Call(t.Context(), Change{Commit: commit})
	_ = failure(t, err, ReasonTimedOut)

	c.timeout = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err = c.Call(ctx, Change{Commit: commit}); !errors.Is(err, context.Canceled) {
		t.Errorf("got the error %v of a call that was stopped, want one that says so", err)
	}
	if _, isFailure := errors.AsType[*Error](err); isFailure {
		t.Error("a call that was stopped says something of the application")
	}
}

func TestAConnectionThatIsNotMadeInTimeIsATimeout(t *testing.T) {
	o := options(nil)
	o.Dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: dialOp, Net: network, Err: os.ErrDeadlineExceeded}
	}
	_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
	_ = failure(t, err, ReasonTimedOut)
}

// A DNS that does not answer takes longer than most calls may, so the time is over before the lookup says why.
func TestALookupThatIsNotAnsweredIsNotTheApplicationsFault(t *testing.T) {
	for name, test := range map[string]struct {
		found  bool
		reason string
	}{"the lookup goes on": {false, ReasonUnreachable}, "the name was found": {true, ReasonTimedOut}} {
		o := options(nil)
		o.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			trace := httptrace.ContextClientTrace(ctx)
			trace.DNSStart(httptrace.DNSStartInfo{})
			if test.found {
				trace.DNSDone(httptrace.DNSDoneInfo{})
			}
			if !test.found {
				trace.DNSDone(httptrace.DNSDoneInfo{Err: context.DeadlineExceeded})
			}
			return nil, context.DeadlineExceeded
		}
		_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
		if failed := failure(t, err, test.reason); strings.Contains(failed.Message, "DNS") == test.found {
			t.Errorf("%s: got the message %q", name, failed.Message)
		}
	}
}

// What only a test gives has the value that the agent runs with.
func TestTheCallUsesTheNetworkOfThePod(t *testing.T) {
	o := options(nil)
	o.ResolvConf = ""
	c := caller(t, o)
	if c.o.ResolvConf != "/etc/resolv.conf" || c.o.Dial == nil {
		t.Errorf("the domain is read from %q, and a way to connect is there = %t", c.o.ResolvConf, c.o.Dial != nil)
	}
}

func TestAnApplicationThatIsNotThereIsUnreachable(t *testing.T) {
	// raw answers a connection with the bytes, and closes it.
	raw := func(answer string) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			ours, theirs := net.Pipe()
			go func() {
				_, _ = theirs.Read(make([]byte, 4096))
				_, _ = io.WriteString(theirs, answer)
				_ = theirs.Close()
			}()
			return ours, nil
		}
	}
	reset := func(context.Context, string, string) (net.Conn, error) {
		ours, theirs := net.Pipe()
		go func() { _, _ = theirs.Read(make([]byte, 4096)) }()
		return resetConn{ours}, nil
	}
	failing := func(err error) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) { return nil, err }
	}
	for name, test := range map[string]struct {
		dial func(context.Context, string, string) (net.Conn, error)
		says string
	}{
		"nothing listens": {
			dial: failing(&net.OpError{Op: dialOp, Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}),
			says: "connection refused",
		},
		"no such Service": {
			dial: failing(&net.OpError{Op: dialOp, Net: network, Err: &net.DNSError{Err: "no such host", Name: "node-red.home.svc", IsNotFound: true}}),
			says: "check that the namespace home has the Service node-red",
		},
		"the DNS does not answer": {
			dial: failing(&net.OpError{Op: dialOp, Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", Name: "node-red.home.svc", IsTimeout: true, IsTemporary: true}}),
			says: "the DNS of the cluster did not answer",
		},
		"closes the connection": {dial: raw(""), says: closedIt},
		"speaks no HTTP":        {dial: raw("SSH-2.0-secret words\r\n"), says: "not HTTP"},
		"breaks the connection": {dial: reset, says: closedIt},
		"has headers with no end": {
			dial: raw("HTTP/1.1 200 OK\r\nX: " + strings.Repeat("a", 2*maxHeader) + "\r\n\r\n"), says: closedIt,
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := options(nil)
			o.Dial = test.dial
			_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
			failed := failure(t, err, ReasonUnreachable)
			if !strings.Contains(failed.Message, test.says) || strings.Contains(failed.Message, "secret words") {
				t.Errorf("got the message %q, want one that says %q and nothing that the other side sent", failed.Message, test.says)
			}
		})
	}
}

// resetConn is a connection that the other side breaks after the request.
type resetConn struct{ net.Conn }

func (resetConn) Read([]byte) (int, error) {
	return 0, &net.OpError{Op: "read", Net: network, Err: os.NewSyscallError("read", syscall.ECONNRESET)}
}

func TestAnAnswerIsNotCutInTheMiddleOfALetter(t *testing.T) {
	a := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		// The credential makes the caller read more than it keeps, so that the cut is its own.
		_, _ = io.WriteString(w, "x"+strings.Repeat("é", maxAnswer))
	})
	o := options(a)
	o.TokenFile = file(t, token)
	_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
	if got, want := failure(t, err, ReasonRefused).Answer, "x"+strings.Repeat("é", (maxAnswer-1)/2); got != want {
		t.Errorf("got an answer of %d bytes that ends with %q, want %d and a whole letter", len(got), got[len(got)-2:], len(want))
	}
}

func TestWhatTheApplicationAnswersIsCutAndCleaned(t *testing.T) {
	a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "{\n\t\"error\": \"no \x1b[31mflow\u202e é\x00\"\n}\n")
		// An answer that does not end.
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, strings.Repeat("x", 4096)); err != nil {
				return
			}
		}
	})
	_, err := caller(t, options(a)).Call(t.Context(), Change{Commit: commit})
	failed := failure(t, err, ReasonRefused)
	if want := `{ "error": "no [31mflow é" } xxx`; !strings.HasPrefix(failed.Answer, want) {
		t.Errorf("got the answer %q, want one that begins with %q", failed.Answer, want)
	}
	if len(failed.Answer) > maxAnswer || len(failed.Answer) < maxAnswer/2 {
		t.Errorf("the answer has %d bytes, want no more than %d and most of them", len(failed.Answer), maxAnswer)
	}
	if strings.Contains(failed.Error(), "flow é") {
		t.Errorf("the words of the application are in the error: %s", failed)
	}
}

func TestAnAnswerThatWasGivenIsNotWaitedForToItsEnd(t *testing.T) {
	a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refused" {
			w.WriteHeader(http.StatusBadGateway)
		}
		_, _ = io.WriteString(w, "starting")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	c := caller(t, options(a))
	begin := time.Now()
	if _, err := c.Call(t.Context(), Change{Commit: commit}); err != nil {
		t.Errorf("a call that was answered with 200 failed: %v", err)
	}
	if took := time.Since(begin); took > c.timeout/2 {
		t.Errorf("a call that was answered with 200 took %s, want it to end with the status", took)
	}

	o := options(a)
	o.Path = "/refused"
	c = caller(t, o)
	c.timeout = 100 * time.Millisecond
	_, err := c.Call(t.Context(), Change{Commit: commit})
	if failed := failure(t, err, ReasonRefused); failed.Answer != "starting" {
		t.Errorf("got the answer %q, want what came of it before the time was over", failed.Answer)
	}
}

// The connection of an answer that changes the protocol is the caller's, and no context ends it any more.
func TestAnAnswerThatChangesTheProtocolIsARefusal(t *testing.T) {
	o := options(nil)
	o.Dial = func(context.Context, string, string) (net.Conn, error) {
		ours, theirs := net.Pipe()
		t.Cleanup(func() { _ = theirs.Close() })
		go func() {
			_, _ = theirs.Read(make([]byte, 4096))
			_, _ = io.WriteString(theirs, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
		}()
		return ours, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
		done <- err
	}()
	select {
	case err := <-done:
		if failed := failure(t, err, ReasonRefused); !strings.Contains(failed.Message, "101") {
			t.Errorf("got the message %q, want it to say 101", failed.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call has not returned")
	}
}

func TestAnAnswerThatHoldsTheCredentialIsLeftOut(t *testing.T) {
	for name, set := range map[string]func(*Options){
		"token":    func(o *Options) { o.TokenFile = file(t, token) },
		"password": func(o *Options) { o.UsernameFile, o.PasswordFile = file(t, "admin"), file(t, token) },
	} {
		for where, before := range map[string]int{"at the start": 0, "across the end": maxAnswer - 10} {
			t.Run(name+" "+where, func(t *testing.T) {
				for _, echo := range []func(r *http.Request) string{
					func(*http.Request) string { return token },
					func(r *http.Request) string { return r.Header.Get("Authorization") },
				} {
					a := serve(t, func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, strings.Repeat("y", before)+echo(r)+" and more")
					})
					o := options(a)
					set(&o)
					_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
					if failed := failure(t, err, ReasonRefused); failed.Answer != leak.LeftOut {
						t.Errorf("got the answer %q, want %q", failed.Answer, leak.LeftOut)
					}
				}
			})
		}
	}
}

// An application may write the credential in another way than it got it, or a part of it, and what is kept is cut.
func TestAnAnswerThatHoldsAPieceOfTheCredentialIsLeftOut(t *testing.T) {
	const (
		long = "NOT-REAL/0123456789+abcdefghijklmnopqrstuvwxyz=="
		// signs is one that a generator of passwords makes, and alphabet one that a person does.
		signs    = "a!b&c<d>e%f^g&h*"
		alphabet = "пароль-не-настоящий"
		short    = "s3cr"
	)
	inJSON := func(sent string) string {
		said, _ := json.Marshal(map[string]string{"sent": sent})
		return string(said)
	}
	for name, test := range map[string]struct {
		secret string
		say    func(sent string) string
	}{
		"across the cut, after spaces": {long, func(sent string) string { return "<html>\n" + strings.Repeat(" ", maxAnswer-20) + sent }},
		"with zero bytes in it":        {long, func(sent string) string { return strings.Join(strings.Split(sent, ""), "\x00") }},
		"without its end":              {long, func(sent string) string { return sent[:len(sent)/2] + "…" }},
		"without its start":            {long, func(sent string) string { return "…" + sent[len(sent)/2:] }},
		"with the escapes of JSON":     {long, func(sent string) string { return strings.ReplaceAll(sent, "/", `\/`) }},
		"with the escapes of a URL":    {long, url.QueryEscape},
		"in capitals":                  {token, strings.ToUpper},
		"a short one in pieces":        {short, func(sent string) string { return strings.Join(strings.Split(sent, ""), "-") }},
		"in lines":                     {long, func(sent string) string { return sent[:len(sent)-10] + "\n  " + sent[len(sent)-10:] }},
		// These have few letters and digits in a row, or none of ASCII.
		"signs, in a URL":             {signs, url.QueryEscape},
		"signs, in JSON":              {signs, inJSON},
		"signs, in HTML":              {signs, html.EscapeString},
		"signs, in a program":         {signs, strings.NewReplacer("&", `\x26`, "<", `\x3c`, ">", `\x3e`).Replace},
		"one that looks like escapes": {"p%41q%42r%43", func(sent string) string { return sent }},
		"signs, without its end":      {signs, func(sent string) string { return sent[:len(sent)-2] }},
		"another alphabet":            {alphabet, func(string) string { return strings.Join(strings.Split(alphabet, ""), "\x00") }},
		"another alphabet, in a URL":  {alphabet, func(string) string { return url.QueryEscape(alphabet) }},
		"another alphabet, cut":       {alphabet, func(string) string { return alphabet[:len(alphabet)-2] }},
		"eight characters of it":      {long, func(sent string) string { return "it ends with " + sent[len(sent)-8:] }},
		"a short one across the cut":  {short, func(string) string { return strings.Repeat(" ", maxAnswer-12) + `\u0073\u0033\u0063\u0072` }},
		"a short one":                 {short, func(sent string) string { return "no user has " + sent }},
		"one of punctuation":          {"!?!", func(sent string) string { return "no user has " + sent }},
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, test.say(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
			})
			o := options(a)
			if test.secret == alphabet {
				// A token is of ASCII, and a password need not be.
				o.UsernameFile, o.PasswordFile = file(t, "admin"), file(t, test.secret)
			} else {
				o.TokenFile = file(t, test.secret)
			}
			_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
			if failed := failure(t, err, ReasonRefused); failed.Answer != leak.LeftOut {
				t.Errorf("got the answer %q, want %q", failed.Answer, leak.LeftOut)
			}
		})
	}
}

func TestAnAnswerThatHoldsNothingOfTheCredentialIsKept(t *testing.T) {
	// The last is seven characters of it, which is what a sentence can have by chance.
	for _, said := range []string{"the token is not a real one", "100% wrong & \\u12 no", "it ends with uvwxyz="} {
		a := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, said)
		})
		o := options(a)
		o.TokenFile = file(t, "NOT-REAL/0123456789+abcdefghijklmnopqrstuvwxyz==")
		_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
		if failed := failure(t, err, ReasonUnauthorized); failed.Answer != said {
			t.Errorf("got the answer %q, want what the application said, %q", failed.Answer, said)
		}
	}
}

// A name that does not end with a dot is looked up in every search domain, those of the node too, and one of them can answer for a
// Service that is not there.
func TestTheServiceIsLookedUpInTheDomainOfTheClusterAlone(t *testing.T) {
	for name, test := range map[string]struct{ resolv, want string }{
		"a pod":                        {"nameserver 10.0.0.10\nsearch home.svc.cluster.local svc.cluster.local cluster.local corp.example\n", clusterLocal},
		"another domain":               {"search home.svc.k8s.corp.example svc.k8s.corp.example corp.example", "k8s.corp.example"},
		"the domain of the node first": {"search corp.example home.svc.cluster.local", clusterLocal},
		"a node in a domain svc":       {"search svc.corp.example corp.example", ""},
		"tabs, a comment and a dot":    {"# search home.svc.wrong\nsearch\thome.svc.cluster.local.\t# more\n", clusterLocal},
		"the last line counts":         {"search home.svc.old\nsearch home.svc.new\n", "new"},
		"capitals":                     {"search HOME.SVC.Cluster.Local", clusterLocal},
		"only the domains of a node":   {"search corp.example\nnameserver 192.0.2.1\n", ""},
		"another namespace":            {"search other.svc.cluster.local", ""},
		"no domain after svc":          {"search home.svc. svc.", ""},
		"nothing":                      {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, nil)
			o := options(a)
			o.ResolvConf = file(t, test.resolv)
			_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
			if test.want == "" {
				if failed := failure(t, err, ReasonUnreachable); !strings.Contains(failed.Message, "the domain of the cluster") || len(a.dialled) != 0 {
					t.Errorf("got the message %q and the connections %q, want none, because the domain is not known", failed.Message, a.dialled)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"node-red.home.svc." + test.want + ".:1880"}; !slices.Equal(a.dialled, want) {
				t.Errorf("connected to %q, want %q", a.dialled, want)
			}
			if got := a.seen()[0].host; got != "node-red.home.svc:1880" {
				t.Errorf("the host of the request is %q, want the name that people write", got)
			}
		})
	}
	o := options(nil)
	o.ResolvConf = filepath.Join(t.TempDir(), "none")
	_, err := caller(t, o).Call(t.Context(), Change{Commit: commit})
	_ = failure(t, err, ReasonUnreachable)
}

// On a volume that takes names that differ only in case for one, spec.paths does too.
func TestAPatternOfTheHookIgnoresCaseWhereTheVolumeDoes(t *testing.T) {
	for _, ignored := range []bool{false, true} {
		a := serve(t, nil)
		o := options(a)
		o.Paths = []string{flowsFile}
		answer, err := caller(t, o).Call(t.Context(), Change{Commit: commit, Paths: []string{"Flows.JSON"}, IgnoreCase: ignored})
		if err != nil {
			t.Fatal(err)
		}
		if answer.Called != ignored {
			t.Errorf("called = %t on a volume that ignores case = %t", answer.Called, ignored)
		}
	}
}

func TestThePathOfTheHookIsSaidToBeASCII(t *testing.T) {
	o := options(nil)
	o.Path = "/é"
	if _, err := New(o); err == nil || !strings.Contains(err.Error(), "ASCII") {
		t.Errorf("got %v, want an error that says ASCII", err)
	}
}

func TestOnlyAChangeOfTheFilesOfTheHookIsACall(t *testing.T) {
	for name, test := range map[string]struct {
		patterns, changed []string
		called            bool
	}{
		"no pattern":              {changed: []string{otherFile}, called: true},
		"one of the files":        {patterns: []string{flowsFile}, changed: []string{otherFile, flowsFile}, called: true},
		"none of the files":       {patterns: []string{flowsFile}, changed: []string{otherFile, "b/c.txt"}},
		"the second pattern":      {patterns: []string{"x", "b/**"}, changed: []string{"b/c.txt"}, called: true},
		"files that are unknown":  {patterns: []string{flowsFile}, called: true},
		"no pattern and no files": {called: true},
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, nil)
			o := options(a)
			o.Paths = test.patterns
			answer, err := caller(t, o).Call(t.Context(), Change{Commit: commit, Paths: test.changed})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(a.seen()) == 1; got != test.called || answer.Called != test.called {
				t.Errorf("called: %t, and the answer says %t, want %t", got, answer.Called, test.called)
			}
		})
	}
}

func TestThePayloadNamesTheFilesOfTheHook(t *testing.T) {
	many := make([]string, maxPaths+1)
	for i := range many {
		many[i] = flowsFile
	}
	for name, test := range map[string]struct {
		changed []string
		want    []string
	}{
		"the files":           {changed: []string{otherFile, flowsFile, "b/flows.json"}, want: []string{flowsFile, "b/flows.json"}},
		"unknown":             {},
		"as many as can be":   {changed: many[1:], want: many[1:]},
		"too many":            {changed: many},
		"a name not in UTF-8": {changed: []string{flowsFile, "b\xff/flows.json"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := serve(t, nil)
			o := options(a)
			o.ChangedPaths, o.Paths = true, []string{"**/flows.json"}
			if _, err := caller(t, o).Call(t.Context(), Change{Commit: commit, Paths: test.changed}); err != nil {
				t.Fatal(err)
			}
			got := a.seen()[0]
			if kind := got.header.Get("Content-Type"); kind != "application/json" {
				t.Errorf("the payload has the type %q", kind)
			}
			var said map[string]json.RawMessage
			if err := json.Unmarshal([]byte(got.body), &said); err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(test.want)
			if string(said["changedPaths"]) != string(want) || string(said["commit"]) != `"`+commit+`"` || string(said["treebind"]) != `"home/flows"` || len(said) != 3 {
				t.Errorf("got the payload %.200s, want the files %.200s", got.body, want)
			}
		})
	}
}

// The guide says how many names a payload has and how much is kept of an answer.
func TestTheReloadGuideSaysWhatIsCut(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "reload-hook.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("more than %d,%03d names", maxPaths/1000, maxPaths%1000), fmt.Sprintf("the first %d KiB of the answer", maxAnswer>>10),
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("docs/reload-hook.md does not say %q", want)
		}
	}
}

func TestTheTypeOfThePayloadCanBeSaid(t *testing.T) {
	a := serve(t, nil)
	o := options(a)
	o.ChangedPaths, o.Headers = true, []Header{{Name: "content-type", Value: "application/vnd.x+json"}}
	if _, err := caller(t, o).Call(t.Context(), Change{Commit: commit}); err != nil {
		t.Fatal(err)
	}
	if got := a.seen()[0].header.Values("Content-Type"); !slices.Equal(got, []string{"application/vnd.x+json"}) {
		t.Errorf("got the types %q, want the one that was asked for", got)
	}
}

func TestTheNameOfTheClientCanBeSaid(t *testing.T) {
	a := serve(t, nil)
	o := options(a)
	o.Headers = []Header{{Name: "user-agent", Value: "gitops"}}
	if _, err := caller(t, o).Call(t.Context(), Change{Commit: commit}); err != nil {
		t.Fatal(err)
	}
	if got := a.seen()[0].header.Values("User-Agent"); !slices.Equal(got, []string{"gitops"}) {
		t.Errorf("got the clients %q, want the one that was asked for", got)
	}
}

func TestAHookThatCannotBeRightIsRefused(t *testing.T) {
	if _, err := New(options(nil)); err != nil {
		t.Fatalf("a hook that is right is refused: %v", err)
	}
	for _, timeout := range []time.Duration{MinTimeout, MaxTimeout} {
		o := options(nil)
		o.Timeout = timeout
		if _, err := New(o); err != nil {
			t.Errorf("a timeout of %s is refused: %v", timeout, err)
		}
	}
	for name, set := range map[string]func(*Options){
		"no Treebind":                 func(o *Options) { o.Name = "" },
		"no namespace":                func(o *Options) { o.Namespace = "" },
		"no Service":                  func(o *Options) { o.Service = "" },
		"a Service elsewhere":         func(o *Options) { o.Service = "node-red.other" },
		"a Service that is a host":    func(o *Options) { o.Service = "example.org/" },
		"a user in the Service":       func(o *Options) { o.Service = "a@b" },
		"a long name":                 func(o *Options) { o.Service = strings.Repeat("a", 64) },
		"no port":                     func(o *Options) { o.Port = 0 },
		"a port that is too high":     func(o *Options) { o.Port = 65536 },
		"no path":                     func(o *Options) { o.Path = "" },
		"a path that is a host":       func(o *Options) { o.Path = "@example.org/" },
		"a path with a space":         func(o *Options) { o.Path = "/a b" },
		"a path with a line":          func(o *Options) { o.Path = "/a\r\nX: y" },
		"a path with a fragment":      func(o *Options) { o.Path = "/a#b" },
		"a path with a bad escape":    func(o *Options) { o.Path = "/%zz" },
		"another method":              func(o *Options) { o.Method = http.MethodDelete },
		"no time":                     func(o *Options) { o.Timeout = 0 },
		"too little time":             func(o *Options) { o.Timeout = MinTimeout - 1 },
		"too much time":               func(o *Options) { o.Timeout = MaxTimeout + time.Second },
		"a header with no name":       func(o *Options) { o.Headers = []Header{{Value: "x"}} },
		"a header with a colon":       func(o *Options) { o.Headers = []Header{{Name: "X:", Value: "x"}} },
		"a header of two lines":       func(o *Options) { o.Headers = []Header{{Name: "X", Value: "x\r\nY: y"}} },
		"the credentials in a header": func(o *Options) { o.Headers = []Header{{Name: "authorization", Value: "x"}} },
		"the host in a header":        func(o *Options) { o.Headers = []Header{{Name: "Host", Value: "x"}} },
		"the length in a header":      func(o *Options) { o.Headers = []Header{{Name: "Content-Length", Value: "1"}} },
		"the encoding in a header":    func(o *Options) { o.Headers = []Header{{Name: "Transfer-Encoding", Value: "chunked"}} },
		"a header of the agent":       func(o *Options) { o.Headers = []Header{{Name: "treebind-commit", Value: "x"}} },
		"a header with the prefix":    func(o *Options) { o.Headers = []Header{{Name: "Treebind-", Value: "x"}} },
		"a token and a user":          func(o *Options) { o.TokenFile, o.UsernameFile, o.PasswordFile = "/a", "/b", "/c" },
		"a user and no password":      func(o *Options) { o.UsernameFile = "/b" },
		"a password and no user":      func(o *Options) { o.PasswordFile = "/b" },
		"a pattern that is none":      func(o *Options) { o.Paths = []string{"a["} },
	} {
		t.Run(name, func(t *testing.T) {
			o := options(nil)
			set(&o)
			if _, err := New(o); err == nil {
				t.Error("it is accepted")
			}
		})
	}
}
