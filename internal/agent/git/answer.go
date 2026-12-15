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

import "errors"

// The subcommands that ask the repository, besides push.
const (
	subcommandFetch    = "fetch"
	subcommandLsRemote = "ls-remote"
)

// asksRepository are the subcommands that ask the repository over the network, whose end Options.Asked is told of.
var asksRepository = map[string]bool{subcommandLsRemote: true, subcommandFetch: true, subcommandPush: true}

// HostAnswer is what the end of a command that asks the repository says of whether the Git host answered it
// (docs/adr/0058).
type HostAnswer int

const (
	// HostSaidNothing means that the end says nothing of the host: the command was stopped because its caller gave
	// up, it could not start, the volume refused a write, which is the volume's and not the host's, or the kernel killed it
	// for memory (KilledForMemory) before anything came back that says the host answered: a kill can come while Git waits
	// for a host that does not answer, as when the node runs short of memory, and it is no sign against the host either.
	HostSaidNothing HostAnswer = iota
	// HostAnswered means that the host answered: the command succeeded, wrote more than its limit, failed after the
	// repository's answer, as a push that it refused, or failed because the host did not let it in or because ssh did not
	// accept the key that the host offered, or Git the certificate. Each of those is a connection that was made.
	HostAnswered
	// HostUnexplained means that the command failed, by its exit status or at its timeout, for a cause that the agent
	// does not tell from the words of Git: the host may not have been reached, or it may have said no, as for a
	// repository that is not there or a 403. Git words a host that cannot be reached differently for ssh and for
	// https, and says nothing for packets that are dropped, so the words are not read for it: a probe of the host
	// tells the causes apart.
	HostUnexplained
)

// AnswerOf says what err, as a command that asks the repository returned it, says of the Git host. nil is a command
// that succeeded.
func AnswerOf(err error) HostAnswer {
	if err == nil {
		return HostAnswered
	}
	e, ok := errors.AsType[*Error](err)
	if !ok {
		return HostSaidNothing
	}
	switch {
	case errors.Is(e.Cause, ErrOutputLimit):
		return HostAnswered
	case errors.Is(e.Cause, ErrTimeout):
		return HostUnexplained
	case e.ExitCode == 0:
		// Stopped by its caller, not allowed, refused for the Git directory, or not started at all.
		return HostSaidNothing
	case e.Auth, e.Certificate, e.HostKey != nil, e.Replied:
		return HostAnswered
	case e.Errno != 0, e.OOMKilled:
		return HostSaidNothing
	}
	return HostUnexplained
}
