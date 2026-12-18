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
	"fmt"
	"strings"
)

// Error is why a token could not be made: a sentence that says what is wrong and what to do about it, and whether it is
// the credentials of the App that GitHub refuses, which is an AuthenticationFailed of the sync, or something that is
// not theirs, such as a host that does not answer or a rate limit, which is asked again. It holds nothing of the key and nothing of
// the token.
type Error struct {
	// Step is what was being done: "key", "file", "request" or "answer".
	Step string
	// Status is the HTTP status of the answer, or zero when there was none.
	Status int
	// Message is the sentence.
	Message string
	// Auth is set when the credentials of the App are refused.
	Auth bool
	// Err is what the sentence is about, for errors.Is and errors.As.
	Err error
}

func (e *Error) Error() string { return e.Message }

// Unwrap gives the cause, if there is one.
func (e *Error) Unwrap() error { return e.Err }

// AuthFailed says that the credentials of the App are refused. The Runner reads it to give the command the failure of
// authentication, without knowing this package.
func (e *Error) AuthFailed() bool { return e.Auth }

// whatGitHubSays is the message of an answer of GitHub, made safe to put in a sentence: printable ASCII only, and at most 200
// characters.
func whatGitHubSays(message string) string {
	var b strings.Builder
	for _, r := range message {
		if r >= 0x20 && r < 0x7f && b.Len() < 200 {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return fmt.Sprintf("; GitHub says: %q", b.String())
}
