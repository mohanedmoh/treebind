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

package githubapp

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Options says whose token a Source makes, for which repository, and where it puts it.
type Options struct {
	// AppID and InstallationID are the App and the installation of it on the account of the repository.
	AppID, InstallationID int64
	// KeyFile is the file of the private key of the App, read at every token that is made, so that a rotated key is used with no
	// restart.
	KeyFile string
	// URL is the address of the repository, which gives the API to ask, and the repository that the token is narrowed to.
	URL string
	// Write asks for the right to write to the repository, and not only to read it.
	Write bool
	// File is where the token is put, for the credential helper of Git to read at every question: a file in a directory that only
	// the agent can write in.
	File string
	// HTTP is the client that calls the API, with the proxy and the certificate authorities of the Treebind.
	HTTP *http.Client
	// UserAgent is what GitHub is told the agent is.
	UserAgent string
	// Now is the clock, time.Now when it is nil.
	Now func() time.Time
	// Renewal is how little time a token has to have left to be used, ten minutes when it is zero, and Gap how soon after a token
	// another is not made for Renew, a minute when it is zero.
	Renewal, Gap time.Duration
}

// Source keeps a token of the installation in a file, and makes another when the one that is there has too little time left.
// It keeps when the token ends and not the token.
type Source struct {
	o      Options
	client Client
	owner  string
	name   string

	mu sync.Mutex
	// ends is when the token that is in the file ends, zero while there is none, and madeAt when it was made.
	ends, madeAt time.Time
	// retryAt is the time before which a failed renewal is not tried again, while the token that is held still lasts.
	retryAt time.Time
}

// ErrNoRenewal is what Renew says of a token that was made a moment ago: the host refused another one, and another would be refused
// as well, so the command is not run again.
var ErrNoRenewal = errors.New("a token was made a moment ago")

const (
	defaultRenewal = 10 * time.Minute
	defaultGap     = time.Minute
	// retryAfterFailure is how long a failed renewal waits before it is tried again, when the token that is held still lasts.
	retryAfterFailure = 30 * time.Second
	// stillUsable is how little a token needs left to be given to a command.
	stillUsable = time.Minute
	// maxKey is the most that is read of the file of the key, which holds a key of a few kilobytes.
	maxKey = 64 << 10
)

// New makes a Source, and refuses what cannot work: it reads neither the key nor the host.
func New(o Options) (*Source, error) {
	if o.AppID <= 0 || o.InstallationID <= 0 {
		return nil, errors.New("githubapp: the appID and the installationID must be above zero")
	}
	if !filepath.IsAbs(o.KeyFile) || !filepath.IsAbs(o.File) {
		return nil, errors.New("githubapp: the file of the key and the file of the token must be absolute paths")
	}
	base, err := APIBase(o.URL)
	if err != nil {
		return nil, fmt.Errorf("githubapp: %w", err)
	}
	owner, name, err := Repository(o.URL)
	if err != nil {
		return nil, fmt.Errorf("githubapp: %w", err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Renewal <= 0 {
		o.Renewal = defaultRenewal
	}
	if o.Gap <= 0 {
		o.Gap = defaultGap
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{}
	}
	return &Source{o: o, owner: owner, name: name, client: Client{HTTP: o.HTTP, Base: base, UserAgent: o.UserAgent, Now: o.Now}}, nil
}

// Ensure makes sure that the file holds a token that lasts: it makes one when there is none, or when the one that is there has
// less than the renewal left. A renewal that fails while the token held still lasts is tried again after a short wait, and the
// token held is used meanwhile; a first token, or one that is over, that cannot be made is an error.
func (s *Source) Ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	if left := s.ends.Sub(now); !s.ends.IsZero() && left > s.o.Renewal {
		return nil
	}
	if !s.ends.IsZero() && s.ends.Sub(now) > stillUsable && now.Before(s.retryAt) {
		return nil
	}
	err := s.mint(ctx)
	if err != nil && !s.ends.IsZero() && s.ends.Sub(now) > stillUsable {
		s.retryAt = now.Add(retryAfterFailure)
		return nil
	}
	return err
}

// Renew makes another token after the host refused the one that is held, and says ErrNoRenewal when a token was made less than
// the gap ago, which a refusal of it cannot be the fault of.
func (s *Source) Renew(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.madeAt.IsZero() && s.o.Now().Sub(s.madeAt) < s.o.Gap {
		return ErrNoRenewal
	}
	return s.mint(ctx)
}

// mint makes a token and puts it in the file. The caller holds the lock. What was there stays when it fails.
func (s *Source) mint(ctx context.Context) error {
	key, err := s.readKey()
	if err != nil {
		return err
	}
	now := s.o.Now()
	jwt, err := Sign(key, s.o.AppID, now)
	if err != nil {
		return &Error{Step: "key", Auth: true, Message: "the App cannot sign with its private key", Err: err}
	}
	grant, err := s.client.InstallationToken(ctx, jwt, s.o.InstallationID, s.name, s.o.Write)
	if err != nil {
		return err
	}
	if err := s.put(grant.Token); err != nil {
		return err
	}
	s.ends, s.madeAt, s.retryAt = grant.ExpiresAt, now, time.Time{}
	return nil
}

// readKey reads and parses the file of the private key.
func (s *Source) readKey() (*rsa.PrivateKey, error) {
	failure := func(format string, args ...any) error {
		return &Error{Step: "key", Auth: true, Message: "the private key of the App in " + s.o.KeyFile + " " + fmt.Sprintf(format, args...)}
	}
	f, err := os.Open(s.o.KeyFile)
	if err != nil {
		return nil, failure("cannot be read: %v", pathless(err))
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, maxKey+1))
	if err != nil {
		return nil, failure("cannot be read: %v", pathless(err))
	}
	if len(content) > maxKey {
		return nil, failure("is larger than %d KiB, which a key is not", maxKey>>10)
	}
	key, err := ParseKey(content)
	if err != nil {
		return nil, failure("is no key that can be used: %v", err)
	}
	return key, nil
}

// pathless is what an error of the system says without the path that it names.
func pathless(err error) error {
	if pathError, ok := errors.AsType[*os.PathError](err); ok {
		return pathError.Err
	}
	return err
}

// put writes the token to the file by a rename in the same directory, so that a command that reads it sees the old token or the new
// and never half of one, and the mode is 0600.
func (s *Source) put(token string) error {
	temporary, err := os.CreateTemp(filepath.Dir(s.o.File), ".installation-token-")
	if err != nil {
		return &Error{Step: "file", Message: fmt.Sprintf("the token cannot be put in %s: %v", s.o.File, pathless(err)), Err: err}
	}
	name := temporary.Name()
	_, werr := temporary.WriteString(token)
	if cerr := temporary.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, s.o.File)
	}
	if werr != nil {
		_ = os.Remove(name)
		return &Error{Step: "file", Message: fmt.Sprintf("the token cannot be put in %s: %v", s.o.File, pathless(werr)), Err: werr}
	}
	return nil
}
