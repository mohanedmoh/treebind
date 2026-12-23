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

// Package notify calls the application after a pull that changed its files, so that it reads them again (docs/adr/0094). The call is one
// plain HTTP request to a Service of the namespace of the Treebind. The Treebind names the Service and not an address, and no redirect
// is followed, so that a Treebind cannot send a credential of its namespace to a host of its choice through the sync pod.
//
// What the application answers is text that somebody else wrote: its status decides, and at most 1 KiB of the rest is kept for the log
// and the report, apart from the message, which says nothing that the application said.
package notify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/treebind/treebind/internal/agent/paths"
)

// The reasons of a call. They are API in the sense of docs/adr/0004: the operator puts them in the HookFailed condition.
const (
	// ReasonSucceeded is a call that was answered with a 2xx status.
	ReasonSucceeded = "HookSucceeded"
	// ReasonUnreachable is a call that got no answer in HTTP: the name does not resolve, nothing listens, or the connection was closed.
	ReasonUnreachable = "HookUnreachable"
	// ReasonTimedOut is a call that got no answer in time.
	ReasonTimedOut = "HookTimedOut"
	// ReasonUnauthorized is a call that was answered with 401 or 403, or that was not made because the credentials are not there or
	// cannot be used.
	ReasonUnauthorized = "HookUnauthorized"
	// ReasonRefused is a call that was answered with any other status.
	ReasonRefused = "HookRefused"
	// ReasonNotRun is a call that the agent itself could not come to, because it could not read what is owed or check the writer lock.
	ReasonNotRun = "HookNotRun"
)

const (
	// HeaderCommit is the header with the commit on the Git host that the files are of. It is absent when the agent does not know it.
	HeaderCommit = "Treebind-Commit"
	// HeaderName is the header with the namespace and the name of the Treebind.
	HeaderName = "Treebind-Name"
	// headerPrefix is what the headers of the agent begin with, which a Treebind cannot set.
	headerPrefix = "Treebind-"

	// MinTimeout and MaxTimeout bound how long a call may take. The most is below what all the hooks of a point have together
	// (hook.Timeout), so that a call that is slow says that it is.
	MinTimeout = time.Second
	MaxTimeout = 50 * time.Second

	// maxAnswer is the most that is kept of an answer, in bytes.
	maxAnswer = 1 << 10
	// pieceOfSecret is how many characters in a row of a credential leave an answer out.
	pieceOfSecret = 8
	// maxSecret is the most that is read of a file of the credentials.
	maxSecret = 16 << 10
	// maxPaths is the most files that a payload names. A longer list says no more than that everything may have changed.
	maxPaths = 1000
	// maxHeader bounds the headers of an answer, which are read before its status is known.
	maxHeader = 64 << 10

	// answerLeftOut stands for an answer that holds the credential of the call.
	answerLeftOut = "(left out: it holds the credential that the call was made with)"
)

