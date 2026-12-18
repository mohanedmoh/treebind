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
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// What an Error can be caused by, besides the failure of the command itself, which
// is an *exec.ExitError. Use errors.Is.
var (
	// ErrNotAllowed means the subcommand, or an option, is not one the agent may
	// use.
	ErrNotAllowed = errors.New("not allowed")
	// ErrTimeout means the command ran for longer than its timeout and was
	// stopped, together with everything it had started.
	ErrTimeout = errors.New("timed out")
	// ErrCanceled means the caller's context ended and the command was stopped.
	ErrCanceled = errors.New("canceled")
	// ErrOutputLimit means the command wrote more than the limit to its
	// standard output and was stopped.
	ErrOutputLimit = errors.New("output limit exceeded")
)

// Error is what a command that did not succeed returns. Its text is fixed: it
// names the subcommand and what happened, never the arguments, which can hold a
// URL, and ends with the last lines of the standard error with the credentials of
// any URL removed.
type Error struct {
	// Subcommand is the first argument.
	Subcommand string
	// Option is the option that was refused, with ErrNotAllowed.
	Option string
	// Refspec is the refspec of a push that was refused, with ErrNotAllowed.
	Refspec string
	// Cause is one of the errors above, the *exec.ExitError of a command that
	// failed, or the error that kept it from starting.
	Cause error
	// ExitCode is the exit status of a command that failed, and zero otherwise.
	ExitCode int
	// Errno is the error of the system that a command that failed names in its
	// standard error, of those that say the volume cannot be written to (see
	// VolumeRefused), and zero otherwise. errors.Is matches it.
	Errno syscall.Errno
	// Auth is set when a command that failed says that the host refused its credentials, or asked for credentials
	// that it was not given (see AuthenticationFailed).
	Auth bool
	// FromSource is set, with Auth, when the token that the host refused was one that a TokenSource made, so that what is said of the
	// failure is about the App and not about a Secret that a person keeps.
	FromSource bool
	// Certificate is set when a command that failed says that the certificate of an https:// host does not verify, or
	// that the file of certificate authorities could not be used (see CertificateNotTrusted).
	Certificate bool
	// CertificateFile is set with Certificate when what Git could not use is the file of certificate authorities and
	// not the certificate of the host (see CertificateFileUnusable).
	CertificateFile bool
	// HostKey is set when ssh ended the connection of a command because of the host key (see HostKeyRefused).
	HostKey *HostKey
	// Replied is set when a command that asks the repository failed after it wrote to its standard output, which Git
	// does only once the repository has answered: the refs that ls-remote lists, the status of the refs of a push that
	// the repository refused (see AnswerOf).
	Replied bool
	// OOMKilled is set when a command failed after the kernel killed a process of the container for memory while it ran,
	// and MemoryLimit is then the memory limit of the container in bytes, or zero when it is not known (see KilledForMemory).
	// OverLimit is set when the container's own count says that its limit left it no memory: otherwise the node, or a limit
	// above the container's, may have run out.
	OOMKilled   bool
	OverLimit   bool
	MemoryLimit int64
	// Stderr is the last lines of the standard error, on one line, with the
	// credentials of any URL removed.
	Stderr string
	// Timeout and MaxOutput are the limits that applied, for the text.
	Timeout   time.Duration
	MaxOutput int64
}

