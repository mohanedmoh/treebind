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

// Package commit commits the changes that a scan found settled (docs/adr/0031). It is given the changes and
// makes one commit of them, by the one identity of the agent and with the message of the template, and it
// writes nothing else.
//
// The steps are few, and each is there for something that was tried against Git:
//
//   - The index is first made equal to HEAD (reset), so that whatever a run that was killed left staged, and
//     whatever the filter no longer keeps, does not ride along in the commit.
//   - The files are staged by name, which Git reads from its standard input (docs/adr/0104): a name is not a pattern
//     (a[1].txt must not take in a1.txt), and a list of thousands of names does not fit in the arguments of a command.
//   - Only the paths that were given are committed. A file that took the place of a directory takes the files of that
//     directory out of the index, so whatever else is staged is taken out again, as literal paths from a file in the
//     state directory of the agent, which the scan leaves out. The one exception is the removal of a file below a given
//     file that took the name of its directory: a tree cannot hold both, and a removal discloses nothing. A given path
//     that this took out is in Result.Left, and so is a file whose name Git refuses, which it passes over.
//   - Only what was judged settled is committed (docs/adr/0052). A file that is not as the scan saw it is not
//     staged, the content of the others is hashed before they are staged, and what the index then holds is compared
//     with those hashes. What differs is taken out of the index again, and the file settles once more.
//   - Git stages none of a list that has a path it cannot take, so a file that became a directory, or that is behind a
//     link, since it was looked at is dropped and the rest is tried again. A removal behind a directory that is a link
//     now is taken out of the index by itself, because Git does not look behind the link.
//   - The files that are in the commit are the ones that the index differs by from HEAD, which is how many
//     files the message says and also how nothing to commit is told: a file that was changed back is no change.
//   - The message is kept verbatim, so that it is stored as the template rendered it: the default cleanup of Git
//     collapses blank lines that come one after the other and strips the spaces at the end of a line.
//
// The writer lock is checked once, immediately before the first write. A commit that fails leaves the index as
// HEAD, so that a pull is not blocked by what it staged.
//
// Nothing is committed while the journal of an update that was cut off is in the state directory (docs/adr/0028):
// the files that the update had written are what the scan lists as changes, and they are the agent's, half written
// for some, and not the application's. The repair, which a pull begins with and the agent runs at once after a pull that
// failed, puts them back, the next pull applies the update again, and the files that are still changes after the repair are
// committed then, by a scan that follows.
package commit

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/breaker"
	"github.com/treebind/treebind/internal/agent/checkout"
	"github.com/treebind/treebind/internal/agent/commitmsg"
	"github.com/treebind/treebind/internal/agent/diskspace"
	"github.com/treebind/treebind/internal/agent/git"
	"github.com/treebind/treebind/internal/agent/layout"
	"github.com/treebind/treebind/internal/agent/paths"
	"github.com/treebind/treebind/internal/agent/pull"
	"github.com/treebind/treebind/internal/agent/scan"
	"github.com/treebind/treebind/internal/agent/secretscan"
)

const (
	// ReasonCommitFailed is the reason of a commit that could not be made: Git said no, the writer lock could not
	// be checked, or the volume refused a write. The files are still there, and the next scan finds them again. A
	// Git directory that holds more than the agent put there has its own reason, the one of the checkout.
	ReasonCommitFailed = "CommitFailed"
	// ReasonInsufficientSpace is the reason of a commit that was not made for want of room, or that a full volume refused
	// (docs/adr/0051). It is the reason of the checkout for the same cause.
	ReasonInsufficientSpace = diskspace.ReasonInsufficientSpace
	// ReasonSigningFailed is the reason of a commit that was not made because its signing key cannot be used.
	ReasonSigningFailed = checkout.ReasonSigningFailed

	// listFile is the file in the state directory that holds the paths that git reset takes out of the index.
	listFile = "commit-paths"

	// literal is the magic of a pathspec that makes the rest of it a path and not a pattern.
	literal = ":(literal)"

	// removed is the status of a staged removal.
	removed = "D"

	// emptyTree is the tree that a commit that has no parent is compared with. The agent's repositories use SHA-1.
	emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

	// undoTimeout is how long putting the index back may take after a commit that failed, when the agent was
	// told to stop in the middle of it.
	undoTimeout = 5 * time.Second
)

