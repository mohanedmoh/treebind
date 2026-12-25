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

package paths

import (
	"fmt"
	"slices"
	"strings"

	"github.com/treebind/treebind/internal/agent/transient"
)

// Reason says whether a file is synced and, when it is not, which rule leaves it out
// (docs/adr/0022). The reasons are for the agent's log and its events; nothing reports
// them yet.
type Reason string

const (
	// Synced is a file that the agent syncs.
	Synced Reason = "Synced"
	// GitPath is a path with a segment that Git refuses to stage (gitName).
	GitPath Reason = "GitPath"
	// NestedRepository is a directory that is a repository of its own.
	NestedRepository Reason = "NestedRepository"
	// StateDirectory is a file of the agent's own at the top of the synced directory: one in its state directory, or the
	// file of its check of the volume (PreflightFilePrefix).
	StateDirectory Reason = "StateDirectory"
	// Transient is a temporary, swap or lock file of an editor (#35).
	Transient Reason = "Transient"
	// RepositoryControl is a file at the top of the synced directory that tells the Git host or a clone of the
	// repository what to run or to fetch: .gitmodules, and the directories of the hosts' workflows (controlName,
	// docs/adr/0053).
	RepositoryControl Reason = "RepositoryControl"
	// Secret is a file that holds a secret by what it is called (secretName).
	Secret Reason = "Secret"
	// NotIncluded is a file that no include pattern takes, when there are some.
	NotIncluded Reason = "NotIncluded"
	// Excluded is a file that an exclude pattern takes.
	Excluded Reason = "Excluded"

	// LiveDatabase is a SQLite database that is in use, and DatabaseSidecar is the journal, the write-ahead log or the
	// index of a SQLite database. Filter does not give them, because they are told by what the files hold and not by
	// their paths: the scan does (docs/adr/0052).
	LiveDatabase    Reason = "LiveDatabase"
	DatabaseSidecar Reason = "DatabaseSidecar"

	// CaseCollision is a new file whose name, or the name of a directory of it, differs from one of the branch only in case, on a
	// volume that folds case and holds both all the same. The scan gives it too (docs/adr/0104).
	CaseCollision Reason = "CaseCollision"
)

// PreflightFilePrefix starts the name of the hidden file that the writable check of the volume creates, writes to and
// removes at the root of the claim, which is the top of the synced directory when the whole claim is synced. The prefix is
// reserved for it (docs/adr/0009). A file of the check is there for a moment while an agent of the claim starts, and stays
// when that agent is killed before it removes it, so the filter leaves it out as it does the state directory: the scan of
// the agent that writes would otherwise commit it.
const PreflightFilePrefix = ".treebind-preflight-"

// Filter says which files of the synced directory are synced: the rules that hold
// whatever the spec says, then the include and exclude patterns of spec.paths. It does
// not change once it is made, so it is safe for concurrent use.
type Filter struct {
	include, exclude []*Pattern
	// stateDir is the name of the state directory in lower case, or "".
	stateDir string
}

// NewFilter returns the filter of the include and exclude patterns of a Treebind.
// stateDir is the name of the agent's state directory when it is at the top of the
// synced directory, which is what layout.Layout.NeverSynced says, and "" when it is not.
func NewFilter(include, exclude []string, stateDir string, options Options) (*Filter, error) {
	f := &Filter{stateDir: foldASCII(stateDir)}
	var err error
	if f.include, err = compileAll("include", include, options); err != nil {
		return nil, err
	}
	if f.exclude, err = compileAll("exclude", exclude, options); err != nil {
		return nil, err
	}
	return f, nil
}

func compileAll(list string, patterns []string, options Options) ([]*Pattern, error) {
	compiled := make([]*Pattern, 0, len(patterns))
	for i, pattern := range patterns {
		p, err := Compile(pattern, options)
		if err != nil {
			return nil, fmt.Errorf("paths: %s[%d] %q %w", list, i, pattern, err)
		}
		compiled = append(compiled, p)
	}
	return compiled, nil
}