// Error returns the text.
func (e *Error) Error() string {
	var text string
	switch {
	case errors.Is(e.Cause, ErrNotAllowed) && e.Option != "":
		return fmt.Sprintf("git: the option %s is not one the agent may pass to %s", quote(e.Option), e.Subcommand)
	case errors.Is(e.Cause, ErrNotAllowed) && e.Refspec != "":
		return fmt.Sprintf("git: the refspec %s is not one the agent may push: it has to name a branch, and nothing that forces, "+
			"deletes or matches many", quote(e.Refspec))
	case errors.Is(e.Cause, ErrNotAllowed):
		return fmt.Sprintf("git: the subcommand %s is not one the agent may run", quote(e.Subcommand))
	case errors.Is(e.Cause, ErrGitDirUntrusted):
		return fmt.Sprintf("git %s was not run: %v", e.Subcommand, e.Cause)
	case errors.Is(e.Cause, ErrNoRenewedToken):
		return fmt.Sprintf("git %s failed because the host refused its token, and no other could be made: %v", e.Subcommand, e.Cause)
	case errors.Is(e.Cause, ErrNoToken):
		return fmt.Sprintf("git %s was not run, because the token for it could not be made: %v", e.Subcommand, e.Cause)
	case errors.Is(e.Cause, ErrTimeout):
		text = fmt.Sprintf("git %s did not finish within %s and was stopped", e.Subcommand, e.Timeout)
	case errors.Is(e.Cause, ErrCanceled):
		text = fmt.Sprintf("git %s was stopped because its caller gave up", e.Subcommand)
	case errors.Is(e.Cause, ErrOutputLimit):
		text = fmt.Sprintf("git %s wrote more than %d bytes to its output and was stopped", e.Subcommand, e.MaxOutput)
	case e.signal() != 0:
		// A command that a signal ended has no exit status.
		text = fmt.Sprintf("git %s was killed (signal %d)", e.Subcommand, e.signal())
		if e.OOMKilled {
			text += " by the kernel " + memoryText(e.OverLimit, e.MemoryLimit)
		}
	case e.ExitCode != 0 && e.OOMKilled:
		text = fmt.Sprintf("git %s failed with exit status %d after the kernel killed a process that it started %s",
			e.Subcommand, e.ExitCode, memoryText(e.OverLimit, e.MemoryLimit))
	case e.ExitCode != 0:
		text = fmt.Sprintf("git %s failed with exit status %d", e.Subcommand, e.ExitCode)
	default:
		text = fmt.Sprintf("git %s could not run: %v", e.Subcommand, e.Cause)
	}
	if e.Stderr != "" {
		text += ": " + e.Stderr
	}
	return text
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Cause }

// signal returns the signal that ended Git, and zero when Git ended by itself or did not run.
func (e *Error) signal() syscall.Signal {
	if exit, ok := errors.AsType[*exec.ExitError](e.Cause); ok {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return status.Signal()
		}
	}
	return 0
}

// Is makes errors.Is(err, syscall.ENOSPC) true of a command that said the volume
// was full, and the same for the other errors of volumeErrnos.
func (e *Error) Is(target error) bool { return e.Errno != 0 && target == e.Errno }

// volumeErrnos are the errors of the system that say that the volume cannot be
// written to: it is full, over its quota or read-only. Git names them in its
// standard error in the words of strerror, which LC_ALL=C (config.go) makes the
// ones that Go uses, but for the case of the first letter.
var volumeErrnos = []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS}

// VolumeRefused reports whether err says that the volume could not be written to,
// because it is full, over its quota or read-only: an error of the system, or an
// Error of a command that said so.
func VolumeRefused(err error) bool {
	for _, errno := range volumeErrnos {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// volumeErrno is the one of volumeErrnos that the standard error of a command
// names, or zero. Only the lines in which Git says why it failed are read, the
// ones it starts with "error:" or "fatal:": a warning of ssh, such as one that
// it cannot make a directory in a home on a read-only file system, comes with
// every connection and says nothing of why the command failed. A line that Git
// starts with "remote:" was sent by the repository, and is of its volume and not
// of this one.
func volumeErrno(stderr string) syscall.Errno {
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, "error:") && !strings.HasPrefix(line, "fatal:") {
			continue
		}
		line = strings.ToLower(line)
		for _, errno := range volumeErrnos {
			if strings.Contains(line, errno.Error()) {
				return errno
			}
		}
	}
	return 0
}

// AuthenticationFailed reports whether err is the Error of a command that the Git host did not let in: it refused the
// token or the key, as for one that is wrong, expired or revoked, or a push with one that has no access to write, or it
// asked for a credential that the agent does not have for it, as for a private repository without a token or a host
// that a redirect leads to (docs/adr/0049). A host that cannot be reached, a repository that it says is not there, and
// a 403 of a fetch are not one: a host can say "not found" for a repository that a token cannot see, and a 403 of a
// fetch is as well a rate limit, an abuse block, an allow list of addresses or a firewall, which a new token does not
// put right. Those stay a failed fetch.
func AuthenticationFailed(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Auth
}