// Outcome says what a call of Commit came to.
type Outcome string

const (
	// Committed means a commit was made.
	Committed Outcome = "Committed"
	// NothingToCommit means the changes that were given came to nothing: they were all gone, were changed back, could
	// not be staged without paths that were not given (Result.Left), may not be read (Result.Unreadable), or are not what
	// they were judged settled with (Result.Unsettled), so that the index equals HEAD. It is not a failure, and nothing
	// was committed.
	NothingToCommit Outcome = "NothingToCommit"
	// Deferred means nothing was looked at and nothing was committed, because an update of the checkout was cut off and
	// a pull has not put it right yet (pull.UpdateCutOff). It is not a failure: the changes are given again by the scans
	// that follow, and are committed once the pull has put back the files of the update.
	Deferred Outcome = "Deferred"
)

// Result is what a commit did.
type Result struct {
	Outcome Outcome
	// Commit is the id of the commit that was made, and is empty when none was.
	Commit string
	// Files is how many files the commit holds.
	Files int
	// Gone is how many of the changes that were given were left out because the file was gone by then.
	Gone int
	// Rest is how many of the changes that were given are for later commits, because this one had its fill.
	Rest int
	// Left are the paths of the changes that were given and are not in the commit, because Git could not stage them
	// without paths that were not given, or only beside a given path that is not committed, or takes no file of such a
	// name. It is not an error, and the files are still changes at the next scan.
	Left []string
	// Blocked are the given files, among Left, that cannot be committed while the repository holds another file.
	Blocked []Blocked
	// Unsettled are the paths of the changes that were given and are not committed, because the file is not what it was
	// judged settled with any more: it was written, removed or made again, or it is a database that came into use. They
	// are to settle again.
	Unsettled []string
	// Unreadable are the paths of the changes that were given and are not committed, because the agent may not read them.
	// The others are committed, and these are tried again at every scan.
	Unreadable []string
	// LeftForDatabase are the paths of the changes that were given and are not committed because of a SQLite database:
	// one that came into use since the scan, or a file beside one. Their files need not have changed.
	LeftForDatabase []string
	// Secrets are the given files that hold what looks like a secret that their committed version does not hold, with the
	// rules that found it (docs/adr/0055). They are not committed, are looked at again at every commit, and a commit that is
	// made names them in its message.
	Secrets []Secret
	// Large are the given files that are larger than Options.MaxFileBytes, with their sizes (docs/adr/0073). They are not read
	// and not committed, are looked at again at every commit, and a commit that is made names them in its message. A removal is
	// not one of them: it holds no content.
	Large []LargeFile
	// LargeLimit is Options.MaxFileBytes, set when Large is not empty, for the message that names the files.
	LargeLimit int64
	// NotScanned are the files of the commit that it holds without a scan for secrets, because they are larger than
	// MaxScanned. The message of the commit names them.
	NotScanned []string
	// Warning says what did not work after a commit that did: it could not be counted by the breaker, so that the limit may be
	// exceeded by it. It is empty when there is nothing to say.
	Warning string
}

// Secret is a given file that is left out because it holds what looks like a secret, and the rules that found it. What
// was found is never kept.
type Secret struct {
	Path  string
	Rules []string
}

// LargeFile is a given file that is left out because it is larger than the limit, with the size that the scan saw.
type LargeFile struct {
	Path string
	Size int64
}

// Blocked is a given file that took the name of a directory in which the repository holds a file that is not synced.
type Blocked struct {
	// Path is the given file, and By the file that is not synced, whose removal a commit of Path would force.
	Path, By string
}

