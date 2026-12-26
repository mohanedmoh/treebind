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

package git

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/treebind/treebind/internal/agent/leak"
)

// Token says how Git authenticates to an https:// repository with a token (docs/adr/0049). The Runner does not give Git the
// token: Git asks a credential helper for it, the agent's own binary started as CredentialCommand, which reads the file
// at every question and answers only for the scheme, the host and the port of URL. So the token is in no argument, no
// variable of the environment, no URL and no file that Git writes, and a rotated Secret is used at the next question.
type Token struct {
	// File is the file that holds the token: a key of a Secret, mounted as a directory, so that the kubelet updates it.
	File string
	// URL is the address of the repository. The token is given to its scheme, host and port and to nothing else,
	// also when the host redirects Git to another one.
	URL string
	// Username is the user name that goes with the token, for a host that needs a particular one. Empty means TokenUsername.
	Username string
	// Helper is the program that Git runs as its credential helper, with CredentialCommand as its first argument.
	// The agent gives its own binary.
	Helper string
}

// CredentialCommand is the first argument with which Git starts the agent as its credential helper.
const CredentialCommand = "git-credential"

// TokenUsername is the user name that the helper gives with a token that has none of its own. GitHub and GitLab take any user name with a
// personal, a fine-grained, a project or a group access token, and GitHub needs this one with the token of an app
// (docs/adr/0049).
const TokenUsername = "x-access-token"

// The variables through which the Runner tells the helper where the token is, whom it is for and which user name goes with
// it. They name a file, a host and a user, never the token.
const (
	envTokenFile     = "TREEBIND_GIT_TOKEN_FILE"
	envTokenOrigin   = "TREEBIND_GIT_TOKEN_ORIGIN"
	envTokenUsername = "TREEBIND_GIT_TOKEN_USERNAME"
)

// maxTokenBytes bounds the token file that is read. A token of GitHub or GitLab has fewer than 300 characters.
const maxTokenBytes = 16 << 10

// maxCredentialInput bounds what the helper reads of the question of Git.
const maxCredentialInput = 64 << 10

// helperPrefix starts every line that the helper writes to its standard error, which Git passes on as its own.
const helperPrefix = "treebind-agent: "

// originOf is the scheme, the host and the port of an address, in the form that the helper compares: the host in lower
// case, an IPv6 host in brackets, and no port when it is the default port of https.
func originOf(scheme, host string) (string, error) {
	parsed, err := url.Parse(scheme + "://" + host + "/")
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Host != host {
		return "", errors.New("has no host that can be read")
	}
	name := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if scheme == "https" && port == "443" {
		port = ""
	}
	switch {
	case port != "":
		name = net.JoinHostPort(name, port)
	case strings.Contains(name, ":"):
		name = "[" + name + "]"
	}
	return scheme + "://" + name, nil
}

// check returns the origin that the token is for, or why Git cannot be given it.
func (t Token) check() (string, error) {
	switch {
	case t.File == "" || t.Helper == "":
		return "", errors.New("git: a Token needs its File, its URL and its Helper")
	case strings.ContainsFunc(t.Username, unicode.IsControl):
		return "", errors.New("git: Token.Username has a control character, which would end the answer of the helper")
	}
	return tokenOrigin(t.URL)
}

// beforeTheHost is what Git writes on a line before what the host said.
var beforeTheHost = regexp.MustCompile(`^(remote: |fatal: remote error: |.*\t(\[[a-z ]+\] )?)?`)

// withoutToken leaves out of what Git wrote each line in which the host said the token back, alone or as the header that it was sent in.
// The file is read for it when a command wrote something, and only then: the token itself goes on to nobody. The address of the repository
// is not looked at, which can have characters in a row with a token: that of github.partner.com begins with github_pat_.
func (r *Runner) withoutToken(wrote string) string {
	if wrote == "" || r.token.File == "" {
		return wrote
	}
	token, err := readToken(r.token.File)
	if err != nil {
		return wrote // Git was given none either
	}
	secrets := []string{token, base64.StdEncoding.EncodeToString([]byte(cmp.Or(r.token.Username, TokenUsername) + ":" + token))}
	repository, err := url.Parse(r.token.URL)
	if err != nil {
		return wrote // no Runner is made with such a one
	}
	address := strings.NewReplacer(r.token.URL, "", repository.Hostname(), "")
	lines := strings.Split(wrote, "\n")
	for i, line := range lines {
		if leak.Holds(address.Replace(line), secrets) {
			lines[i] = beforeTheHost.FindString(line) + leak.LeftOut
		}
	}
	return strings.Join(lines, "\n")
}

// tokenOrigin returns the origin that a token is for, from the address of the repository, which has to be https:// with
// a host and no user.
func tokenOrigin(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	switch {
	case err != nil:
		return "", errors.New("git: Token.URL is not a URL")
	case parsed.Scheme != "https":
		return "", errors.New("git: Token.URL must be an https:// address: a token is only sent over https")
	case parsed.User != nil:
		return "", errors.New("git: Token.URL must not have a user or a password in it")
	}
	origin, err := originOf(parsed.Scheme, parsed.Host)
	if err != nil {
		return "", fmt.Errorf("git: Token.URL %w", err)
	}
	return origin, nil
}