// Reason returns Synced for a file that is synced, and otherwise the first rule that
// leaves it out: the ones that hold whatever the spec says, then the transient,
// repository control and secret files, then the include patterns when there are some, then the exclude
// patterns. So an exclude wins over an include, and neither can bring back a file that
// the rules before them leave out.
//
// The path is one that git status --porcelain=v2 -z --untracked-files=all lists, for a
// change of any kind and whether the file is tracked or not: relative to the synced
// directory, with slashes, and with a slash at the end for a directory. Status lists a
// directory only when it is a repository of its own, which Git would stage as a
// gitlink, a submodule by another name.
func (f *Filter) Reason(path string) Reason {
	if strings.HasSuffix(path, "/") {
		return NestedRepository
	}
	// When the whole claim is synced, the state directory is in the work tree, and status
	// lists the files of the Git directory in it. When it is not, stateDir is "", which no
	// name in a path is.
	segments := strings.Split(path, "/")
	switch {
	case slices.ContainsFunc(segments, gitName):
		return GitPath
	case foldASCII(segments[0]) == f.stateDir:
		return StateDirectory
	case f.preflightFile(segments):
		return StateDirectory
	case transient.IsTransient(path):
		return Transient
	case controlName(segments[0]):
		return RepositoryControl
	case slices.ContainsFunc(segments, secretName):
		return Secret
	case len(f.include) > 0 && !matchesAny(f.include, path):
		return NotIncluded
	case matchesAny(f.exclude, path):
		return Excluded
	}
	return Synced
}

// SkipsDir reports whether no file below a directory is ever synced, by the names in the path of the
// directory alone: a .git segment, the state directory, a name of repository control at the top, and a name
// that is a secret. The watcher does not
// watch such a directory. It says nothing of the patterns, which can take some of the files of a directory
// and not others, and the files that a directory has are for the scan, which is Reason's. The directory is
// relative to the synced directory, with slashes and none at the end.
func (f *Filter) SkipsDir(dir string) bool {
	segments := strings.Split(dir, "/")
	return slices.ContainsFunc(segments, gitName) ||
		f.stateDir != "" && foldASCII(segments[0]) == f.stateDir ||
		controlName(segments[0]) ||
		slices.ContainsFunc(segments, secretName)
}

// preflightFile reports whether the segments of a path are those of a file of the writable check of the volume: a name at the
// top of the synced directory that starts with PreflightFilePrefix, when the synced directory is the whole claim, at whose root
// the check writes. That is when stateDir is set. With a sub path the check writes beside the synced directory, and a file of
// that name in it is the application's. The case is not folded: the agent writes the name, and Git lists it as it is.
func (f *Filter) preflightFile(segments []string) bool {
	return f.stateDir != "" && len(segments) == 1 && strings.HasPrefix(segments[0], PreflightFilePrefix)
}

func matchesAny(patterns []*Pattern, path string) bool {
	return slices.ContainsFunc(patterns, func(p *Pattern) bool { return p.Match(path) })
}