// Error is a commit that could not be made.
type Error struct {
	// Reason is a stable reason in the sense of docs/adr/0004.
	Reason string
	// Message says what is wrong, for people.
	Message string
	// Err is the error underneath, which may be nil.
	Err error
}

func (e *Error) Error() string { return e.Message }

// Unwrap returns the error underneath.
func (e *Error) Unwrap() error { return e.Err }

// Options say where to commit and who commits.
type Options struct {
	// Layout is where the checkout is.
	Layout layout.Layout
	// Git are the settings of the Runner. The directories and the look at the Git directory are taken from
	// Layout, and the identity from the author below.
	Git git.Options
	// AuthorName and AuthorEmail are the author and the committer of every commit. Both are given or neither:
	// with neither, the defaults of package commitmsg are the author.
	AuthorName, AuthorEmail string
	// MessageTemplate is the template of the message of a commit. commitmsg.DefaultTemplate when it is empty.
	MessageTemplate string
	// Filter says which files are synced: the one of the scan and of the push. The filter of a Treebind with no patterns
	// when nil.
	Filter *paths.Filter
	// Fence is called immediately before the first write, and nothing is written when it returns an error. It is
	// the check that the agent still holds the writer lock (docs/adr/0023). With none, nothing is checked.
	Fence func(ctx context.Context) error
	// Gate is the breaker that bounds the commits of an hour (docs/adr/0035). It is asked before anything is written, and
	// told when a commit was made. With none, nothing is bounded.
	Gate breaker.Gate
	// Free says what the volume has free, which is asked before anything is written. diskspace.Of when nil.
	Free diskspace.Probe
	// Now is the clock of the wait after a commit that a full volume refused (see held). time.Now when nil.
	Now func() time.Time
	// Secrets scans what is committed for secrets (docs/adr/0055): a file in which it finds what the committed version of the
	// file does not hold is left out. With none, nothing is scanned.
	Secrets *secretscan.Scanner
	// SecretScanExclude are the patterns of the files that are committed without a scan, as spec.commit.secretScan.exclude
	// gives them. A pattern that paths.Check refuses is an error of New.
	SecretScanExclude []string
	// MaxFileBytes is the largest file that is committed: a file whose size the scan saw is larger than this is left out,
	// without a read (docs/adr/0073). Zero is no limit.
	MaxFileBytes int64
	// MaxDeletions is the most files that the branch may lose when less than half of its files would be left (docs/adr/0108). It is
	// the number that an update of the directory has too, and pull.DefaultMaxDeletions when it is zero.
	MaxDeletions int
}

// Committer commits into one checkout. It is not safe for concurrent use: the agent commits one at a time,
// in the same loop as its pulls and its scans.
type Committer struct {
	o   Options
	git *git.Runner
	// ids are the ids of the content of the files that a commit that did not fit looked up, by what the scan saw of them (see room).
	ids map[scan.Seen]string
	// refused is the last commit that a full volume refused while it was written, and is nil when the last one was not (see held).
	refused *refusedTry
	// beforeAdd is called between the look at what the files hold and the command that stages them, when it is set. It is
	// for a test that writes a file at that moment, as an application does.
	beforeAdd func()
	// readTimeout is how long the reading of the files of one commit may take.
	readTimeout time.Duration
	// maxFiles and maxBytes are the budget of one commit.
	maxFiles int
	maxBytes int64
	// later has the files that the last commit had no place for, by the hashes of their paths with the seed, in order. The paths
	// themselves would keep the names of an earlier scan in memory.
	later []uint64
	seed  maphash.Seed
	// notScanned are the compiled SecretScanExclude, and maxScanned the largest file that is scanned: MaxScanned, and
	// less in a test.
	notScanned []*paths.Pattern
	maxScanned int64
	// leftForSecrets are the files that the last commit left out for a secret, by their paths, with what the scan saw of
	// them: one that a scan sees as it was is left out again without a read.
	leftForSecrets map[string]leftSecret
	// leftHead is the commit that HEAD was at when leftForSecrets was made.
	leftHead string
	// scanned, when it is set, is told of each file whose content is scanned, for a test.
	scanned func(path string)
	// counted, when it is set, is told of each file of the branch that is counted (see checkDeletions), for a test.
	counted func(path string)
}