// Header is a header that the Treebind adds to the call.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Options is what to call, and with what.
type Options struct {
	// Namespace and Name are those of the Treebind. The Service is in the same namespace.
	Namespace, Name string
	// Service and Port are the Service that is called, and Path what is asked of it, from its slash on, with a query if there is one.
	Service string
	Port    int
	Path    string
	// Method is POST or PUT, and POST when it is empty.
	Method  string
	Headers []Header
	// TokenFile is the file of a bearer token, and UsernameFile and PasswordFile those of a user, for Basic. They are read at each
	// call, so that a Secret that changes is used with no restart. There is one of the two or none.
	TokenFile, UsernameFile, PasswordFile string
	// Paths are the patterns, as in spec.paths, of the files whose change is a call. Every change is one when there is none.
	Paths []string
	// ChangedPaths sends the names of the files that changed as the body of the request.
	ChangedPaths bool
	// Timeout is how long a call may take, from MinTimeout to MaxTimeout.
	Timeout time.Duration
	// ResolvConf is the file that has the domain of the cluster among its search domains, and /etc/resolv.conf when it is empty.
	ResolvConf string
	// Dial connects to the Service, and is that of a net.Dialer when it is nil.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Change is what the application is told of.
type Change struct {
	// Commit is the commit on the Git host that the files are of, or empty when it is not known.
	Commit string
	// Paths are the files that changed, relative to the synced directory. It is nil when they are not known, and every file may have
	// changed then.
	Paths []string
	// IgnoreCase matches the patterns without regard to case, for a volume that takes names that differ only in case for one.
	IgnoreCase bool
}

// Answer is what came of a call.
type Answer struct {
	// Called is false when no file that changed is one of the hook's, and nothing was sent.
	Called bool
	// Status is the status of the answer, and zero when there was none.
	Status int
}

// Error is a call that failed.
type Error struct {
	// Reason is one of the reasons of this package.
	Reason string
	// Message says what is wrong, and holds nothing that the application said and no credential.
	Message string
	// Answer is what the application said, cut and with only its printable characters, for the log and the report. It is empty when
	// it said nothing.
	Answer string
}

func (e *Error) Error() string { return e.Message }

// Caller makes the call. It keeps nothing between two calls, and is safe for concurrent use.
type Caller struct {
	o       Options
	address *url.URL
	// asked is the method and the path as a message says them, without the query, where somebody may have put a key.
	asked string
	// patterns are the patterns of the hook, and folded the same without regard to case.
	patterns, folded []*paths.Pattern
	timeout          time.Duration
}

var (
	// label is the name of a Service or a namespace, which holds no dot: a Service of another namespace is not one that can be named.
	label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// headerName and headerValue are what a header of the Treebind may be made of, and pathText what the path may.
	headerName  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	headerValue = regexp.MustCompile(`^[ -~]*$`)
	pathText    = regexp.MustCompile(`^/[!-"$-~]*$`)
	// notTheirs are the headers that the agent or its HTTP client makes.
	notTheirs = []string{"Authorization", "Host", "Content-Length", "Transfer-Encoding"}
)

// New checks the options, and returns what makes the call.
func New(o Options) (*Caller, error) {
	if o.Method == "" {
		o.Method = http.MethodPost
	}
	if o.ResolvConf == "" {
		o.ResolvConf = "/etc/resolv.conf"
	}
	if o.Dial == nil {
		o.Dial = new(net.Dialer).DialContext
	}
	switch {
	case o.Name == "" || !label.MatchString(o.Namespace):
		return nil, errors.New("the hook has no Treebind")
	case !label.MatchString(o.Service):
		return nil, fmt.Errorf("the hook cannot call the Service %q: it is the name of a Service of the namespace of the Treebind, and nothing else", o.Service)
	case o.Port < 1 || o.Port > 65535:
		return nil, fmt.Errorf("the hook cannot call the port %d", o.Port)
	case !pathText.MatchString(o.Path):
		return nil, fmt.Errorf("the path of the hook, %q, must begin with a slash, and be of printable ASCII characters with no space and no '#'", o.Path)
	case o.Method != http.MethodPost && o.Method != http.MethodPut:
		return nil, fmt.Errorf("the method of the hook, %q, must be POST or PUT", o.Method)
	case o.Timeout < MinTimeout || o.Timeout > MaxTimeout:
		return nil, fmt.Errorf("the timeout of the hook, %s, must be from %s to %s", o.Timeout, MinTimeout, MaxTimeout)
	case (o.UsernameFile == "") != (o.PasswordFile == ""):
		return nil, errors.New("the hook needs both a username and a password")
	case o.TokenFile != "" && o.UsernameFile != "":
		return nil, errors.New("the hook has both a token and a user")
	}
	for _, header := range o.Headers {
		if err := CheckHeader(header); err != nil {
			return nil, err
		}
	}
	c := &Caller{o: o, timeout: o.Timeout}
	for _, pattern := range o.Paths {
		compiled, err := paths.Compile(pattern, paths.Options{})
		if err != nil {
			return nil, fmt.Errorf("the hook has a pattern, %q, that %w", pattern, err)
		}
		folded, err := paths.Compile(pattern, paths.Options{FoldCase: true})
		if err != nil {
			return nil, fmt.Errorf("the hook has a pattern, %q, that %w", pattern, err)
		}
		c.patterns, c.folded = append(c.patterns, compiled), append(c.folded, folded)
	}
	host := net.JoinHostPort(o.Service+"."+o.Namespace+".svc", strconv.Itoa(o.Port))
	address, err := url.Parse("http://" + host + o.Path)
	if err != nil {
		return nil, fmt.Errorf("the path of the hook, %q, is not one of an address", o.Path)
	}
	path, _, _ := strings.Cut(o.Path, "?")
	c.address, c.asked = address, o.Method+" "+path
	return c, nil
}

// CheckHeader says what is wrong with a header that a Treebind adds to the call. The credentials have a field of their own, which
// takes them from a Secret, and what the agent says of itself and of the request is not the Treebind's to say.
func CheckHeader(h Header) error {
	switch {
	case !headerName.MatchString(h.Name):
		return fmt.Errorf("the hook has a header with the name %q, which no header has", h.Name)
	case !headerValue.MatchString(h.Value):
		return fmt.Errorf("the value of the header %s of the hook must be of printable ASCII characters", h.Name)
	case slices.ContainsFunc(notTheirs, func(name string) bool { return strings.EqualFold(name, h.Name) }),
		len(h.Name) >= len(headerPrefix) && strings.EqualFold(h.Name[:len(headerPrefix)], headerPrefix):
		return fmt.Errorf("the hook cannot set the header %s", h.Name)
	}
	return nil
}

// Call makes the call when a file of the hook changed, and waits for its answer. A failure is an *Error, but for a call that was
// stopped with the context, which says nothing of the application. It is made once: the loop of the agent makes it again.
func (c *Caller) Call(ctx context.Context, change Change) (Answer, error) {
	names, called := c.ofTheHook(change)
	if !called {
		return Answer{}, nil
	}
	service, failed := c.inTheCluster()
	if failed != nil {
		return Answer{}, failed
	}
	authorization, secrets, err := c.credentials()
	if err != nil {
		return Answer{}, err
	}
	request, err := c.request(change.Commit, names)
	if err != nil {
		return Answer{}, err
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	// The lookup can take longer than the call may, and the error says only that the time is over then.
	var lookingUp atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { lookingUp.Store(true) },
		DNSDone: func(done httptrace.DNSDoneInfo) {
			if done.Err == nil {
				lookingUp.Store(false)
			}
		},
	})
	// Made for this call, and with no proxy: a Service of the cluster is not behind the one of the Git host. A transport, unlike a client,
	// follows no redirect and does not read where one leads to.
	transport := &http.Transport{
		DialContext:       func(ctx context.Context, network, _ string) (net.Conn, error) { return c.o.Dial(ctx, network, service) },
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxHeader,
	}
	response, err := transport.RoundTrip(request.WithContext(ctx))
	if err != nil {
		if caller.Err() != nil {
			return Answer{}, fmt.Errorf("the call of the application was stopped: %w", caller.Err())
		}
		return Answer{}, c.unanswered(err, lookingUp.Load())
	}
	defer func() { _ = response.Body.Close() }()
	answer := Answer{Called: true, Status: response.StatusCode}
	switch {
	case response.StatusCode >= 200 && response.StatusCode <= 299:
		// The status is the answer, and one that goes on after it would hold the loop for nothing.
		return answer, nil
	case response.StatusCode < 200:
		// 101 hands the connection over to the caller, and the context does not end a read of it.
		return answer, c.refused(response.StatusCode, "")
	}
	return answer, c.refused(response.StatusCode, read(response.Body, secrets))
}

