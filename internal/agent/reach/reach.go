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
// only over ssh, and say nothing of packets that are dropped. Without a proxy the probe goes straight to the host, as Git
// does. With the proxy of a Treebind (Prober.Proxy) it does what Git does: it connects to the proxy, asks it for the host
// with CONNECT, reads the status line of its answer, sends nothing more and closes the connection, because a proxy that
// answers 403 or 502 would make a host that it does not reach look reachable to a probe that only connected to it.
package reach

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// StepTimeout is how long the lookup of the name may take, and then how long the connection to the addresses that
	// it found may take.
	StepTimeout = 5 * time.Second
	// Timeout is the longest that a probe takes: the lookup, the connection and, through a proxy, the wait for its answer.
	Timeout = 3 * StepTimeout
	// maxStatusLine is how much of the answer of a proxy the probe reads to find the end of its status line.
	maxStatusLine = 512
	// maxShown is how much of that line a message quotes.
	maxShown = 100
	// stoppedMessage is what a probe says when the caller ended it.
	stoppedMessage = "the probe was stopped"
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
	// ReasonProxyRefused means that the proxy answered the request to open a connection to the host with anything but
	// success, or with something that is no answer, or closed the connection with none. It is only a reason of a probe
	// through a proxy.
	ReasonProxyRefused = "ProxyRefused"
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
	// Proxy is the proxy of the Treebind, http://host:port (see ProxyTarget), or empty for none. The probe then connects
	// to it and asks it for the host.
	Proxy string
}

// ProxyAddressPattern is the one form of address that a proxy has: http://, a host, and a port. The host is an IPv4 address of
// four decimal numbers with no leading zero, a name whose last part begins with a letter, or an IPv6 address in brackets.
// Anything else that is numbers and dots is a form that libcurl reads as an address of another kind, 010.0.0.1 as 8.0.0.1
// and 127.1 as 127.0.0.1, while the probe looks the same text up as a name. The API has the same expression in its rule,
// and a test holds the two to the same pattern, which RE2 reads the same in CEL and in Go. The host is the first group
// of the pattern and the port the second.
const ProxyAddressPattern = `^http://((?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?[.])*[A-Za-z](?:[A-Za-z0-9-]*[A-Za-z0-9])?)|(?:[[][0-9A-Fa-f.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*[]])):([0-9]{1,5})$`

var proxyAddress = regexp.MustCompile(ProxyAddressPattern)