// ServeCredential is the credential helper that Git starts, as the program of Token.Helper with CredentialCommand and
// the operation (get, store or erase) as its arguments. For get it reads the question of Git, and answers with the
// user name and the token only when the protocol, the host and the port are the ones of the repository; to any other
// question, and to store and erase, it answers nothing. What it writes to stderr says why it gave nothing, and never
// holds the token. It returns the exit status, which is 0 whenever it could read the question: Git goes on to fail
// for want of a credential, with words that the agent reads as an authentication failure.
func ServeCredential(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintf(stderr, "%sthe credential helper takes one operation, get, store or erase\n", helperPrefix)
		return 2
	}
	question, err := readQuestion(stdin)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%sthe question of Git cannot be read: %v\n", helperPrefix, err)
		return 1
	}
	if args[0] != "get" {
		// store and erase: the token is in its file, and nothing is kept or dropped.
		return 0
	}
	origin, file := getenv(envTokenOrigin), getenv(envTokenFile)
	if origin == "" || file == "" {
		_, _ = fmt.Fprintf(stderr, "%sthe credential helper was started without a token to give\n", helperPrefix)
		return 0
	}
	asked, err := originOf(question["protocol"], question["host"])
	if err != nil || asked != origin {
		_, _ = fmt.Fprintf(stderr, "%sno credential is given for %s: the token is only for %s, the host of spec.repository.url\n",
			helperPrefix, shown(question["protocol"]+"://"+question["host"]), origin)
		return 0
	}
	token, err := readToken(file)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%sthe token file %s %v\n", helperPrefix, file, err)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "username=%s\npassword=%s\n", cmp.Or(getenv(envTokenUsername), TokenUsername), token)
	return 0
}

// readQuestion reads the attributes that Git sends, up to an empty line or the end.
func readQuestion(stdin io.Reader) (map[string]string, error) {
	question := map[string]string{}
	scanner := bufio.NewScanner(io.LimitReader(stdin, maxCredentialInput))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			break
		}
		key, value, _ := strings.Cut(line, "=")
		question[key] = value
	}
	return question, scanner.Err()
}

// readToken reads the token from its file, again at every call, so that a Secret that was changed is used at once.
// The spaces and newlines at its ends are dropped, because a file made with echo has one. A token with a space or a
// control character inside is refused, because it would end the answer to Git and start another attribute.
func readToken(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot be opened: " + errnoText(err))
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxTokenBytes+1))
	switch {
	case err != nil:
		return "", errors.New("cannot be read: " + errnoText(err))
	case len(data) > maxTokenBytes:
		return "", fmt.Errorf("is larger than %d bytes, which no token is", maxTokenBytes)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("is empty")
	}
	for _, c := range []byte(token) {
		if c <= ' ' || c == 0x7f {
			return "", errors.New("has a space or a control character inside the token, which no token has")
		}
	}
	return token, nil
}

// errnoText is the reason of a failed open or read without the path, which the message gives once.
func errnoText(err error) string {
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return pathErr.Err.Error()
	}
	return err.Error()
}

// shown is a value of the question of Git, as a message can carry it: the host comes from a URL that a server can
// choose, by a redirect.
func shown(s string) string {
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	quoted := strconv.Quote(s)
	return quoted[1 : len(quoted)-1]
}

// TokenSource makes the token that the credential helper gives, for a token that is not a Secret that a person keeps but one that
// has to be made and made again, as that of a GitHub App is (docs/adr/0080). It puts the token where the helper reads it, in
// the file of Token, and the Runner never sees it.
type TokenSource interface {
	// Ensure makes sure that the file holds a token that lasts. It is asked before each command that asks the repository.
	Ensure(ctx context.Context) error
	// Renew makes another token, after the host refused the one that is held. It says whether it did, which it does not when one
	// was made a moment ago, and why when it could not.
	Renew(ctx context.Context) (renewed bool, err error)
}

// ErrNoToken is the cause of the Error of a command that was not run, because the token that it needs could not be made, and
// ErrNoRenewedToken of one that the host refused and for which no other token could be made. The Error is an Auth one when the
// source says that the host refused its credentials, as AuthFailed does.
var (
	ErrNoToken        = errors.New("the token for the command could not be made")
	ErrNoRenewedToken = errors.New("the host refused the token, and no other could be made")
)

// tokenWait is what the loop is promised of a call for a token, which has a timeout of its own of half a minute.
const tokenWait = time.Minute

// tokenFailure is why a token could not be made, with the words of the source, and renewal says that it is the one of a renewal.
type tokenFailure struct {
	err     error
	renewal bool
}

func (f *tokenFailure) Error() string { return f.err.Error() }

// Is makes errors.Is match ErrNoToken, or ErrNoRenewedToken.
func (f *tokenFailure) Is(target error) bool {
	if f.renewal {
		return target == ErrNoRenewedToken
	}
	return target == ErrNoToken
}

func (f *tokenFailure) Unwrap() error { return f.err }

// authFailed says whether the error of a source is the host refusing the credentials of the App.
func authFailed(err error) bool {
	var refused interface{ AuthFailed() bool }
	return errors.As(err, &refused) && refused.AuthFailed()
}