// inTheCluster returns the address of the Service as the DNS of the cluster knows it, with the dot that ends a full name, so that it is
// looked up as it is and nowhere else. Without the dot the resolver goes through the search domains of the pod, which are those of its
// node too, and a domain with a wildcard answers there for a Service that is not in the namespace: the credential would go to that host. The
// domain of the cluster is the one in <namespace>.svc.<domain>, which the kubelet makes the first search domain of a pod.
func (c *Caller) inTheCluster() (string, *Error) {
	unknown := func(why string) (string, *Error) {
		return "", &Error{Reason: ReasonUnreachable, Message: fmt.Sprintf("%s cannot be looked up, because %s", c.address.Hostname(), why)}
	}
	content, err := os.ReadFile(c.o.ResolvConf)
	if err != nil {
		return unknown("the DNS settings of the pod cannot be read")
	}
	var searched []string
	for line := range strings.Lines(string(content)) {
		// The last line of search is the one that counts (resolv.conf(5)).
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "search" {
			searched = fields[1:]
		}
	}
	for _, domain := range searched {
		if domain, found := strings.CutPrefix(strings.TrimSuffix(strings.ToLower(domain), "."), c.o.Namespace+".svc."); found {
			return net.JoinHostPort(c.address.Hostname()+"."+domain+".", c.address.Port()), nil
		}
	}
	return unknown("the DNS settings of the pod do not say what the domain of the cluster is")
}

// ofTheHook returns the files among the ones that changed that a pattern of the hook matches, and whether there is one. Files that
// are not known are nil, and a reason to call.
func (c *Caller) ofTheHook(change Change) ([]string, bool) {
	patterns := c.patterns
	if change.IgnoreCase {
		patterns = c.folded
	}
	if change.Paths == nil || len(patterns) == 0 {
		return change.Paths, true
	}
	var names []string
	for _, name := range change.Paths {
		if slices.ContainsFunc(patterns, func(p *paths.Pattern) bool { return p.Match(name) }) {
			names = append(names, name)
		}
	}
	return names, len(names) > 0
}