// New checks the author and the template, and makes a Committer. A wrong author or template is an error that
// names it, so that it is a failed check at the start of the agent and not a commit that fails every time.
func New(o Options) (*Committer, error) {
	if (o.AuthorName == "") != (o.AuthorEmail == "") {
		return nil, errors.New("commit: the author needs a name and an email, or neither")
	}
	if o.AuthorName == "" {
		o.AuthorName, o.AuthorEmail = commitmsg.DefaultAuthorName, commitmsg.DefaultAuthorEmail
	}
	if err := commitmsg.ValidateAuthor(o.AuthorName, o.AuthorEmail); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	if o.MessageTemplate == "" {
		o.MessageTemplate = commitmsg.DefaultTemplate
	}
	if _, err := commitmsg.Render(o.MessageTemplate, commitmsg.DataOf(1, "a")); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	if o.Filter == nil {
		filter, err := paths.NewFilter(nil, nil, o.Layout.NeverSynced(), paths.Options{})
		if err != nil {
			return nil, fmt.Errorf("commit: %w", err)
		}
		o.Filter = filter
	}
	if o.MaxDeletions < 0 {
		return nil, errors.New("commit: MaxDeletions must not be negative")
	}
	if o.MaxDeletions == 0 {
		o.MaxDeletions = pull.DefaultMaxDeletions
	}
	options := o.Git
	options.Identity = git.Identity{Name: o.AuthorName, Email: o.AuthorEmail}
	runner, err := git.New(checkout.RunnerOptions(o.Layout, options))
	if err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	// The files are read for their hashes and then by the Git that stages them, so the reading is given as long as a command is.
	readTimeout := o.Git.Timeout
	if readTimeout == 0 {
		readTimeout = git.DefaultTimeout
	}
	notScanned := make([]*paths.Pattern, 0, len(o.SecretScanExclude))
	for _, pattern := range o.SecretScanExclude {
		compiled, err := paths.Compile(pattern, paths.Options{})
		if err != nil {
			return nil, fmt.Errorf("commit: the pattern %q of the files that are not scanned for secrets: %w", pattern, err)
		}
		notScanned = append(notScanned, compiled)
	}
	return &Committer{o: o, git: runner, readTimeout: readTimeout, maxFiles: commitMaxFiles, maxBytes: commitMaxBytes,
		seed: maphash.MakeSeed(), notScanned: notScanned, maxScanned: MaxScanned}, nil
}

