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
	"strings"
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
	// PullRequests asks for the right to make pull requests as well, which needs Write (docs/adr/0082).
	PullRequests bool
	// File is where the token is put, for the credential helper of Git to read at every question: a file in a directory that only
	// the agent can write in.
	File string
	// NewHTTP makes the client that calls the API, with the proxy and the certificate authorities of the Treebind. It is asked for at
	// each token, so that a bundle of authorities that was changed is used with no restart.
	NewHTTP func() (*http.Client, error)
	// UserAgent is what GitHub is told the agent is.
	UserAgent string
	// APIBase is the address of the API when it is not the one that the host of the repository gives, which only the tests of the
	// agent set: no field of a Treebind does, so that the JWT of the App goes only to the host of its repository. It is https://.
	APIBase string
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
	// name is the repository that the token is narrowed to. Its owner is checked and not used: the installation is of the account
	// that GitHub says, and a repository of another account is one that it does not have.
	name string

	mu sync.Mutex
	// ends is when the token that is in the file ends, zero while there is none, and madeAt when it was made.
	ends, madeAt time.Time
	// retryAt is the time before which no call is made after one that failed, and lastErr is why that one failed.
	retryAt time.Time
	lastErr error
}

const (
	defaultRenewal = 10 * time.Minute
	defaultGap     = time.Minute
	// retryAfterFailure is how long a call for a token waits before it is tried again after one that failed.
	retryAfterFailure = 30 * time.Second
	// stillUsable is how little a token needs left to be given to a command.
	stillUsable = time.Minute
	// maxKey is the most that is read of the file of the key, which holds a key of a few kilobytes.
	maxKey = 64 << 10
	// maxToken is the most that is read of the file of the token, which holds one of a few hundred bytes.
	maxToken = 4 << 10
)

// New makes a Source, and refuses what cannot work: it reads neither the key nor the host.
func New(o Options) (*Source, error) {
	if o.AppID <= 0 || o.InstallationID <= 0 {
		return nil, errors.New("githubapp: the appID and the installationID must be above zero")
	}
	if !filepath.IsAbs(o.KeyFile) || !filepath.IsAbs(o.File) {
		return nil, errors.New("githubapp: the file of the key and the file of the token must be absolute paths")
	}
	if o.PullRequests && !o.Write {
		return nil, errors.New("githubapp: pull requests need the right to write")
	}
	if o.NewHTTP == nil {
		// The default client would take the proxy of the pod's environment, which the Treebind says (docs/adr/0072).
		return nil, errors.New("githubapp: there is no way to make a client to call the API with")
	}
	base, err := APIBase(o.URL)
	if err != nil {
		return nil, fmt.Errorf("githubapp: %w", err)
	}
	if o.APIBase != "" {
		if !strings.HasPrefix(o.APIBase, "https://") {
			return nil, errors.New("githubapp: the API must be at an https:// address")
		}
		base = strings.TrimRight(o.APIBase, "/")
	}
	_, name, err := Repository(o.URL)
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
	return &Source{o: o, name: name, client: Client{Base: base, UserAgent: o.UserAgent, Now: o.Now, PullRequests: o.PullRequests}}, nil
}

// Ensure makes sure that the file holds a token that lasts: it makes one when there is none, or when the one that is there has
// less than the renewal left. A call that fails is not made again for half a minute, and the error is the same meanwhile; the
// token that is held is used while it has more than a minute left, and when it has not, or there is none, the error is the
// answer.
func (s *Source) Ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	left := s.ends.Sub(now)
	held := !s.ends.IsZero()
	if held && left > s.o.Renewal {
		return nil
	}
	if now.Before(s.retryAt) {
		if held && left > stillUsable {
			return nil
		}
		return s.lastErr
	}
	if err := s.mint(ctx); err != nil {
		// The wait counts from the end of the call, which can take all its time.
		after := s.o.Now()
		s.retryAt, s.lastErr = after.Add(retryAfterFailure), err
		if held && s.ends.Sub(after) > stillUsable {
			return nil
		}
		return err
	}
	return nil
}

// Token is Ensure, and the token that the file holds, for the calls to the API that are not Git's: the pull requests of a Treebind
// that makes them. It is what the credential helper reads too, so it is no more than what Git is given. The error is the one of
// Ensure.
func (s *Source) Token(ctx context.Context) (string, error) {
	if err := s.Ensure(ctx); err != nil {
		return "", err
	}
	f, err := os.Open(s.o.File)
	if err != nil {
		return "", &Error{Step: stepFile, Message: fmt.Sprintf("the token cannot be read from %s: %v", s.o.File, pathless(err))}
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, maxToken+1))
	if err != nil || len(content) > maxToken || len(content) == 0 {
		return "", &Error{Step: stepFile, Message: fmt.Sprintf("the file %s does not hold a token", s.o.File)}
	}
	return string(content), nil
}

// Renew makes another token after the host refused the one that is held. It says whether it did, which it does not when a token
// was made less than the gap ago, which a refusal of it cannot be the fault of, and why when it could not: the token that the
// host refused is then dropped, and Ensure says the same until the wait is over.
func (s *Source) Renew(ctx context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	if !s.madeAt.IsZero() && now.Sub(s.madeAt) < s.o.Gap {
		return false, nil
	}
	if now.Before(s.retryAt) {
		return true, s.lastErr
	}
	if err := s.mint(ctx); err != nil {
		s.ends = time.Time{}
		s.retryAt, s.lastErr = s.o.Now().Add(retryAfterFailure), err
		return true, err
	}
	return true, nil
}

// mint makes a token and puts it in the file. The caller holds the lock. What was there stays when it fails. The file is made
// before the host is asked, so that a token that cannot be kept is not asked for.
func (s *Source) mint(ctx context.Context) error {
	key, err := s.readKey()
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.o.File), ".installation-token-")
	if err != nil {
		return s.cannotPut(err)
	}
	name := temporary.Name()
	kept := false
	defer func() {
		if !kept {
			_ = temporary.Close()
			_ = os.Remove(name)
		}
	}()
	jwt, err := Sign(key, s.o.AppID, s.o.Now())
	if err != nil {
		return &Error{Step: "key", Auth: true, Message: "the App cannot sign with its private key", Err: err}
	}
	client := s.client
	if client.HTTP, err = s.o.NewHTTP(); err != nil {
		return &Error{Step: stepRequest, Message: fmt.Sprintf("the call to GitHub cannot be made: %v", err), Err: err}
	}
	defer client.HTTP.CloseIdleConnections()
	grant, err := client.InstallationToken(ctx, jwt, s.o.InstallationID, s.name, s.o.Write)
	if err != nil {
		return err
	}
	_, err = temporary.WriteString(grant.Token)
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, s.o.File)
	}
	if err != nil {
		return s.cannotPut(err)
	}
	kept = true
	s.ends, s.madeAt, s.retryAt, s.lastErr = grant.ExpiresAt, s.o.Now(), time.Time{}, nil
	return nil
}

// cannotPut is the error of a token that cannot be put in the file. It does not wrap the error of the system, which a caller would
// take for the sync volume that refuses a write.
func (s *Source) cannotPut(err error) error {
	return &Error{Step: stepFile, Message: fmt.Sprintf("the token cannot be put in %s: %v", s.o.File, pathless(err))}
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
