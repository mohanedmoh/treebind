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
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// step is the limit of each step in the tests that wait for one, and timedStep the one of the tests that measure how long
// a step takes, which is long enough that its half is more than the noise of a test.
const (
	step      = 300 * time.Millisecond
	timedStep = time.Second
)

// exampleHost is a name that a test does not look up.
const exampleHost = "git.example.org"

// documentationV6 is an IPv6 address that is kept for documentation.
const documentationV6 = "2001:db8::1"

func TestTargetIsTheHostAndThePortOfTheAddress(t *testing.T) {
	for _, tc := range []struct {
		address, host, port string
	}{
		{"ssh://git@" + exampleHost + "/srv/repo.git", exampleHost, "22"},
		{"ssh://git@ssh.github.com:443/owner/repo.git", "ssh.github.com", "443"},
		{"https://" + exampleHost + "/owner/repo.git", exampleHost, "443"},
		{"https://" + exampleHost + ":8443/owner/repo.git", exampleHost, "8443"},
		{"http://" + exampleHost + "/owner/repo.git", exampleHost, "80"},
		// An IPv6 address loses its brackets, and keeps its port.
		{"ssh://git@[" + documentationV6 + "]:2222/srv/repo.git", documentationV6, "2222"},
		{"https://[" + documentationV6 + "]/owner/repo.git", documentationV6, "443"},
		// The case of a name is the resolver's to ignore, and the probe keeps it.
		{"HTTPS://GIT.Example.ORG/owner/repo.git", "GIT.Example.ORG", "443"},
	} {
		host, port, err := Target(tc.address)
		if err != nil || host != tc.host || port != tc.port {
			t.Errorf("Target(%q) = %q, %q, %v; want %q, %q", tc.address, host, port, err, tc.host, tc.port)
		}
	}
	for _, address := range []string{
		"", "git@" + exampleHost + ":repo.git", "file:///srv/repo.git", "ssh://git@/srv/repo.git", "%zz",
		// A scheme that names no port.
		"git://" + exampleHost + "/repo.git", "ftp://" + exampleHost + "/repo.git",
	} {
		if host, port, err := Target(address); err == nil {
			t.Errorf("Target(%q) = %q, %q, want an error: it names no host and port", address, host, port)
		}
	}
}

// listening is a port of the loopback address that takes connections, and is closed at the end of the test.
func listening(t *testing.T, network, address string) string {
	t.Helper()
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", address, err)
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
	return strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
}

// closedPort is a port of the loopback address that nothing listens on: one that was listened on a moment ago.
func closedPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	_ = listener.Close()
	return port
}