// ProxyTarget returns the host and the port of the address of a proxy, which is http://host:port and nothing more: no
// user, password, path, query or fragment, and a port from 1 to 65535. The host has no brackets around an IPv6 address.
func ProxyTarget(address string) (host, port string, err error) {
	if match := proxyAddress.FindStringSubmatch(address); match != nil {
		if n, err := strconv.Atoi(match[2]); err == nil && n >= 1 && n <= 65535 {
			return strings.Trim(match[1], "[]"), strconv.Itoa(n), nil
		}
	}
	return "", "", fmt.Errorf("the address of the proxy has to be http://host:port, with a port and with no user, password or path")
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
// lookup gave in turn until one opens. It returns at the latest when its steps have had their time, and leaves
// nothing behind that goes on after it. A context that ends first gives a result with no reason. With a proxy it is
// the proxy that is looked up and connected to, and a connection that opens is then asked for the host.
func (p Prober) Probe(ctx context.Context, address string) Result {
	host, port, err := Target(address)
	if err != nil {
		return Result{Message: err.Error()}
	}
	// Where the connection is made, and how a message names it.
	dialHost, dialPort, name := host, port, "the name "+host
	if p.Proxy != "" {
		if dialHost, dialPort, err = ProxyTarget(p.Proxy); err != nil {
			return Result{Message: err.Error()}
		}
		name = "the proxy " + dialHost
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
	addresses, err := resolver.LookupIPAddr(lookup, dialHost)
	cancel()
	if stopped(ctx) {
		return Result{Message: stoppedMessage}
	}
	if err != nil || len(addresses) == 0 {
		why := "it has no address"
		if err != nil {
			why = err.Error()
		}
		return Result{Reason: ReasonHostNotResolved, Message: fmt.Sprintf(
			"%s did not resolve within %s: %s", name, step, why)}
	}

	connect, cancel := context.WithTimeout(ctx, step)
	defer cancel()
	where := dialHost
	if p.Proxy != "" {
		where = name
	}
	var failures []error
	for i, ip := range addresses {
		target := net.JoinHostPort(ip.String(), dialPort)
		conn, err := dial(connect, target, len(addresses)-i)
		if err == nil {
			if p.Proxy != "" {
				return tunnel(ctx, conn, net.JoinHostPort(dialHost, dialPort), net.JoinHostPort(host, port), step)
			}
			_ = conn.Close()
			return Result{Reason: ReasonReachable, Message: fmt.Sprintf(
				"a TCP connection to port %s of %s (%s) was opened", port, host, ip.String())}
		}
		if stopped(ctx) {
			return Result{Message: stoppedMessage}
		}
		failures = append(failures, err)
	}
	reason := worst(failures)
	return Result{Reason: reason, Message: fmt.Sprintf("a TCP connection to port %s of %s (%s) could not be opened within %s: %s",
		dialPort, where, addressList(addresses), step, errors.Join(failures...))}
}

// statusLine is the start of the line in which a proxy answers: the version of HTTP and a code of three digits.
var statusLine = regexp.MustCompile(`^HTTP/1\.[01] ([0-9]{3})(?: |$)`)

// tunnel asks the proxy at the other end of conn for the host, with the request that Git sends and no more of it, reads
// the status line of its answer within a step, and closes conn. A 2xx opens a tunnel: the host can be reached.
// proxy and target are host:port, with brackets around an IPv6 address.
func tunnel(ctx context.Context, conn net.Conn, proxy, target string, step time.Duration) Result {
	defer func() { _ = conn.Close() }()
	via := "the proxy " + proxy
	ask := "the request to open a connection to " + target
	_ = conn.SetDeadline(time.Now().Add(step))
	// A context that ends makes the read that waits for the answer fail at once.
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })()

	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		return refusalOf(ctx, err, via, ask, step)
	}
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxStatusLine), maxStatusLine).ReadString('\n')
	switch {
	case err == nil:
	case stopped(ctx):
		return Result{Message: stoppedMessage}
	case len(line) >= maxStatusLine:
		return Result{Reason: ReasonProxyRefused, Message: fmt.Sprintf(
			"%s answered %s with a line that does not end within %d bytes: %q", via, ask, maxStatusLine, shown(line))}
	case timedOut(err):
		return refusalOf(ctx, err, via, ask, step)
	default:
		return Result{Reason: ReasonProxyRefused, Message: fmt.Sprintf(
			"%s closed the connection after %s, with %d bytes of an answer and no status line", via, ask, len(line))}
	}
	line = strings.TrimRight(line, "\r\n")
	match := statusLine.FindStringSubmatch(line)
	if match == nil {
		return Result{Reason: ReasonProxyRefused, Message: fmt.Sprintf(
			"%s answered %s with something that is not a status line: %q", via, ask, shown(line))}
	}
	if match[1][0] != '2' {
		return Result{Reason: ReasonProxyRefused, Message: fmt.Sprintf("%s answered %s with %q", via, ask, shown(line))}
	}
	return Result{Reason: ReasonReachable, Message: fmt.Sprintf("%s opened a tunnel to %s", via, target)}
}

// refusalOf is the result of a request that the proxy did not take or answer in time. It has no reason when the caller
// stopped it.
func refusalOf(ctx context.Context, err error, via, ask string, step time.Duration) Result {
	if stopped(ctx) {
		return Result{Message: stoppedMessage}
	}
	if timedOut(err) {
		return Result{Reason: ReasonConnectionTimedOut, Message: fmt.Sprintf("%s did not answer %s within %s", via, ask, step)}
	}
	return Result{Reason: ReasonProxyRefused, Message: fmt.Sprintf("%s broke the connection after %s: %v", via, ask, err)}
}

// shown is what a message quotes of a line that a proxy sent: the first 100 characters, with every byte that is not
// printable ASCII turned into a question mark, so that a proxy cannot write control sequences or a second line into the
// log of the agent.
func shown(line string) string {
	out := []byte(line)
	for i, c := range out {
		if c < 0x20 || c > 0x7e {
			out[i] = '?'
		}
	}
	if len(out) > maxShown {
		out = out[:maxShown]
	}
	return string(out)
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
