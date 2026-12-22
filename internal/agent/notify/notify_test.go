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
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	commit = "0123456789abcdef0123456789abcdef01234567"
	token  = "not-a-real-token"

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
	o := Options{Namespace: "home", Name: "flows", Service: "node-red", Port: 1880, Path: "/flows", Timeout: 10 * time.Second}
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
	if !slices.Equal(a.dialled, []string{"node-red.home.svc:1880"}) {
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
			dial: failing(&net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}),
			says: "connection refused",
		},
		"no such Service": {
			dial: failing(&net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: "node-red.home.svc", IsNotFound: true}}),
			says: "does not resolve",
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
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
		a := serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		c := caller(t, options(a))
		c.timeout = 100 * time.Millisecond
		_, err := c.Call(t.Context(), Change{Commit: commit})
		if status == http.StatusOK && err != nil {
			t.Errorf("a call that was answered with 200 failed: %v", err)
		}
		if status != http.StatusOK {
			_ = failure(t, err, ReasonRefused)
		}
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
					if failed := failure(t, err, ReasonRefused); failed.Answer != answerLeftOut {
						t.Errorf("got the answer %q, want %q", failed.Answer, answerLeftOut)
					}
				}
			})
		}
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
