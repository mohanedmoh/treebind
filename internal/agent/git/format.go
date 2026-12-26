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
	"crypto/sha1" //nolint:gosec // the id of a Git object is a SHA-1 of it, and this is not used for security
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"regexp"
	"strings"
)

// Format is how a repository names its objects, as Git writes it. A repository has one for good, and a checkout has to have the one of
// the repository: Git translates neither into the other.
type Format string

// The formats that Git has. SHA1 is the one of a Git directory that says nothing of it.
const (
	SHA1   Format = "sha1"
	SHA256 Format = "sha256"
)

// FormatOf is the format that the id of an object has, which its length says.
func FormatOf(id string) Format {
	if len(id) == hex.EncodedLen(sha256.Size) {
		return SHA256
	}
	return SHA1
}

// New is what the ids are made with.
func (f Format) New() hash.Hash {
	if f == SHA256 {
		return sha256.New()
	}
	return sha1.New() //nolint:gosec // see above
}

// EmptyTree is the id of the tree that has no entry. Git knows it without the object being stored, so it works in any repository of the
// format.
func (f Format) EmptyTree() string {
	if f == SHA256 {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

// Format is the one of the Git directory, from its config.
func (r *Runner) Format() (Format, error) { return verifyGitDir(r.gitDir, r.workTree) }

// FormatOfEmpty is the format of the repository at the URL when that has no commit whose id says it. Git tells it only where it refuses
// a fetch into a Git directory of the other one, which this Runner's has to be, with SHA1: so a commit is fetched that no repository
// has. A repository that answers and does not say, over a connection without version 2 of the protocol for one, is taken for SHA1.
func (r *Runner) FormatOfEmpty(ctx context.Context, url string) (Format, error) {
	quiet := *r
	quiet.asked = nil // the fetch always fails, which says nothing of the host
	nobodys := strings.Repeat("1", hex.EncodedLen(sha1.Size))
	_, err := quiet.Run(ctx, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", url, nobodys)
	e, ok := errors.AsType[*Error](err)
	switch {
	case err == nil:
		return SHA1, nil
	case !ok, e.ExitCode <= 0, e.Errno != 0, e.OOMKilled, e.Auth, noContact.MatchString(e.Stderr):
		return "", err
	case strings.Contains(e.Stderr, "mismatched algorithms: client sha1; server sha256"):
		return SHA256, nil
	}
	return SHA1, nil
}

// noContact is what Git says, over https and over ssh, of a host that gave no first answer. That answer has the format, so what Git
// says of a later one does not matter.
var noContact = regexp.MustCompile(`unable to access|Could not read from remote repository`)
