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

package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/mohanedmoh/treebind/internal/agent/config"
	"github.com/mohanedmoh/treebind/internal/agent/reach"
)

func TestTheAgentProbesTheGitHostThroughTheProxyItIsGiven(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on the loopback address: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	asked := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		first, _ := bufio.NewReader(conn).ReadString('\n')
		asked <- strings.TrimSpace(first)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	}()
	settings := config.Config{RepoURL: "https://git.example.test/a.git", HTTPSProxy: "http://" + listener.Addr().String()}

	got := agentOptions(settings, nil, nil).Probe(context.Background(), settings.RepoURL)

	if got.Reason != reach.ReasonReachable {
		t.Errorf("Probe = %+v, want Reachable: the proxy opened a tunnel", got)
	}
	if first := <-asked; first != "CONNECT git.example.test:443 HTTP/1.1" {
		t.Errorf("the proxy was asked %q, want a CONNECT for the host of the repository", first)
	}
}

func TestTheAgentWithNoProxyProbesTheHostItself(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on the loopback address: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	address := "https://" + listener.Addr().String() + "/a.git"

	got := agentOptions(config.Config{RepoURL: address}, nil, nil).Probe(context.Background(), address)

	if got.Reason != reach.ReasonReachable || !strings.Contains(got.Message, "was opened") {
		t.Errorf("Probe = %+v, want a connection to the host itself", got)
	}
}