// Commit commits the changes, which are the paths of a scan. It makes one commit, or none when they come to
// nothing or an update that was cut off waits for a pull. A commit that could not be made is an *Error.
//
// The ones that wait are the other changes of the scan, which have not settled. They are not committed, and the removals among them are
// counted (see checkDeletions).
func (c *Committer) Commit(ctx context.Context, changes []scan.Change, waiting ...scan.Change) (Result, error) {
	// Before anything else, whatever the changes are and however long they have settled: a scan cannot tell a file
	// that the update had written from one that the application wrote, and the journal can. The pull is the one
	// writer of the journal, and runs in the same loop as the commits and never beside one, so a look here holds
	// until the commit has been made.
	cut, err := pull.UpdateCutOff(c.o.Layout)
	if err != nil {
		return Result{}, c.fail(err, "nothing was committed, because the state directory cannot be looked at for an update "+
			"that was cut off: %v", err)
	}
	if cut {
		return Result{Outcome: Deferred}, nil
	}
	given, gone, err := c.pathsOf(changes)
	if err != nil {
		return Result{}, c.fail(err, "the changes cannot be committed: %v", err)
	}
	if len(given) == 0 {
		return Result{Outcome: NothingToCommit, Gone: gone}, nil
	}
	if err := c.checkDeletions(ctx, given, waiting, nil); err != nil {
		return Result{}, err
	}
	room, measured := diskspace.RoomOf(c.o.Free, c.o.Layout.GitDir)
	if err := c.held(changes, room, measured); err != nil {
		return Result{}, err
	}
	if measured {
		if err := c.room(ctx, changes, room); err != nil {
			return Result{}, err
		}
	}
	if err := c.allow(ctx); err != nil {
		return Result{}, err
	}
	// What the files hold is read before the lock is checked, so that the check is still immediately before the first
	// write however long the reading takes.
	looked, err := c.look(ctx, given)
	if err != nil {
		return Result{}, c.fail(err, "nothing was committed, because a file that had settled cannot be read: %v", err)
	}
	if left := looked.leftOut(); len(left) > 0 {
		if err := c.checkDeletions(ctx, given, waiting, left); err != nil {
			return Result{}, err
		}
	}
	held, settled, unsettled, unreadable, rest := looked.held, looked.settled, looked.unsettled, looked.unreadable, looked.rest
	if len(settled) == 0 {
		return Result{Outcome: NothingToCommit, Gone: gone, Unsettled: unsettled, Unreadable: unreadable, Rest: len(rest),
			Secrets: looked.secrets, Large: looked.large, LargeLimit: c.largeLimit(looked.large)}, nil
	}
	if c.o.Fence != nil {
		if err := c.o.Fence(ctx); err != nil {
			return Result{}, c.fail(err, "nothing was committed, because the writer lock could not be checked: %v", err)
		}
	}
	result, err := c.write(ctx, settled, held, looked)
	if err != nil {
		c.undo(ctx)
		failure := c.fail(err, "the changes of the directory cannot be committed: %v", err)
		c.remember(changes, room, measured, failure)
		return Result{}, failure
	}
	c.refused = nil
	result.Gone = gone
	result.Unreadable = unreadable
	result.Rest = len(rest)
	result.Unsettled = append(result.Unsettled, unsettled...)
	slices.Sort(result.Unsettled)
	result.Secrets = looked.secrets
	result.Large = looked.large
	result.LargeLimit = c.largeLimit(looked.large)
	return result, nil
}

// largeLimit is the limit that the files of a result were left out for, or zero when there are none.
func (c *Committer) largeLimit(large []LargeFile) int64 {
	if len(large) == 0 {
		return 0
	}
	return c.o.MaxFileBytes
}

// allow asks the breaker whether a commit may be made. A hold is the reason TooManyCommits, with the words of the breaker, and
// a count that cannot be made is a failed commit: what cannot be counted is not guessed.
func (c *Committer) allow(ctx context.Context) error {
	if c.o.Gate == nil {
		return nil
	}
	err := c.o.Gate.Allow(ctx)
	if err == nil {
		return nil
	}
	if held, ok := errors.AsType[*breaker.HeldError](err); ok {
		return &Error{Reason: breaker.ReasonTooManyCommits, Message: held.Error(), Err: err}
	}
	return c.fail(err, "nothing was committed, because the commits of the last hour cannot be counted: %v", err)
}

// pathsOf is the changes that have something to stage, and how many were left out because the file is gone. A path
// that is not a clean path of the synced directory is refused, because it is not what a scan lists.
func (c *Committer) pathsOf(changes []scan.Change) (given []scan.Change, gone int, err error) {
	lstat, done := c.o.Layout.LstatWorkTree()
	defer done()
	given = changes
	for i, change := range changes {
		p := change.Path
		if p == "" || strings.ContainsRune(p, 0) || path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return nil, 0, fmt.Errorf("the path %q is not a path of the synced directory", p)
		}
		if change.Kind == scan.Added {
			// A file that was added and is gone is nothing to commit, and is counted for the message. One that the commit has
			// is a removal when it is gone. A path behind a link out of the directory cannot be looked at, so its file is not
			// taken for gone: it is given, and not undone.
			if _, err := lstat(p); errors.Is(err, fs.ErrNotExist) {
				if gone++; gone == 1 {
					// The list of the scan is not written to, and copied only when something is taken out of it.
					given = slices.Clone(changes[:i])
				}
				continue
			}
		}
		if gone > 0 {
			given = append(given, change)
		}
	}
	return given, gone, nil
}