// request is the request without its credentials.
func (c *Caller) request(commit string, names []string) (*http.Request, error) {
	var body io.Reader
	if c.o.ChangedPaths {
		// JSON has no way to write a name that is not in UTF-8, and one that is written as another name is worse than none.
		if len(names) > maxPaths || slices.ContainsFunc(names, func(name string) bool { return !utf8.ValidString(name) }) {
			names = nil
		}
		payload, err := json.Marshal(struct {
			Treebind string `json:"treebind"`
			Commit   string `json:"commit"`
			// ChangedPaths is null when the files are not known or too many, and every file may have changed then.
			ChangedPaths []string `json:"changedPaths"`
		}{c.o.Namespace + "/" + c.o.Name, commit, names})
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(payload)
	}
	request, err := http.NewRequest(c.o.Method, c.address.String(), body)
	if err != nil {
		return nil, err
	}
	for _, header := range c.o.Headers {
		request.Header.Add(header.Name, header.Value)
	}
	if body != nil && request.Header.Get("Content-Type") == "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if commit != "" {
		request.Header.Set(HeaderCommit, commit)
	}
	request.Header.Set(HeaderName, c.o.Namespace+"/"+c.o.Name)
	if request.Header.Get("User-Agent") == "" {
		request.Header.Set("User-Agent", "treebind-agent")
	}
	return request, nil
}

// credentials reads the files of the credentials, and returns the Authorization header and the texts that no message may hold.
func (c *Caller) credentials() (authorization string, secrets []string, err error) {
	switch {
	case c.o.TokenFile != "":
		token, err := secret(c.o.TokenFile, "token")
		if err != nil {
			return "", nil, err
		}
		if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return "", nil, unusable("the token in the Secret of the hook has a character that no token has")
		}
		return "Bearer " + token, []string{token}, nil
	case c.o.UsernameFile != "":
		username, err := secret(c.o.UsernameFile, "username")
		if err != nil {
			return "", nil, err
		}
		password, err := secret(c.o.PasswordFile, "password")
		if err != nil {
			return "", nil, err
		}
		if strings.Contains(username, ":") {
			return "", nil, unusable("the username in the Secret of the hook has a colon, which Basic has no way to send")
		}
		both := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
		return "Basic " + both, []string{password, both}, nil
	}
	return "", nil, nil
}

// secret reads one file of the credentials, without the line end that an editor leaves. The operator mounts a Secret that is not there
// as nothing, so that the sync goes on without it.
func secret(name, what string) (string, error) {
	file, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", unusable("the Secret of the hook is not there, or has no key with the " + what)
	}
	if err != nil {
		return "", unusable("the " + what + " of the hook cannot be read")
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxSecret+1))
	if err != nil {
		return "", unusable("the " + what + " of the hook cannot be read")
	}
	text := strings.TrimRight(string(content), "\r\n")
	switch {
	case text == "":
		return "", unusable("the " + what + " in the Secret of the hook is empty")
	case len(content) > maxSecret:
		return "", unusable("the " + what + " in the Secret of the hook is too long")
	}
	return text, nil
}

func unusable(message string) *Error {
	return &Error{Reason: ReasonUnauthorized, Message: message + ", so the application was not called"}
}

// unanswered is the error of a call that got no answer in HTTP. What the transport says of a connection that was made can hold what the
// other side sent, so that only the cause of one that was not made is in the message.
func (c *Caller) unanswered(err error, lookingUp bool) *Error {
	// A connection can say that its deadline is over a moment before the context does.
	late := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
	lookup, failed := errors.AsType[*net.DNSError](err)
	switch {
	case failed && lookup.IsNotFound:
		return &Error{Reason: ReasonUnreachable, Message: fmt.Sprintf("the name %s does not resolve: check that the namespace %s has the Service %s",
			c.address.Hostname(), c.o.Namespace, c.o.Service)}
	case failed, late && lookingUp:
		// It says nothing of the application, although it is a timeout as well.
		return &Error{Reason: ReasonUnreachable, Message: fmt.Sprintf("the name %s cannot be looked up: the DNS of the cluster did not answer", c.address.Hostname())}
	case late:
		return &Error{Reason: ReasonTimedOut, Message: fmt.Sprintf("%s did not answer within %s", c.address.Host, c.timeout)}
	}
	if failed, ok := errors.AsType[*net.OpError](err); ok && failed.Op == "dial" {
		cause := "the connection failed"
		if errno, ok := errors.AsType[syscall.Errno](err); ok {
			cause = errno.Error()
		}
		return &Error{Reason: ReasonUnreachable, Message: fmt.Sprintf("no connection to %s: %s", c.address.Host, cause)}
	}
	return &Error{Reason: ReasonUnreachable, Message: c.address.Host + " closed the connection, or answered with something that is not HTTP"}
}