// gitName reports whether a segment of a path is a name that Git refuses to stage: .git
// in any case, and what a Windows file system reads as .git, which Git refuses on Linux
// too (core.protectNTFS): .git or its short name git~1, with dots or spaces after it,
// and with anything after a ':'. A '\' is a slash to Windows, so each part of a name that
// has one is such a name for itself: project\.git\config, as a program that makes its paths
// for Windows calls a file. git update-index passes over a file of such a name without a word.
func gitName(segment string) bool {
	for part := range strings.SplitSeq(foldASCII(segment), `\`) {
		rest, ok := strings.CutPrefix(part, ".git")
		if !ok {
			if rest, ok = strings.CutPrefix(part, "git~1"); !ok {
				continue
			}
		}
		rest, _, _ = strings.Cut(rest, ":")
		if strings.Trim(rest, ". ") == "" {
			return true
		}
	}
	return false
}

// The names of files that hold a secret by what they are called, which the agent never
// syncs (R-1): the credential stores of Git, of netrc and of PostgreSQL, environment
// files, private ssh keys, private keys and key stores. They are left out at any depth
// and in any case, for a directory as for a file, as a pattern without a slash would
// be. A secret in a file with another name is for the scan before a push (#65).
var (
	secretNames = []string{
		".git-credentials", ".netrc", "_netrc", ".pgpass", ".env",
		"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_ecdsa_sk", "id_ed25519_sk",
	}
	secretSuffixes = []string{".key", ".p12", ".pfx", ".jks", ".keystore"}
	// envTemplates are the environment files that a repository shares on purpose.
	envTemplates = []string{".env.example", ".env.sample", ".env.template"}
)

// controlNames are the names at the top of a repository that make the Git host or a clone of it run or fetch something
// that the files of an application do not: .gitmodules, which a clone with --recurse-submodules fetches, and the
// directories of the workflows of GitHub, GitLab, Gitea and Forgejo, which the host runs with the secrets of the
// repository on a push. The agent never commits them and never pushes a commit that changes them (docs/adr/0053), so
// that what it pushes with its credentials stays the files of the application. Another CI system's files are for
// spec.paths.exclude.
var controlNames = []string{".gitmodules", ".github", ".gitlab", ".gitlab-ci.yml", ".gitea", ".forgejo"}

// gitmodulesShortName is the start of the short name that Windows can give .gitmodules when the regular one is taken, which
// Git refuses as .gitmodules too (is_ntfs_dotgitmodules): gi7eba~ and a digit from 1 to 9.
const gitmodulesShortName = "gi7eba~"

// controlName reports whether the first segment of a path is one of controlNames, in any case, for a directory as for a
// file. It is only the top: a host and a clone read these names nowhere else. A name that a Windows file system reads as one
// of them is one of them, as gitName says for .git: with dots or spaces after it, with anything after a ':' or a '\', or as
// its short name, the first six letters after the dot, a '~' and a digit from 1 to 4, with the extension of the name if it
// has one (gitmod~1, github~1, gitlab~1.yml).
func controlName(segment string) bool {
	name := foldASCII(segment)
	if i := strings.IndexAny(name, `:\`); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimRight(name, ". ")
	if slices.Contains(controlNames, name) {
		return true
	}
	if digit, ok := strings.CutPrefix(name, gitmodulesShortName); ok {
		return len(digit) == 1 && digit[0] >= '1' && digit[0] <= '9'
	}
	return slices.ContainsFunc(controlNames, func(control string) bool { return shortNameOf(name, control) })
}

// shortNameOf reports whether a name, folded and without the dots and spaces at its end, is a short name of the control name:
// the first six characters of what follows its dot and comes before its extension, a '~', a digit from 1 to 4, and the
// extension, cut to three characters, when it has one.
func shortNameOf(name, control string) bool {
	base, extension, hasExtension := strings.Cut(strings.TrimPrefix(control, "."), ".")
	base = base[:min(len(base), 6)]
	rest, ok := strings.CutPrefix(name, base+"~")
	if !ok || rest == "" || rest[0] < '1' || rest[0] > '4' {
		return false
	}
	rest = rest[1:]
	if hasExtension {
		return rest == "."+extension[:min(len(extension), 3)]
	}
	return rest == ""
}

// envPrefix starts the name of an environment file for one setting, such as .env.local.
const envPrefix = ".env."

func secretName(segment string) bool {
	name := foldASCII(segment)
	if strings.HasPrefix(name, envPrefix) {
		return !slices.Contains(envTemplates, name)
	}
	return slices.Contains(secretNames, name) ||
		slices.ContainsFunc(secretSuffixes, func(suffix string) bool { return strings.HasSuffix(name, suffix) })
}

// foldASCII returns s with the ASCII letters in lower case, byte by byte, as Git folds
// case.
func foldASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = lower(c)
	}
	return string(b)
}