// write stages the paths, takes out of the index what is not what was judged settled, commits the rest, and returns
// what it made.
func (c *Committer) write(ctx context.Context, settled []scan.Change, held map[string]content, looked looked) (Result, error) {
	if _, err := c.git.Run(ctx, "reset", "--quiet"); err != nil {
		return Result{}, err
	}
	given, dropped, err := c.add(ctx, settled, held)
	if err != nil {
		return Result{}, err
	}
	against, err := c.parent(ctx)
	if err != nil {
		return Result{}, err
	}
	taken, blocked, err := c.keepOnly(ctx, against, given)
	if err != nil {
		return Result{}, err
	}
	// What is staged now is what was given, and each of it is held against what the file held when it settled.
	files, last, unsettled, forDatabase, lost, err := c.check(ctx, against, held)
	if err != nil {
		return Result{}, err
	}
	taken = append(taken, lost...)
	unsettled = append(dropped, unsettled...)
	if files == 0 {
		return Result{Outcome: NothingToCommit, Left: taken, Blocked: blocked, Unsettled: unsettled, LeftForDatabase: forDatabase}, nil
	}
	message, err := commitmsg.Render(c.o.MessageTemplate, commitmsg.DataOf(files, last))
	if err != nil {
		return Result{}, err
	}
	// A file that was not scanned is named when it is in the commit.
	notScanned := slices.DeleteFunc(slices.Clone(looked.notScanned), func(p string) bool {
		return slices.Contains(taken, p) || slices.Contains(unsettled, p) || slices.Contains(forDatabase, p)
	})
	message = commitmsg.WithNotes(message, c.notes(looked.secrets, looked.large, notScanned))
	if _, err := c.git.Run(ctx, "commit", "--quiet", "--cleanup=verbatim", "--message="+message); err != nil {
		return Result{}, err
	}
	// The commit is in the branch, and what Git does after it, reading its id, cannot take it out: it is counted before that.
	warning := breaker.Tell(ctx, c.o.Gate)
	head, err := c.git.Run(ctx, "rev-parse", "--verify", "HEAD")
	if err != nil {
		// The commit is in the branch, and the step is a failure for what could not be read, as it always was. What could not be
		// counted is in what it says, and not lost.
		if warning != "" {
			err = fmt.Errorf("%w; %s", err, warning)
		}
		return Result{}, err
	}
	return Result{Outcome: Committed, Commit: strings.TrimSpace(string(head.Stdout)), Files: files, Left: taken, Blocked: blocked, Unsettled: unsettled,
		LeftForDatabase: forDatabase, NotScanned: notScanned, Warning: warning}, nil
}

// keepOnly takes out of the index every staged path that is not one of the changes, except the removal of a file that a file of
// the changes takes the name of a directory of: a tree cannot hold the file dir and the file dir/x, so that removal is a part of
// the commit of the file, and it discloses no content. A given file that would force the removal of a file that is not synced is
// taken out itself, because the push refuses a commit that changes such a path (docs/adr/0053). It returns the given paths that
// are not staged: the ones that the taking out took with it, and the ones that Git passed over. The ones that were blocked are
// among them.
func (c *Committer) keepOnly(ctx context.Context, against string, changes []scan.Change) (
	missing []string, blocked []Blocked, err error) {
	given := make(map[string]bool, len(changes))
	for _, change := range changes {
		given[change.Path] = true
	}
	staged, err := c.staged(ctx, against)
	if err != nil {
		return nil, nil, err
	}
	missing = c.passedOver(changes, staged)
	blocked = c.blocked(staged, given)
	wanted := maps.Clone(given)
	for _, b := range blocked {
		delete(wanted, b.Path)
	}
	others := strays(staged, wanted)
	if len(others) == 0 {
		return missing, nil, nil
	}
	for i, p := range others {
		others[i] = literal + p
	}
	if err := c.withList(ctx, others, "reset", "--quiet"); err != nil {
		return nil, nil, err
	}
	// A path that was taken out can have taken a given one with it, as a file below a directory does a file of the name
	// of the directory, so what is left is listed again.
	after, err := c.staged(ctx, against)
	return append(missing, left(staged, after, given)...), blocked, err
}

