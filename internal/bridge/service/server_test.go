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

package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/treebind/treebind/internal/bridge"
)

// loop plays the one of the bridge.
type loop struct {
	asked   int
	take    map[string]bridge.Winner
	result  bridge.Result
	err     error
	running time.Duration
	wait    func(context.Context)
}

func (l *loop) Ask(ctx context.Context) error {
	l.asked++
	if l.wait != nil {
		l.wait(ctx)
	}
	return l.err
}

func (l *loop) AskForPerson(_ context.Context, take map[string]bridge.Winner) (bridge.Result, error) {
	l.asked++
	l.take = take
	return l.result, l.err
}

func (l *loop) Running() time.Duration { return l.running }

func serving(t *testing.T, l *loop) (*Server, http.Handler, *bytes.Buffer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("open sesame\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	registry := prometheus.NewRegistry()
	NewReport(registry, slog.New(slog.DiscardHandler))
	s := &Server{Loop: l, TokenFile: path, Metrics: registry, Log: slog.New(slog.NewTextHandler(&out, nil))}
	return s, s.HTTP().Handler, &out
}

func request(h http.Handler, method, path, authorization, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const allowed = "Bearer open sesame"

// agentPath is what the agent asks. It is in the Treebinds of people.
const agentPath = "/sync"

func TestOnlyTheTokenLetsARequestThrough(t *testing.T) {
	l := &loop{}
	s, h, out := serving(t, l)
	for _, path := range []string{agentPath, "/ask"} {
		for _, shown := range []string{"", "Bearer ", "Bearer", "Bearer open", "Bearer open sesame\n", "Bearer open sesame2", "bearer open sesame", "Basic open sesame", "open sesame"} {
			if w := request(h, "POST", path, shown, "{}"); w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s with %q is answered with %d", path, shown, w.Code)
			}
		}
	}
	if l.asked != 0 {
		t.Errorf("%d passes were made for nobody", l.asked)
	}
	if w := request(h, "POST", agentPath, allowed, ""); w.Code != http.StatusNoContent || l.asked != 1 {
		t.Errorf("the token is answered with %d %s", w.Code, w.Body)
	}

	// The Secret has another one now.
	if err := os.WriteFile(s.TokenFile, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if old, next := request(h, "POST", agentPath, allowed, ""), request(h, "POST", agentPath, "Bearer another", ""); old.Code != 401 || next.Code != 204 {
		t.Errorf("after the change the old token is answered with %d and the new one with %d", old.Code, next.Code)
	}
	for _, empty := range []func() error{func() error { return os.WriteFile(s.TokenFile, []byte(" \n"), 0o600) }, func() error { return os.Remove(s.TokenFile) }} {
		if err := empty(); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if w := request(h, "POST", agentPath, "Bearer ", ""); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), s.TokenFile) {
			t.Errorf("with no token there is the answer %d %s", w.Code, w.Body)
		}
		if !strings.Contains(out.String(), s.TokenFile) {
			t.Errorf("the log does not name the file: %s", out)
		}
	}
	if strings.Contains(out.String(), "sesame") {
		t.Errorf("the log has a token: %s", out)
	}
}

func TestTheAnswerToTheAgent(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{nil, 204, ""},
		{errors.New("1 not as in Git: a: changed on both sides"), 409, "1 not as in Git: a: changed on both sides\n"},
		{bridge.ErrStopped, 503, "the bridge is stopped\n"},
	} {
		_, h, _ := serving(t, &loop{err: c.err})
		if w := request(h, "POST", agentPath, allowed, `{"what":"the agent sends"}`); w.Code != c.code || w.Body.String() != c.body {
			t.Errorf("%v is answered with %d %q", c.err, w.Code, w.Body)
		}
	}
}

// The agent names up to 1,000 files, and sends the same again until it is answered well.
func TestTheLongestCallOfTheAgentIsAnswered(t *testing.T) {
	name := strings.Repeat("\x01", 4095)
	names := make([]string, 1000)
	for i := range names {
		names[i] = name
	}
	body, err := json.Marshal(map[string]any{"treebind": "a/b", "commit": strings.Repeat("0", 64), "changedPaths": names})
	if err != nil {
		t.Fatal(err)
	}
	l := &loop{}
	_, h, _ := serving(t, l)
	if w := request(h, "POST", "/sync", allowed, string(body)); w.Code != http.StatusNoContent || l.asked != 1 {
		t.Errorf("a body of %d bytes is answered with %d %s, and %d passes", len(body), w.Code, w.Body, l.asked)
	}
	if w := request(h, "POST", "/sync", allowed, strings.Repeat(" ", maxCall+1)); w.Code != http.StatusBadRequest || l.asked != 1 {
		t.Errorf("a longer one is answered with %d, and %d passes", w.Code, l.asked)
	}
}