// fullQueue is a port of the loopback address whose listener never accepts and whose queue is full, so that the system
// drops a new connection's first packet, as a firewall that drops does.
func fullQueue(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	// A backlog of zero holds one connection that is not accepted.
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(sa.(*syscall.SockaddrInet4).Port)
	// Fill the queue: the connections that open are held until the end of the test, and the first that does not
	// open says that it is full.
	for range 8 {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
		if err != nil {
			return port
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	t.Fatal("the queue of the listener did not fill")
	return ""
}

func TestAHostThatTakesTheConnectionIsReachable(t *testing.T) {
	port := listening(t, "tcp", "127.0.0.1:0")
	got := Prober{StepTimeout: step}.Probe(context.Background(), "ssh://git@127.0.0.1:"+port+"/srv/repo.git")
	if got.Reason != ReasonReachable || !strings.Contains(got.Message, "port "+port+" of 127.0.0.1") {
		t.Errorf("Probe = %+v, want Reachable with the port and the host in the message", got)
	}
}

func TestAnIPv6AddressIsProbedWithoutItsBrackets(t *testing.T) {
	port := listening(t, "tcp6", "[::1]:0")
	got := Prober{StepTimeout: step}.Probe(context.Background(), "https://[::1]:"+port+"/owner/repo.git")
	if got.Reason != ReasonReachable {
		t.Errorf("Probe = %+v, want Reachable", got)
	}
}

func TestANameInCapitalsResolvesAsItDoesInSmallLetters(t *testing.T) {
	addresses, err := net.DefaultResolver.LookupIPAddr(context.Background(), "localhost")
	if err != nil || len(addresses) == 0 {
		t.Skipf("localhost does not resolve here: %v", err)
	}
	// localhost can give ::1 before 127.0.0.1, and nothing listens on the port of ::1, which refuses: the probe goes on
	// to the next address.
	port := listening(t, "tcp", "127.0.0.1:0")
	got := Prober{StepTimeout: step}.Probe(context.Background(), "ssh://git@LOCALHOST:"+port+"/srv/repo.git")
	if got.Reason != ReasonReachable {
		t.Errorf("Probe = %+v, want Reachable", got)
	}
}

func TestAClosedPortIsConnectionRefused(t *testing.T) {
	port := closedPort(t)
	got := Prober{StepTimeout: step}.Probe(context.Background(), "ssh://git@127.0.0.1:"+port+"/srv/repo.git")
	if got.Reason != ReasonConnectionRefused || !strings.Contains(got.Message, "refused") {
		t.Errorf("Probe = %+v, want ConnectionRefused with the words of Go", got)
	}
}

func TestAConnectionWhoseFirstPacketIsDroppedTimesOutAtTheEndOfItsStep(t *testing.T) {
	port := fullQueue(t)
	began := time.Now()
	got := Prober{StepTimeout: timedStep}.Probe(context.Background(), "https://127.0.0.1:"+port+"/owner/repo.git")
	took := time.Since(began)
	if got.Reason != ReasonConnectionTimedOut {
		t.Errorf("Probe = %+v, want ConnectionTimedOut", got)
	}
	if took < timedStep || took > timedStep+timedStep/2 {
		t.Errorf("the probe took %v, want the step of %v", took, timedStep)
	}
}

func TestTheZeroProberHasTheLimitsOfThePackage(t *testing.T) {
	port := listening(t, "tcp", "127.0.0.1:0")
	if got := (Prober{}).Probe(context.Background(), "ssh://git@127.0.0.1:"+port+"/srv/repo.git"); got.Reason != ReasonReachable {
		t.Errorf("Probe = %+v, want Reachable: a step of no time would open nothing", got)
	}
}

func TestEachAddressGetsItsShareOfTheTimeThatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		remaining time.Duration
		left      int
		want      time.Duration
	}{
		{5 * time.Second, 1, 5 * time.Second},
		{5 * time.Second, 2, 2500 * time.Millisecond},
		// At least minPerAddress, as Go's dialer gives each.
		{5 * time.Second, 3, minPerAddress},
		{time.Second, 2, minPerAddress},
		{time.Second, 1, time.Second},
	} {
		if got := shareOf(tc.remaining, tc.left); got != tc.want {
			t.Errorf("shareOf(%v, %d) = %v, want %v", tc.remaining, tc.left, got, tc.want)
		}
	}
}

func TestTheFirstAddressThatOpensMakesTheHostReachable(t *testing.T) {
	// 127.0.0.2 is a loopback address too, on Linux, and nothing listens on it.
	port := listening(t, "tcp", "127.0.0.1:0")
	for _, order := range [][]net.IP{
		{net.IPv4(127, 0, 0, 2), net.IPv4(127, 0, 0, 1)},
		{net.IPv4(127, 0, 0, 1), net.IPv4(127, 0, 0, 2)},
	} {
		dns := fakeDNS(t, answerWith(order...))
		got := Prober{StepTimeout: step, Resolver: dns}.Probe(context.Background(), "ssh://git@git.example.invalid:"+port+"/srv/repo.git")
		if got.Reason != ReasonReachable || !strings.Contains(got.Message, "(127.0.0.1)") {
			t.Errorf("Probe with %v = %+v, want Reachable through 127.0.0.1", order, got)
		}
	}
}