// refused is the error of an answer that is no success.
func (c *Caller) refused(status int, said string) *Error {
	failed := &Error{Reason: ReasonRefused, Answer: said, Message: fmt.Sprintf("%s of %s was answered with %d", c.asked, c.address.Host, status)}
	if text := http.StatusText(status); text != "" {
		failed.Message += " " + text
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		failed.Reason = ReasonUnauthorized
		if c.o.TokenFile == "" && c.o.UsernameFile == "" {
			failed.Message += ": the hook has no credentials"
		} else {
			failed.Message += ": check the credentials in the Secret of the hook"
		}
	case status >= 300 && status <= 399:
		failed.Message += ": redirects are not followed, so give the hook the path that they lead to"
	}
	return failed
}

// read returns the start of an answer, with only its printable characters and with each run of spaces and line ends as one space. One
// that holds a secret of the call, or a piece of one, is left out as a whole: a page made for finding faults may repeat the request. It is
// read for longer than it is kept, so that a secret that begins in what is kept is seen whole.
func read(body io.Reader, secrets []string) string {
	limit := maxAnswer
	for _, s := range secrets {
		// An escape of JSON is six characters for one.
		limit = max(limit, maxAnswer+6*len(s))
	}
	// An answer that does not end is one that the timeout ends, and what came of it is kept.
	raw, _ := io.ReadAll(io.LimitReader(body, int64(limit)))
	if holdsOneOf(string(raw), secrets) {
		return answerLeftOut
	}
	printable := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == utf8.RuneError || !unicode.IsPrint(r):
			return -1
		}
		return r
	}, string(raw[:min(len(raw), maxAnswer)]))
	return strings.Join(strings.Fields(printable), " ")
}

// holdsOneOf says whether the text holds a secret, or pieceOfSecret characters in a row of one. A text can hold the secret in another way
// than it was sent: with the escapes of a URL, of JSON or of HTML, with a zero byte after each letter, in lines, in capitals, or cut. So
// both are compared as the characters that can be seen, and as the letters and digits alone, before and after the escapes are read. An
// encoding that changes the characters, such as base64, is not seen through.
func holdsOneOf(text string, secrets []string) bool {
	for _, said := range []string{text, unescaped(text)} {
		for _, kept := range []func(rune) bool{visible, letterOrDigit} {
			said := only(said, kept)
			pieces := make(map[string]struct{}, len(said))
			for _, piece := range piecesOf(said) {
				pieces[string(piece)] = struct{}{}
			}
			if slices.ContainsFunc(secrets, func(s string) bool {
				secret := only(s, kept)
				if len(secret) < pieceOfSecret {
					return len(secret) > 0 && strings.Contains(string(said), string(secret))
				}
				return slices.ContainsFunc(piecesOf(secret), func(piece []rune) bool { _, there := pieces[string(piece)]; return there })
			}) {
				return true
			}
		}
	}
	return false
}

// piecesOf returns every pieceOfSecret characters in a row of the text.
func piecesOf(text []rune) [][]rune {
	pieces := make([][]rune, 0, len(text))
	for i := range len(text) - pieceOfSecret + 1 {
		pieces = append(pieces, text[i:i+pieceOfSecret])
	}
	return pieces
}

// only returns the characters of the text that are kept, in lower case.
func only(text string, kept func(rune) bool) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if !kept(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text))
}

func visible(r rune) bool { return unicode.IsPrint(r) && r != ' ' }

func letterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// escape is a byte in a URL, and a character in JSON or in the code of a program.
var escape = regexp.MustCompile(`(?i)%([0-9a-f]{2})|\\u([0-9a-f]{4})|\\x([0-9a-f]{2})`)

// unescaped returns the text with its escapes read, whichever they are.
func unescaped(text string) string {
	return html.UnescapeString(escape.ReplaceAllStringFunc(text, func(found string) string {
		digits := strings.TrimLeft(found, `%\uUxX`)
		if len(digits) == 2 {
			code, _ := strconv.ParseUint(digits, 16, 8)
			return string([]byte{byte(code)})
		}
		code, _ := strconv.ParseUint(digits, 16, 16)
		return string(rune(code))
	}))
}