// CertificateNotTrusted reports whether err is the Error of a command that did not talk to the host because its
// certificate does not verify against the certificate authorities, or does not name the host, or because the file of
// the authorities cannot be read or holds none.
func CertificateNotTrusted(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Certificate
}

// CertificateFileUnusable reports whether err is a CertificateNotTrusted whose cause is the file of the certificate
// authorities, which is missing or holds no certificate that libcurl can read, and not the certificate of the host.
func CertificateFileUnusable(err error) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Certificate && e.CertificateFile
}

// certificateFileWords are how the words of Git begin, after the address, when the file of the authorities is the
// cause: the image says the first, and a Git with GnuTLS the second.
var certificateFileWords = []string{
	"error adding trust anchors from file:",
	"Problem with the SSL CA cert",
}

// certificateWords are how the words of Git about a certificate that it refused begin, after the address. They differ
// with the TLS library of libcurl: the agent image has OpenSSL, and a Git of Debian or Ubuntu has GnuTLS. A new base
// image of the agent has to be checked against them (docs/releasing.md).
var certificateWords = []string{
	"SSL certificate OpenSSL verify result:",
	"SSL certificate problem:",
	"SSL: no alternative certificate subject name",
	"error adding trust anchors from file:",
	"server certificate verification failed.",
	"SSL certificate verification failed:",
	"SSL: certificate subject name",
	"Problem with the SSL CA cert",
}

// certificateRefused says whether the standard error holds the line in which Git says, with LC_ALL=C, that it refused
// the certificate of the host. Only a line that Git starts about the address is read, and only what follows the
// address, so that neither a repository nor an address can make this reason appear.
func certificateRefused(stderr string) bool {
	return refusedWith(stderr, certificateWords)
}

// certificateFileRefused says whether the line that certificateRefused reads is one in which the file of the
// authorities is what Git could not use.
func certificateFileRefused(stderr string) bool {
	return refusedWith(stderr, certificateFileWords)
}

// refusedWith says whether a line that Git starts about an address goes on, after the address, with one of the words.
func refusedWith(stderr string, words []string) bool {
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, "fatal: unable to access '") {
			continue
		}
		after := line[strings.LastIndex(line, "': ")+len("': "):]
		for _, begin := range words {
			if strings.HasPrefix(after, begin) {
				return true
			}
		}
	}
	return false
}

// readOnlyKey is what GitHub says over ssh to a push with a deploy key that has no access to write. ssh passes it on
// from the host without "remote:", and it is only read for a push.
const readOnlyKey = "ERROR: The key you are authenticating with has been marked as read only."

// authenticationFailed says whether the standard error of the subcommand that failed holds the words in which Git or
// ssh say that the host did not let it in, with LC_ALL=C. A line that Git starts with "remote:" was sent by the
// repository, and is not read: a host could make any reason of a failure appear with it.
func authenticationFailed(sub, stderr string) bool {
	push := sub == subcommandPush
	for line := range strings.Lines(stderr) {
		if strings.HasPrefix(line, "remote:") {
			continue
		}
		switch {
		// https: the host refused the credential that it was given (401 after the helper answered).
		case strings.HasPrefix(line, "fatal: Authentication failed for "),
			// https: the host asked for a credential, and the helper gave none for it, and no one can be asked.
			strings.HasPrefix(line, "fatal: could not read Username for "),
			strings.HasPrefix(line, "fatal: could not read Password for "),
			// https: what Git says when it gets the status itself.
			strings.Contains(line, "The requested URL returned error: 401"),
			// https: a push with a credential that the host took and that has no access to write. Only for a push.
			push && strings.Contains(line, "The requested URL returned error: 403"),
			// ssh: user@host: Permission denied (publickey).
			strings.Contains(line, ": Permission denied ("),
			strings.Contains(line, "Too many authentication failures"),
			// ssh, GitHub: a deploy key without write access. Only for a push.
			push && strings.HasPrefix(line, readOnlyKey):
			return true
		}
	}
	return false
}

// quote shows an argument that is not a known subcommand, shortened, because a
// caller's mistake should not put a long string into a log.
func quote(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return strconv.Quote(s)
}
