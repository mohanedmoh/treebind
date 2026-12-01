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

// Package reach tells whether the Git host of a repository can be reached, and why not when it cannot (docs/adr/0058).
//
// A probe looks up the name of the host and opens a TCP connection to the port of the repository's address, sends
// nothing and closes it. Each of the two steps has a limit of its own. The causes come from the errors of Go, which
// are the same for ssh and for https, and not from the words of Git, which tell a closed port from a missing route
// only over ssh, and say nothing of packets that are dropped. The probe goes straight to the host, as Git does: the
// agent sends nothing through a proxy.
package reach

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	// StepTimeout is how long the lookup of the name may take, and then how long the connection to the addresses that
	// it found may take.
	StepTimeout = 5 * time.Second
	// Timeout is the longest that a probe takes: both steps.
	Timeout = 2 * StepTimeout
	// minPerAddress is the least time that a connection to one of several addresses gets, out of what is left of its
	// step, as Go's dialer gives it.
	minPerAddress = 2 * time.Second
)

// The reasons of a probe. They are API in the sense of docs/adr/0004: the operator matches on them.
const (
	// ReasonReachable means that the host answered: a call to it got an answer, or the probe opened a connection.
	ReasonReachable = "Reachable"
	// ReasonHostNotResolved means that the name of the host did not resolve: no such name, an answer from DNS with an
	// error, or none in time, as when a network policy drops the queries.
	ReasonHostNotResolved = "HostNotResolved"
	// ReasonConnectionRefused means that the host, or something in its place, refused the connection: nothing listens
	// on the port.
	ReasonConnectionRefused = "ConnectionRefused"
	// ReasonNetworkUnreachable means that the pod has no route to the host, or the network said that it has none.
	ReasonNetworkUnreachable = "NetworkUnreachable"
	// ReasonConnectionTimedOut means that the connection got no answer in time, as when a network policy or a
	// firewall drops the packets.
	ReasonConnectionTimedOut = "ConnectionTimedOut"
)

// Result is what a probe found.
type Result struct {
	// Reason is one of the reasons, and is empty when the probe could not tell: the address is not one that it can
	// read, the agent was told to stop, or the connection failed for a cause that is none of them.
	Reason string
	// Message says what was asked and what came of it, with the host, the port and the words of Go, which name the
	// address. It is for the log and the report of the agent, and not for a condition.
	Message string
}

// Prober probes Git hosts. The zero value uses the resolver and the dialer of Go and the limits above.
type Prober struct {
	// Resolver looks the names up. net.DefaultResolver when nil.
	Resolver *net.Resolver
	// StepTimeout is the limit of each step. The constant StepTimeout when it is zero.
	StepTimeout time.Duration
}

// Probe probes the Git host of the repository's address.
func Probe(ctx context.Context, address string) Result { return Prober{}.Probe(ctx, address) }

// Target returns the host and the port that a repository's address names: the port of the address, or the one of
// its scheme, 22 for ssh and 443 for https. The host has no brackets around an IPv6 address.
func Target(address string) (host, port string, err error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", "", fmt.Errorf("the address of the repository cannot be read: %w", err)
	}
	host, port = u.Hostname(), u.Port()
	if port == "" {
		// url.Parse gives the scheme in small letters.
		switch u.Scheme {
		case "ssh":
			port = "22"
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	if host == "" || port == "" {
		return "", "", fmt.Errorf("the address of the repository names no host and port that a connection can be made to")
	}
	return host, port, nil
}

// Probe looks up the host of the repository's address and opens a connection to its port, at each address that the
// lookup gave in turn until one opens. It returns at the latest when both steps have had their time, and leaves
// nothing behind that goes on after it. A context that ends first gives a result with no reason.
func (p Prober) Probe(ctx context.Context, address string) Result {
	host, port, err := Target(address)
	if err != nil {
		return Result{Message: err.Error()}
	}
	step := p.StepTimeout
	if step <= 0 {
		step = StepTimeout
	}
	resolver := p.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}

	lookup, cancel := context.WithTimeout(ctx, step)
	addresses, err := resolver.LookupIPAddr(lookup, host)
	cancel()
	if stopped(ctx) {
		return Result{Message: "the probe was stopped"}
	}
	if err != nil || len(addresses) == 0 {
		why := "it has no address"
		if err != nil {
			why = err.Error()
		}
		return Result{Reason: ReasonHostNotResolved, Message: fmt.Sprintf(
			"the name %s did not resolve within %s: %s", host, step, why)}
	}

	connect, cancel := context.WithTimeout(ctx, step)
	defer cancel()
	var failures []error
	for i, ip := range addresses {
		target := net.JoinHostPort(ip.String(), port)
		conn, err := dial(connect, target, len(addresses)-i)
		if err == nil {
			_ = conn.Close()
			return Result{Reason: ReasonReachable, Message: fmt.Sprintf(
				"a TCP connection to port %s of %s (%s) was opened", port, host, ip.String())}
		}
		if stopped(ctx) {
			return Result{Message: "the probe was stopped"}
		}
		failures = append(failures, err)
	}
	reason := worst(failures)
	return Result{Reason: reason, Message: fmt.Sprintf("a TCP connection to port %s of %s (%s) could not be opened within %s: %s",
		port, host, addressList(addresses), step, errors.Join(failures...))}
}

// stopped says whether the caller's context has ended. A context that ends at a deadline can have ended a connection at
// that deadline a moment before it says so itself, so a deadline that has passed is an end too.
func stopped(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

// dial opens a connection to the address within its share of what is left of the step: the rest divided by the
// addresses that are left to try, and at least minPerAddress, as Go's dialer shares it.
func dial(ctx context.Context, address string, left int) (net.Conn, error) {
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, shareOf(time.Until(deadline), left))
		defer cancel()
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", address)
}

// shareOf is the time that a connection to the first of left addresses gets out of the time that is left: all of it for
// the last, and for one of several its part, and at least minPerAddress.
func shareOf(remaining time.Duration, left int) time.Duration {
	if left <= 1 {
		return remaining
	}
	return max(remaining/time.Duration(left), minPerAddress)
}

// The causes of a failed connection, from the one that says most of the host to the one that says least: a refusal
// comes from the host or from something at its address, a timeout from a path that drops, and a missing route from
// the pod's own network.
var causes = []struct {
	reason string
	is     func(error) bool
}{
	{ReasonConnectionRefused, func(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }},
	{ReasonConnectionTimedOut, timedOut},
	{ReasonNetworkUnreachable, func(err error) bool {
		return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH)
	}},
}

// worst is the reason that the failures of the addresses say most of the host with, or "" when none of them is a
// cause that the probe knows.
func worst(failures []error) string {
	for _, cause := range causes {
		if slices.ContainsFunc(failures, cause.is) {
			return cause.reason
		}
	}
	return ""
}

// timedOut says whether a connection got no answer in time: the time of its step, or the system's own timeout. Go says
// both through net.Error, which context.DeadlineExceeded and syscall.ETIMEDOUT are too.
func timedOut(err error) bool {
	timeout, ok := errors.AsType[net.Error](err)
	return ok && timeout.Timeout()
}

// addressList names the addresses of a lookup, for a message.
func addressList(addresses []net.IPAddr) string {
	names := make([]string, len(addresses))
	for i, address := range addresses {
		names[i] = address.String()
	}
	return strings.Join(names, ", ")
}
