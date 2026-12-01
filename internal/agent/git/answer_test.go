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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// exampleURL is a repository that no test reaches: the fake Git does not.
const exampleURL = "ssh://git@git.example.org/srv/repo.git"

// askedLog is what the hook Options.Asked was told.
type askedLog struct {
	mu     sync.Mutex
	errors []error
}

func (l *askedLog) asked(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, err)
}

func (l *askedLog) told() []error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]error(nil), l.errors...)
}

func TestAskedIsToldOfEachCommandThatAsksTheRepositoryAndOfNoOther(t *testing.T) {
	log := &askedLog{}
	r := fakeGit(t, tempDir(t), "exit 0", func(o *Options) { o.Asked = log.asked })
	ctx := context.Background()

	for _, args := range [][]string{
		{cmdLsRemote, "--", exampleURL},
		{cmdFetch, "--quiet", "--", exampleURL, "main"},
		{cmdPush, "--porcelain", "--", exampleURL, "abc:refs/heads/main"},
		{cmdRevParse, refHead},
		{cmdStatus},
	} {
		if _, err := r.Run(ctx, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// A subcommand that is not allowed is not run, and so not told.
	if _, err := r.Run(ctx, "clone", exampleURL); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("clone: %v, want it refused", err)
	}

	told := log.told()
	if len(told) != 3 {
		t.Fatalf("Asked was told %d times (%v), want 3: ls-remote, fetch and push", len(told), told)
	}
	for _, err := range told {
		if err != nil || AnswerOf(err) != HostAnswered {
			t.Errorf("a command that succeeded was told as %v (%v), want nil and HostAnswered", err, AnswerOf(err))
		}
	}
}

func TestAskedIsNotToldOfACommandThatTheLookAtTheGitDirectoryRefused(t *testing.T) {
	r := agentRepo(t)
	writeInGitDir(t, r, "info/attributes", "* filter=x\n")
	log := &askedLog{}
	runner := r.runner(func(o *Options) { o.VerifyGitDir = true; o.Asked = log.asked })

	if _, err := r.run(runner, cmdLsRemote, "--", exampleURL); !errors.Is(err, ErrGitDirUntrusted) {
		t.Fatalf("got %v, want the Git directory refused", err)
	}
	if told := log.told(); len(told) != 0 {
		t.Errorf("Asked was told %v of a command that was not run, want nothing", told)
	}
}

func TestWhatTheEndOfACommandSaysOfTheGitHost(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		timeout    time.Duration
		maxOutput  int64
		want       HostAnswer
	}{
		{name: "it succeeded", body: "exit 0", want: HostAnswered},
		{
			name: "ssh could not connect",
			body: "echo 'ssh: connect to host git.example.org port 22: Connection refused' >&2\n" +
				"echo 'fatal: Could not read from remote repository.' >&2\nexit 128",
			want: HostUnexplained,
		},
		{
			name: "https could not connect",
			body: "echo \"fatal: unable to access 'https://git.example.org/x.git/': Could not connect to server\" >&2\nexit 128",
			want: HostUnexplained,
		},
		{
			name: "the host said that the repository is not there",
			body: "echo \"fatal: repository 'https://git.example.org/x.git/' not found\" >&2\nexit 128",
			want: HostUnexplained,
		},
		{
			name: "the host refused the credential",
			body: "echo \"fatal: Authentication failed for 'https://git.example.org/x.git/'\" >&2\nexit 128",
			want: HostAnswered,
		},
		{
			name: "ssh was not let in",
			body: "echo 'git@git.example.org: Permission denied (publickey).' >&2\nexit 128",
			want: HostAnswered,
		},
		{
			name: "the volume is full",
			body: "echo 'fatal: write error: No space left on device' >&2\nexit 128",
			want: HostSaidNothing,
		},
		{name: "it timed out", body: "while :; do :; done", timeout: 200 * time.Millisecond, want: HostUnexplained},
		{name: "it wrote more than its limit", body: "printf '%0100d'", maxOutput: 10, want: HostAnswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &askedLog{}
			r := fakeGit(t, tempDir(t), tc.body, func(o *Options) { o.Asked = log.asked; o.MaxOutput = tc.maxOutput })
			_, err := r.RunTimeout(context.Background(), tc.timeout, cmdLsRemote, "--", exampleURL)
			told := log.told()
			if len(told) != 1 || told[0] != err {
				t.Fatalf("Asked was told %v, want once, the error that the call returned (%v)", told, err)
			}
			if got := AnswerOf(err); got != tc.want {
				t.Errorf("AnswerOf(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

func TestACommandThatIsStoppedOrCannotStartSaysNothingOfTheHost(t *testing.T) {
	log := &askedLog{}
	r := fakeGit(t, tempDir(t), "while :; do :; done", func(o *Options) { o.Asked = log.asked })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := r.Run(ctx, cmdFetch, "--", exampleURL)
	if !errors.Is(err, ErrCanceled) || AnswerOf(err) != HostSaidNothing {
		t.Errorf("a fetch whose caller gave up: %v, AnswerOf = %v, want HostSaidNothing", err, AnswerOf(err))
	}

	gone := fakeGit(t, tempDir(t), "exit 0", func(o *Options) { o.Asked = log.asked; o.Git = "/nonexistent/git" })
	_, err = gone.Run(context.Background(), cmdLsRemote, "--", exampleURL)
	if err == nil || AnswerOf(err) != HostSaidNothing {
		t.Errorf("a Git that cannot start: %v, AnswerOf = %v, want HostSaidNothing", err, AnswerOf(err))
	}
}

// A push that the repository refused is its answer, in the status of the refs that Git writes to the standard output, and
// a push that reached no repository writes none.
func TestAPushThatTheRepositoryRefusedIsAnAnswerAndOneThatReachedNoneIsNot(t *testing.T) {
	r := newRepo(t, outsideWork)
	fake, _ := r.fakeSSH()
	url, remote := r.remote()
	runner := r.runner(func(o *Options) { o.SSH.Program = fake })
	r.write("new.txt", "new\n")
	r.plain("add", "new.txt")
	r.plain("commit", "-q", "-m", "new")
	push := func(to string) error {
		_, err := r.run(runner, cmdPush, flagPorcelain, "--", to, "HEAD:refs/heads/main")
		return err
	}

	// The repository's own rule refuses every push.
	r.scriptAt(filepath.Join(remote, "hooks", "pre-receive"), "echo 'the branch is protected' >&2\nexit 1")
	if err := push(url); err == nil || AnswerOf(err) != HostAnswered {
		t.Errorf("a push that a hook of the repository refused: %v, AnswerOf = %v, want HostAnswered", err, AnswerOf(err))
	}

	// The repository has moved, and the push is not a fast-forward.
	if err := os.Remove(filepath.Join(remote, "hooks", "pre-receive")); err != nil {
		t.Fatal(err)
	}
	r.plain("reset", "-q", "--hard", "HEAD~1")
	r.write("other.txt", "other\n")
	r.plain("add", "other.txt")
	r.plain("commit", "-q", "-m", "other")
	if err := push(url); err != nil {
		t.Fatalf("a push of the other commit did not work: %v", err)
	}
	r.plain("reset", "-q", "--hard", "HEAD~1")
	r.write("third.txt", "third\n")
	r.plain("add", "third.txt")
	r.plain("commit", "-q", "-m", "third")
	if err := push(url); err == nil || AnswerOf(err) != HostAnswered {
		t.Errorf("a push that is not a fast-forward: %v, AnswerOf = %v, want HostAnswered", err, AnswerOf(err))
	}

	// No repository answers at that path.
	if err := push("ssh://localhost" + filepath.Join(r.root, "nothing.git")); err == nil || AnswerOf(err) != HostUnexplained {
		t.Errorf("a push that reached no repository: %v, AnswerOf = %v, want HostUnexplained", err, AnswerOf(err))
	}
}

func TestACommandThatDoesNotAskTheRepositoryHasNoReplyWhateverItWrote(t *testing.T) {
	r := fakeGit(t, tempDir(t), "echo 'what a local command writes'\nexit 1")
	_, err := r.Run(context.Background(), cmdStatus)
	if e, ok := errors.AsType[*Error](err); !ok || e.ExitCode != 1 || e.Replied {
		t.Errorf("a local command that failed after it wrote: %+v, want an Error with no reply", err)
	}
	_, err = r.Run(context.Background(), cmdLsRemote, "--", exampleURL)
	if e, ok := errors.AsType[*Error](err); !ok || !e.Replied {
		t.Errorf("ls-remote that failed after it wrote: %+v, want an Error with a reply", err)
	}
}

func TestAnswerOfErrorsThatAreNotOfACommand(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want HostAnswer
	}{
		{nil, HostAnswered},
		{errors.New("not an Error of the Runner"), HostSaidNothing},
		{&Error{Subcommand: cmdFetch, ExitCode: 128, HostKey: &HostKey{Host: "git.example.org"}}, HostAnswered},
		{fmt.Errorf("wrapped: %w", &Error{Subcommand: cmdFetch, ExitCode: 128, Auth: true}), HostAnswered},
		{&Error{Subcommand: cmdFetch, ExitCode: 128, Errno: syscall.EROFS}, HostSaidNothing},
		{&Error{Subcommand: cmdFetch, Cause: ErrNotAllowed}, HostSaidNothing},
		{&Error{Subcommand: cmdFetch, ExitCode: 1}, HostUnexplained},
		{&Error{Subcommand: cmdPush, ExitCode: 1, Replied: true}, HostAnswered},
	} {
		if got := AnswerOf(tc.err); got != tc.want {
			t.Errorf("AnswerOf(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestOnlyTheSubcommandsThatAskTheRepositoryAreTold(t *testing.T) {
	var asking []string
	for sub := range allowed {
		if asksRepository[sub] {
			asking = append(asking, sub)
		}
	}
	// Every allowed subcommand that takes a URL is one of them.
	for _, sub := range []string{cmdLsRemote, cmdFetch, cmdPush} {
		if !asksRepository[sub] || !allowed[sub] {
			t.Errorf("%s is not told, or not allowed", sub)
		}
	}
	if len(asking) != 3 {
		t.Errorf("the allowed subcommands that are told are %s, want ls-remote, fetch and push", strings.Join(asking, ", "))
	}
}
