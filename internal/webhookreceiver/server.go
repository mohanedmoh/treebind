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
	"sync"
	"time"
)

// The times and the sizes of the server. A delivery is a body of up to 1 MiB that a Git host sends and waits 10 seconds for the answer
// to, so a caller that takes longer to send it is not one: the connection is let go. The answer is written within writeTimeout of the
// end of the headers, which has to hold the time to read the body (readTimeout) and the budget of the call to the agent (5 seconds).
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 25 * time.Second
	maxHeaderBytes    = 16 << 10
	// maxConnections is how many connections the server holds at once. The operator has little memory, and a connection that sends its
	// headers slowly holds some for as long as readHeaderTimeout: one that waits for a place in the queue of the listener holds none.
	maxConnections = 256
	// stopTimeout is how long the server lets the deliveries that are being answered end, when the operator stops.
	stopTimeout = 10 * time.Second
)

// Server serves a handler on an address, as a part of the manager of the operator: it starts with it, and stops with it.
type Server struct {
	// Address is where the server listens, as net.Listen takes it, such as ":8082".
	Address string
	// Listener is used in place of Address when it is set. A test gives one.
	Listener net.Listener
	// Handler answers the requests.
	Handler http.Handler
}

// NeedLeaderElection says that every replica of the operator serves: a Service sends a delivery to any of them, and the receiver
// writes nothing of its own, so no replica waits for the lease.
func (s *Server) NeedLeaderElection() bool { return false }

// Start listens, and serves until ctx ends. An address that cannot be bound is an error, which stops the manager: an operator that was
// asked for the receiver and has none would say nothing of it.
func (s *Server) Start(ctx context.Context) error {
	listener := s.Listener
	if listener == nil {
		var err error
		if listener, err = net.Listen("tcp", s.Address); err != nil {
			return err
		}
	}
	server := s.httpServer()
	served := make(chan error, 1)
	go func() { served <- server.Serve(limitConnections(listener, maxConnections)) }()

	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		stopping, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := server.Shutdown(stopping); err != nil {
			_ = server.Close()
		}
		return nil
	}
}

// httpServer is the server of a handler, with no keep-alive: deliveries are few, a proxy in front of the receiver that keeps a connection
// for longer than the receiver would meets a connection that was closed, and an idle connection would hold one of the places for nothing.
func (s *Server) httpServer() *http.Server {
	server := &http.Server{
		Handler:           s.Handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	server.SetKeepAlivesEnabled(false)
	return server
}

// limitConnections makes a listener that has at most limit connections open: Accept waits for a place while the limit is reached, and a
// connection gives its place back when it is closed, once.
func limitConnections(listener net.Listener, limit int) net.Listener {
	return &limitedListener{Listener: listener, places: make(chan struct{}, limit)}
}

type limitedListener struct {
	net.Listener
	places chan struct{}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	l.places <- struct{}{}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.places
		return nil, err
	}
	return &limitedConn{Conn: conn, release: func() { <-l.places }}, nil
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