// passedOver are the files that are there, new or of another type than the commit has, and that Git did not stage: it takes no file of
// such a name, as of a link called .gitmodules, and git update-index says so only on its standard error. The names that it refuses for
// every file are left out by the filter (paths.GitPath). Any other file that is not staged was changed back.
func (c *Committer) passedOver(changes []scan.Change, staged []stagedPath) []string {
	there := make(map[string]bool, len(staged))
	for _, s := range staged {
		there[s.path] = true
	}
	var passed []string
	for _, change := range changes {
		if change.Kind != scan.Added && change.Kind != scan.TypeChanged || there[change.Path] {
			continue
		}
		if now, err := scan.Observe(c.o.Layout.WorkTree, change.Path); err == nil && holdsContent(now) {
			passed = append(passed, change.Path)
		}
	}
	return passed
}

// blocked are the given files that take the name of a directory in which a staged removal is of a file that is not
// synced, and that was therefore not given.
func (c *Committer) blocked(staged []stagedPath, given map[string]bool) []Blocked {
	files := map[string]bool{}
	for _, s := range staged {
		if given[s.path] && s.status != removed {
			files[s.path] = true
		}
	}
	var found []Blocked
	named := map[string]bool{}
	for _, s := range staged {
		if s.status != removed || given[s.path] || c.o.Filter.Reason(s.path) == paths.Synced {
			continue
		}
		if dir, under := above(s.path, files); under && !named[dir] {
			named[dir] = true
			found = append(found, Blocked{Path: dir, By: s.path})
		}
	}
	return found
}

// stagedPath is a path that the index differs from the commit by, with the status of the difference.
type stagedPath struct{ status, path string }

// strays are the staged paths that are not to be committed: the ones that were not given, but the removals that a given
// file forces, by taking the name of a directory that they were in.
func strays(staged []stagedPath, given map[string]bool) []string {
	files := map[string]bool{}
	for _, s := range staged {
		if given[s.path] && s.status != removed {
			files[s.path] = true
		}
	}
	var others []string
	for _, s := range staged {
		if _, forced := above(s.path, files); given[s.path] || s.status == removed && forced {
			continue
		}
		others = append(others, s.path)
	}
	return others
}

// above returns the one of the names that the path is below, as a directory, and whether there is one.
func above(p string, names map[string]bool) (string, bool) {
	for i, c := range []byte(p) {
		if c == '/' && names[p[:i]] {
			return p[:i], true
		}
	}
	return "", false
}

// left are the paths that were given and staged before, and are not staged after.
func left(before, after []stagedPath, given map[string]bool) []string {
	now := make(map[string]bool, len(after))
	for _, s := range after {
		now[s.path] = true
	}
	var gone []string
	for _, s := range before {
		if given[s.path] && !now[s.path] {
			gone = append(gone, s.path)
		}
	}
	return gone
}

// staged is what the index differs from the commit by.
func (c *Committer) staged(ctx context.Context, against string) ([]stagedPath, error) {
	out, err := c.git.Run(ctx, "diff-index", "--cached", "--name-status", "-z", "--no-renames", against)
	if err != nil {
		return nil, err
	}
	// A status, a NUL, the path and a NUL.
	fields := strings.Split(strings.TrimSuffix(string(out.Stdout), "\x00"), "\x00")
	var staged []stagedPath
	for i := 0; i+1 < len(fields); i += 2 {
		staged = append(staged, stagedPath{status: fields[i], path: fields[i+1]})
	}
	return staged, nil
}