func TestAddressesThatAllFailSayTheCauseThatSaysMostOfTheHost(t *testing.T) {
	port := closedPort(t)
	dns := fakeDNS(t, answerWith(net.IPv4(127, 0, 0, 3), net.IPv4(127, 0, 0, 1)))
	got := Prober{StepTimeout: step, Resolver: dns}.Probe(context.Background(), "ssh://git@git.example.invalid:"+port+"/srv/repo.git")
	if got.Reason != ReasonConnectionRefused || !strings.Contains(got.Message, "127.0.0.3, 127.0.0.1") {
		t.Errorf("Probe = %+v, want ConnectionRefused with both addresses", got)
	}

	failed := func(errno syscall.Errno) error { return &net.OpError{Op: "dial", Err: errno} }
	refused, unreachable, noHost, timeout := failed(syscall.ECONNREFUSED), failed(syscall.ENETUNREACH),
		failed(syscall.EHOSTUNREACH), failed(syscall.ETIMEDOUT)
	for _, tc := range []struct {
		failures []error
		want     string
	}{
		{[]error{unreachable, refused}, ReasonConnectionRefused},
		{[]error{timeout, refused}, ReasonConnectionRefused},
		{[]error{unreachable, timeout}, ReasonConnectionTimedOut},
		{[]error{fmt.Errorf("dial: %w", context.DeadlineExceeded)}, ReasonConnectionTimedOut},
		{[]error{noHost}, ReasonNetworkUnreachable},
		{[]error{unreachable}, ReasonNetworkUnreachable},
		// Faults of the pod's own, a rule of the node or the pod, a security module, a missing source address: the probe
		// cannot tell them apart, and says no reason (docs/adr/0058).
		{[]error{failed(syscall.EMFILE)}, ""},
		{[]error{failed(syscall.EPERM)}, ""},
		{[]error{failed(syscall.EACCES)}, ""},
		{[]error{failed(syscall.EADDRNOTAVAIL)}, ""},
		{[]error{failed(syscall.EPERM), timeout}, ReasonConnectionTimedOut},
		{[]error{errors.New("something else")}, ""},
	} {
		if got := worst(tc.failures); got != tc.want {
			t.Errorf("worst(%v) = %q, want %q", tc.failures, got, tc.want)
		}
	}
}

func TestANameThatDoesNotExistIsHostNotResolvedAtOnce(t *testing.T) {
	dns := fakeDNS(t, noSuchName)
	began := time.Now()
	got := Prober{StepTimeout: 5 * time.Second, Resolver: dns}.Probe(context.Background(), "ssh://git@git.example.invalid/srv/repo.git")
	if got.Reason != ReasonHostNotResolved || !strings.Contains(got.Message, "git.example.invalid") {
		t.Errorf("Probe = %+v, want HostNotResolved that names the host", got)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the probe took %v, want it to end with the answer of DNS and not wait for its step", took)
	}
}

func TestADNSThatDoesNotAnswerIsHostNotResolvedAtTheEndOfItsStep(t *testing.T) {
	dns := fakeDNS(t, nil)
	began := time.Now()
	got := Prober{StepTimeout: timedStep, Resolver: dns}.Probe(context.Background(), "https://git.example.invalid/owner/repo.git")
	took := time.Since(began)
	if got.Reason != ReasonHostNotResolved {
		t.Errorf("Probe = %+v, want HostNotResolved: no answer and no such name are one reason", got)
	}
	if took < timedStep || took > timedStep+timedStep/2 {
		t.Errorf("the probe took %v, want the step of %v", took, timedStep)
	}
}

