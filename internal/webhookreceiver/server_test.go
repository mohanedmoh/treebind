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

package webhookreceiver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/statusclient"
)

func TestTheServerServesTheReceiverUntilItIsStopped(t *testing.T) {
	s := newTest(t, aTreebind(testName, treebindv1alpha1.WebhookProviderGitHub))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Listener: listener, Handler: s.receiver}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- server.Start(ctx) }()

	request, _ := http.NewRequest(http.MethodPost, "http://"+listener.Addr().String()+testPath, strings.NewReader(testBody))
	request.Header.Set("X-Hub-Signature-256", testSignature)
	request.Header.Set("X-GitHub-Event", "push")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Errorf("status %d, want 202", response.StatusCode)
	}

	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("Start = %v, want nil after a stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop")
	}
	if _, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second); err == nil {
		t.Error("the port still takes connections after the stop")
	}
}

// Every replica serves: a Service sends a delivery to any of them, and the receiver writes nothing, so it does not wait for the lease.
func TestTheServerRunsOnEveryReplica(t *testing.T) {
	if (&Server{}).NeedLeaderElection() {
		t.Error("NeedLeaderElection = true, want false")
	}
}

// An address that cannot be bound stops the operator at the start, and does not leave it without the receiver that was asked for.
func TestTheServerFailsToStartWhenItsAddressIsTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()

	err = (&Server{Address: taken.Addr().String(), Handler: http.NotFoundHandler()}).Start(context.Background())

	if err == nil {
		t.Error("Start = nil, want the failure to listen")
	}
}

// A caller that sends its request slowly is let go: the connection does not stay for as long as it likes.
func TestTheServerHasTheTimesThatLetASlowCallerGo(t *testing.T) {
	server := (&Server{Handler: http.NotFoundHandler()}).httpServer()

	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout <= 0 || server.WriteTimeout <= 0 || server.MaxHeaderBytes <= 0 || server.MaxHeaderBytes > 64<<10 {
		t.Errorf("timeouts %v %v %v and header bytes %d, want each set and the headers small",
			server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout, server.MaxHeaderBytes)
	}
}

// The answer is not cut off when a body comes in just before the time to read it ends and the agent then takes the whole budget of the call.
func TestTheServerHasTimeToAnswerAfterAnAgentTookItsWholeBudget(t *testing.T) {
	server := (&Server{Handler: http.NotFoundHandler()}).httpServer()

	if need := server.ReadTimeout + statusclient.Timeout; server.WriteTimeout < need {
		t.Errorf("WriteTimeout = %v, want at least the time to read (%v) and the budget of the call to the agent (%v)",
			server.WriteTimeout, server.ReadTimeout, statusclient.Timeout)
	}
}

// A connection is closed after its answer: a proxy in front that keeps connections for longer than the receiver would meets a closed one.
func TestTheServerClosesTheConnectionAfterTheAnswer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Listener: listener, Handler: http.NotFoundHandler()}
	go func() { _ = server.Start(t.Context()) }()

	response, err := http.Get("http://" + listener.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	if !response.Close {
		t.Errorf("the answer keeps the connection open, want Connection: close")
	}
}

// The listener holds at most so many connections, and gives a place back when one is closed, once.
func TestTheListenerGivesNoMoreConnectionsThanItsLimit(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inner.Close() }()
	listener := limitConnections(inner, 2)
	for range 4 {
		conn, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
	}
	first, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	second, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	third := make(chan net.Conn, 1)
	go func() {
		conn, _ := listener.Accept()
		third <- conn
	}()

	select {
	case <-third:
		t.Fatal("a third connection was given with two open, want it to wait for a place")
	case <-time.After(100 * time.Millisecond):
	}
	_ = first.Close()
	_ = first.Close()
	var conn net.Conn
	select {
	case conn = <-third:
	case <-time.After(5 * time.Second):
		t.Fatal("the third connection was not given after one was closed")
	}
	if conn == nil {
		t.Fatal("the third Accept failed")
	}

	fourth := make(chan struct{}, 1)
	go func() {
		if c, err := listener.Accept(); err == nil {
			_ = c.Close()
		}
		fourth <- struct{}{}
	}()
	select {
	case <-fourth:
		t.Error("a connection was given with two open, one of them after a connection that was closed twice")
	case <-time.After(100 * time.Millisecond):
	}
	_ = second.Close()
	_ = conn.Close()
}

// failingFirstAccept is a listener whose first Accept fails.
type failingFirstAccept struct {
	net.Listener
	failed bool
}

func (l *failingFirstAccept) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		return nil, errors.New("too many open files")
	}
	return l.Listener.Accept()
}

// A connection that could not be accepted does not keep its place.
func TestAnAcceptThatFailsGivesItsPlaceBack(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inner.Close() }()
	listener := limitConnections(&failingFirstAccept{Listener: inner}, 1)
	conn, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := listener.Accept(); err == nil {
		t.Fatal("the first Accept = nil, want its failure")
	}
	accepted := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		accepted <- err
	}()

	select {
	case err := <-accepted:
		if err != nil {
			t.Errorf("Accept after the failure = %v, want the connection", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the Accept after a failure waits for a place that was never given back")
	}
}

// The server holds many connections at once, such as the idle ones of a proxy, and still answers a new one.
func TestTheServerAnswersWhileSomeConnectionsAreIdle(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Listener: listener, Handler: http.NotFoundHandler()}
	go func() { _ = server.Start(t.Context()) }()
	for range 8 {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
	}

	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + listener.Addr().String() + "/")

	if err != nil {
		t.Fatalf("the request was not answered with eight connections idle: %v", err)
	}
	_ = response.Body.Close()
}