// stage stages the files of the names, a removal and a file that takes the name of a directory among them. Git reads every
// file, so it is given the time that the bytes take. git add takes patterns, and compares each with every file: with 10,000
// files of a directory of 40,000 it held 68 MiB, of the 128 of the sync container, and this holds 4 (docs/adr/0104).
func (c *Committer) stage(ctx context.Context, timeout time.Duration, names []string) error {
	_, err := c.git.RunInput(ctx, timeout, strings.NewReader(strings.Join(names, "\x00")+"\x00"),
		"update-index", "--add", "--remove", "--replace", "-z", "--stdin")
	return err
}

// withList runs a command of Git on the pathspecs, which it gets in a file of the state directory that is removed when
// Git has read it.
func (c *Committer) withList(ctx context.Context, list []string, command ...string) error {
	file := filepath.Join(c.o.Layout.StateDir, listFile)
	// A file that a run that was killed left is not read: it is replaced.
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the file of paths cannot be replaced: %w", err)
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("the file of paths cannot be made: %w", err)
	}
	defer func() { _ = os.Remove(file) }()
	if _, err := f.WriteString(strings.Join(list, "\x00") + "\x00"); err != nil {
		_ = f.Close()
		return fmt.Errorf("the file of paths cannot be written: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("the file of paths cannot be written: %w", err)
	}
	_, err = c.git.Run(ctx, slices.Concat(command, []string{"--pathspec-from-file=" + file, "--pathspec-file-nul"})...)
	return err
}

// parent is what the index is compared with: HEAD, or the empty tree when the branch has no commit yet.
// head is the commit at HEAD, or empty when there is none yet.
func (c *Committer) head(ctx context.Context) (string, error) {
	out, err := c.git.Run(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err == nil {
		return strings.TrimSpace(string(out.Stdout)), nil
	}
	if gitErr, ok := errors.AsType[*git.Error](err); ok && gitErr.ExitCode == 1 {
		return "", nil
	}
	return "", err
}

// parent is what a commit is made against: HEAD, or the empty tree when there is none yet.
func (c *Committer) parent(ctx context.Context) (string, error) {
	_, err := c.git.Run(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err == nil {
		return "HEAD", nil
	}
	if gitErr, ok := errors.AsType[*git.Error](err); ok && gitErr.ExitCode == 1 {
		return emptyTree, nil
	}
	return "", err
}

// undo puts the index back as HEAD after a commit that failed, so that what it staged does not block a pull. It
// checks the writer lock again, and does nothing without it, and it is not given up with a stop that came in the
// middle: a short time is all it needs. A failure of it is not told, because the next commit begins with the same
// reset.
func (c *Committer) undo(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
	defer cancel()
	if c.o.Fence != nil && c.o.Fence(ctx) != nil {
		return
	}
	_, _ = c.git.Run(ctx, "reset", "--quiet")
}

// fail is the error of a commit. A Git directory that holds more than the agent put there has the reason of the
// checkout and the pull.
func (c *Committer) fail(err error, format string, args ...any) *Error {
	if refusal, ok := checkout.Refusal(err); ok {
		return &Error{Reason: refusal.Reason, Message: refusal.Message, Err: refusal.Err}
	}
	// What to do about a Git that was killed for memory, which says nothing for any other error.
	reason, hint := ReasonCommitFailed, checkout.MemoryHint(err)
	switch {
	case git.SigningKeyUnusable(err):
		reason, hint = ReasonSigningFailed, checkout.SigningHintOf(err)
	case diskspace.Exhausted(err):
		reason = ReasonInsufficientSpace
	}
	return &Error{Reason: reason, Message: fmt.Sprintf(format, args...) + hint, Err: err}
}