func TestTheAnswerToAPerson(t *testing.T) {
	l := &loop{result: bridge.Result{Unknown: []string{"x"}, Outcomes: []bridge.Outcome{
		outcome("a", bridge.Import, bridge.Chosen, nil),
		outcome("b", bridge.Conflict, bridge.BothChanged, nil),
		outcome("c", bridge.Wait, bridge.FileMoving, nil),
		outcome("d", bridge.Import, bridge.Chosen, errors.New("no such credential")),
		outcome("e", bridge.Import, bridge.BothChanged, nil),
		outcome("f", bridge.Import, "", errors.New(strings.Repeat("long", 1000))),
	}}}
	_, h, _ := serving(t, l)
	w := request(h, "POST", "/ask", allowed, `{"take":{"a":"git","b":"app"}}`)
	var got Answer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("the answer is %d %s: %v", w.Code, w.Body, err)
	}
	want := Answer{Unknown: []string{"x"}, Objects: []Object{
		{ID: "a", Do: string(bridge.Import), Why: "a person chose this side"},
		{ID: "b", Do: "conflict", Why: "changed on both sides", Open: true},
		{ID: "c", Do: "wait", Why: "the file may still be written", Again: true},
		{ID: "d", Do: string(bridge.Import), Why: "a person chose this side", Error: "no such credential", Open: true},
		{ID: "e", Do: string(bridge.Import), Why: "changed on both sides"},
		{ID: "f", Do: string(bridge.Import), Error: strings.Repeat("long", 250) + "...", Open: true},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the answer is %+v, want %+v", got, want)
	}
	if !maps.Equal(l.take, map[string]bridge.Winner{"a": bridge.GitWins, "b": bridge.AppWins}) {
		t.Errorf("the sides are %v", l.take)
	}
	l.result = bridge.Result{}
	if w := request(h, "POST", "/ask", allowed, `{}`); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"objects":[]}` || len(l.take) != 0 {
		t.Errorf("with nothing to do the answer is %d %s", w.Code, w.Body)
	}
	l.err = errors.New("no connection")
	if w := request(h, "POST", "/ask", allowed, `{}`); w.Code != 409 || w.Body.String() != "no connection\n" {
		t.Errorf("a pass that failed is answered with %d %s", w.Code, w.Body)
	}
}

func TestAQuestionThatIsNoneMakesNoPass(t *testing.T) {
	l := &loop{}
	_, h, _ := serving(t, l)
	for _, body := range []string{"", "take", `{"take":{"a":""}}`, `{"take":{"a":"Git"}}`, `{"take":{"a":"report"}}`, `{"takes":{"a":"git"}}`, `[]`, `{"take":["a"]}`, strings.Repeat(" ", maxBody) + `{}`} {
		if w := request(h, "POST", "/ask", allowed, body); w.Code != http.StatusBadRequest {
			t.Errorf("%.40q is answered with %d %s", body, w.Code, w.Body)
		}
	}
	for path, method := range map[string]string{agentPath: "GET", "/ask": "GET", "/healthz": "POST"} {
		if w := request(h, method, path, allowed, "{}"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s is answered with %d", method, path, w.Code)
		}
	}
	if l.asked != 0 {
		t.Errorf("%d passes were made", l.asked)
	}
}

func TestTheHealthAndTheMetricsNeedNoToken(t *testing.T) {
	l := &loop{running: 10 * time.Minute}
	_, h, _ := serving(t, l)
	if w := request(h, "GET", "/healthz", "", ""); w.Code != 200 {
		t.Errorf("a pass of ten minutes is answered with %d", w.Code)
	}
	l.running += time.Second
	if w := request(h, "GET", "/healthz", "", ""); w.Code != 503 || !strings.Contains(w.Body.String(), "10m1s") {
		t.Errorf("a pass of more is answered with %d %s", w.Code, w.Body)
	}
	if w := request(h, "GET", "/metrics", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "treebind_bridge_passes_total") {
		t.Errorf("the metrics are %d %.200s", w.Code, w.Body)
	}
}

// pipes is a listener for connections in memory, which the clock of a test can wait for.
type pipes struct {
	conns chan net.Conn
	done  chan struct{}
}

func (p pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p pipes) Close() error   { close(p.done); return nil }
func (p pipes) Addr() net.Addr { return &net.UnixAddr{} }

// connected gives a connection to the server.
func connected(t *testing.T, l *loop) net.Conn {
	t.Helper()
	s, _, _ := serving(t, l)
	server := s.HTTP()
	p := pipes{conns: make(chan net.Conn), done: make(chan struct{})}
	go func() { _ = server.Serve(p) }()
	client, conn := net.Pipe()
	p.conns <- conn
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return client
}

const head = "POST /sync HTTP/1.1\r\nHost: bridge\r\nAuthorization: " + allowed + "\r\nContent-Length: 2\r\n\r\n"

// The agent waits up to 50 seconds, and goes on with its pulls as soon as it gave up. The pass has to know of both.
func TestThePassKnowsWhetherTheAgentStillWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waits := make(chan error, 2)
		l := &loop{wait: func(ctx context.Context) {
			time.Sleep(49 * time.Second)
			waits <- ctx.Err()
			time.Sleep(time.Second)
			synctest.Wait()
			waits <- ctx.Err()
		}}
		client := connected(t, l)
		if _, err := io.WriteString(client, head+"{}"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(49*time.Second + 500*time.Millisecond)
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if early, late := <-waits, <-waits; early != nil || late == nil {
			t.Errorf("while the agent waited the context was at %v, and after it hung up at %v", early, late)
		}
	})
}

func TestAConnectionIsNotKeptForTheNextCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := connected(t, &loop{})
		if _, err := io.WriteString(client, head+"{}"); err != nil {
			t.Fatal(err)
		}
		answer, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = answer.Body.Close() }()
		if answer.StatusCode != http.StatusNoContent || !answer.Close {
			t.Errorf("the answer is %d, and the connection is closed after it: %v", answer.StatusCode, answer.Close)
		}
		time.Sleep(time.Second)
	})
}

func TestABodyThatDoesNotEndIsNotWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &loop{}
		client := connected(t, l)
		began := time.Now()
		if _, err := io.WriteString(client, head+"{"); err != nil {
			t.Fatal(err)
		}
		answer, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = answer.Body.Close() }()
		if took := time.Since(began); answer.StatusCode != 400 || took != readTime || l.asked != 0 {
			t.Errorf("after %s there is the answer %d, and %d passes", took, answer.StatusCode, l.asked)
		}
		// The server closes the connection a moment later.
		time.Sleep(time.Second)
	})
}