func TestAProbeThatIsStoppedSaysNoReason(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := (Prober{StepTimeout: step, Resolver: fakeDNS(t, nil)}).Probe(ctx, "https://git.example.invalid/x.git"); got.Reason != "" {
		t.Errorf("Probe after a stop = %+v, want no reason", got)
	}
	port := fullQueue(t)
	ctx, cancel = context.WithTimeout(context.Background(), step/3)
	defer cancel()
	if got := (Prober{StepTimeout: step}).Probe(ctx, "https://127.0.0.1:"+port+"/x.git"); got.Reason != "" {
		t.Errorf("Probe stopped in the middle of the connection = %+v, want no reason", got)
	}
}

// lateContext is a context whose deadline has passed and that does not say yet that it ended, as one does for a moment
// after its deadline, until its timer has run.
type lateContext struct{ context.Context }

func (lateContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

func TestAProbeWhoseCallerReachedItsDeadlineSaysNoReasonBeforeTheContextSaysItEnded(t *testing.T) {
	ctx := lateContext{context.Background()}
	if got := (Prober{StepTimeout: step, Resolver: fakeDNS(t, noSuchName)}).Probe(ctx, "https://git.example.invalid/x.git"); got.Reason != "" {
		t.Errorf("Probe after the deadline of its caller = %+v, want no reason", got)
	}
	port := closedPort(t)
	if got := (Prober{StepTimeout: step}).Probe(ctx, "https://127.0.0.1:"+port+"/x.git"); got.Reason != "" {
		t.Errorf("Probe after the deadline of its caller = %+v, want no reason", got)
	}
}

func TestAnAddressThatCannotBeReadSaysNoReason(t *testing.T) {
	if got := Probe(context.Background(), "git@"+exampleHost+":repo.git"); got.Reason != "" || got.Message == "" {
		t.Errorf("Probe = %+v, want no reason and a message that says why", got)
	}
}

// A fake DNS server on the loopback address, which answers each question with answer, or never when answer is nil.

type answerFunc func(query []byte) []byte

// fakeDNS returns a resolver that asks only the fake server.
func fakeDNS(t *testing.T, answer answerFunc) *net.Resolver {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			if answer != nil {
				_, _ = conn.WriteTo(answer(buf[:n]), from)
			}
		}
	}()
	server := conn.LocalAddr().String()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "udp", server)
	}}
}

// questionEnd is where the question of a query ends: after its name, its type and its class. What follows, such as the
// record of EDNS that Go adds, is not in an answer.
func questionEnd(query []byte) int {
	end := 12
	for query[end] != 0 {
		end += int(query[end]) + 1
	}
	return end + 1 + 4
}

// reply is the header of the answer to query with rcode and the number of answers, and the question of query.
func reply(query []byte, rcode byte, answers uint16) []byte {
	out := append([]byte(nil), query[:questionEnd(query)]...)
	// QR, the opcode and RD of the question; RA, and the code.
	out[2] = 0x80 | query[2]&0x79
	out[3] = 0x80 | rcode
	binary.BigEndian.PutUint16(out[6:8], answers)
	binary.BigEndian.PutUint16(out[8:10], 0)
	binary.BigEndian.PutUint16(out[10:12], 0)
	return out
}

// noSuchName answers every question with NXDOMAIN.
func noSuchName(query []byte) []byte { return reply(query, 3, 0) }

// answerWith answers a question for an A record with the addresses, and any other with none.
func answerWith(addresses ...net.IP) answerFunc {
	return func(query []byte) []byte {
		// The type is the first of the four bytes after the name.
		end := questionEnd(query)
		qtype := binary.BigEndian.Uint16(query[end-4 : end-2])
		if qtype != 1 {
			return reply(query, 0, 0)
		}
		out := reply(query, 0, uint16(len(addresses)))
		for _, address := range addresses {
			// A pointer to the name of the question, type A, class IN, a TTL of a minute and four bytes.
			out = append(out, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
			out = append(out, address.To4()...)
		}
		return out
	}
}
