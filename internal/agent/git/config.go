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
	"cmp"
	"runtime"
	"strconv"
	"strings"
)

// nullDevice is where Git reads nothing from, and what a file that must not be
// read is pointed at.
const nullDevice = "/dev/null"

// falseValue is the value of the settings that switch something off.
const falseValue = "false"

// bigFileThreshold is the size above which Git streams a blob, in a fetch (index-pack, and unpack-objects from Git 2.39),
// in add and in push, instead of holding it whole in memory (#256). With Git's default of 512 MiB a fetch of a new
// 200 MB file held all of it, and the sync container is killed at its memory limit of 128 MiB. Below the threshold
// Git still holds a blob whole, and a push that looks for a delta holds two of them and an index, so it stays well
// below what the container has beside the agent. A blob above it is stored without a delta and counts as binary,
// which changes nothing for the agent: it never shows a diff of the content.
const bigFileThreshold = "16m"

// setting is one configuration value that the Runner passes on the command line
// of every Git command. A value given with -c is read after every configuration
// file, so it beats whatever the repository's own config says, including what
// that config includes.
type setting struct {
	key, value string
	// why says what a repository config could otherwise do. The Git releases
	// that the keys need are in docs/adr/0013.
	why string
}

// fixedSettings are the same for every Runner. safe.directory depends on the work
// tree and is added in New. A key that Git does not know is ignored, so a setting
// never breaks an older Git; it only stops protecting.
//
// Only keys that can be overridden by name are here. What cannot be, because the
// name is chosen by the repository (filter.<name>, diff.<name>, merge.<name>),
// is switched off at its root: the attributes that select a driver are read from
// an empty tree (GIT_ATTR_SOURCE), and the subcommands that show a diff or run a
// merge tool are not in the allowlist.
var fixedSettings = []setting{
	{"core.hooksPath", nullDevice, "hooks would run with the agent's credentials"},
	{"core.fsmonitor", "", "names a program that status and add run, or starts a daemon"},
	{"core.askPass", "", "names a program that Git runs to ask for a password"},
	{"credential.helper", "", "names programs that receive the credentials; an empty value resets every helper " +
		"set before it, scoped to a URL or not"},
	{"core.symlinks", "true", "a link is a link on every volume, and a repository config cannot turn that off"},
	{"core.autocrlf", falseValue, "a staged blob has to be the bytes of the file (#94)"},
	{"core.attributesFile", nullDevice, "would read attributes, and so filters, from a file of its choosing"},
	{"core.excludesFile", nullDevice, "would read ignore patterns from a file of its choosing"},
	{"protocol.allow", "never", "no transport that is not named below"},
	{"protocol.ssh.allow", "always", "the one transport that carries a key"},
	{"protocol.https.allow", "always", "the transport for a token or a public repository"},
	{"http.sslVerify", "true", "the certificate of a Git host is always verified"},
	{"http.proxy", "", "an empty value sends nothing through a proxy that the config names"},
	{"http.extraHeader", "", "an empty value resets the headers that the config adds to every request"},
	{"http.followRedirects", "initial", "a redirect is followed only for the first request, as Git does by default, and " +
		"a config cannot make Git follow one in the middle of a fetch or a push; the token is only given to the host of " +
		"the repository whatever the redirect (docs/adr/0049)"},
	{"http.lowSpeedLimit", "1", "with http.lowSpeedTime, ends a request that no byte comes or goes for"},
	{"http.lowSpeedTime", httpSilence, "Git's default is no bound, so a host that takes a request and does not answer it held a fetch or a " +
		"push for the 30 minutes that they have (docs/adr/0013)"},
	{"submodule.recurse", falseValue, "commands do not enter submodules"},
	{"fetch.recurseSubmodules", falseValue, "a fetch does not fetch submodules"},
	{"diff.ignoreSubmodules", "all", "status does not run Git inside a submodule"},
	{"commit.gpgSign", falseValue, "would run the signing program on every commit and merge"},
	{"tag.gpgSign", falseValue, "would run the signing program on every tag"},
	{"push.gpgSign", falseValue, "would run the signing program on every push"},
	{"merge.verifySignatures", falseValue, "would run the verifying program on every commit that a merge brings in"},
	{"gpg.format", "openpgp", "selects which of the programs below runs, so that one that is not nulled is not reached"},
	{"gpg.program", nullDevice, "names the program that signs and verifies"},
	{"gpg.openpgp.program", nullDevice, "names the program that signs and verifies with OpenPGP, before gpg.program"},
	{"gpg.ssh.program", nullDevice, "names the program that signs and verifies with an ssh key"},
	{"gpg.x509.program", nullDevice, "names the program that signs and verifies with a certificate"},
	{"gpg.ssh.defaultKeyCommand", "", "names a program that finds the key to sign with"},
	{"gc.auto", "0", "a commit, merge or fetch would start a gc that detaches from the call and from its process group"},
	{"maintenance.auto", falseValue, "a commit, merge or fetch would start maintenance tasks that the config selects"},
	{"core.bigFileThreshold", bigFileThreshold, "a larger value, Git's default among them, holds a large file whole in " +
		"memory, beyond the memory limit of the sync container"},
	{"pack.deltaCacheSize", deltaCacheSize, "the deltas that pack-objects keeps until it writes them, in a repack and a push: " +
		"Git's default of 256 MiB is twice the memory limit of the sync container (docs/adr/0043)"},
	{"core.deltaBaseCacheLimit", deltaCacheSize, "the bases of deltas that Git keeps while it reads a pack, in a repack, a " +
		"fetch and the commands that read objects: Git's default of 96 MiB is most of the memory of the sync container"},
	{"pack.windowMemory", windowMemory, "the memory of the delta search of each thread of pack-objects, in a push and a repack: " +
		"Git's default is no bound, for a window of up to ten blobs of up to core.bigFileThreshold each"},
}

// httpSilence is for how many seconds an https request may go without a byte in either direction, the time that curl gives the connection
// and its handshake as well. A Git host that works says so every few seconds, also while it packs or checks (uploadpack.keepAlive and
// receive.keepAlive), but a proxy before it can hold that back until the answer is whole. So the time is longer than the 75 seconds of ssh.
const httpSilence = "300"

// deltaCacheSize bounds the two caches of deltas, so that they take a small part of the 128 MiB of the sync container
// (docs/adr/0043). A smaller cache makes Git compute again what it would have kept, which is slower and not wrong.
const deltaCacheSize = "16m"

// windowMemory bounds the window of the delta search of pack-objects, as the repack of the Git directory has bounded it from
// the start (docs/adr/0043): what a push packs is searched within it too. A smaller window finds fewer deltas, which makes a
// pack larger and is not wrong.
const windowMemory = "32m"

// The threads of index-pack, which resolves the deltas of what a fetch brings, and of pack-objects, in a push, are set with
// pack.threads, because Git would start one for each processor of the node, and index-pack half of them up to 20: each thread
// has a cache of delta bases (core.deltaBaseCacheLimit) or a window of the delta search (pack.windowMemory) of its own, and
// holds the base and the result of the delta it resolves, so the memory of a first fetch grew with the node and not with
// the sync container (#50). A container gets one thread, and one more for each threadMemory of its memory limit above
// baseMemory, so that one that is given the memory for a large repository resolves it faster too, within the 30 minutes
// that a fetch has.
const (
	// baseMemory is the memory limit that the operator gives the sync container unless the Treebind sets another.
	baseMemory = 128 << 20
	// threadMemory is the memory that a thread beyond the first is given for. Measured on Git 2.56.1 with eight files of
	// 24 MiB that the host sent as deltas, a fetch held at most 73 MiB with one thread, 146 with two, 212 with three and 263
	// with four, up to 73 MiB more for each: a cache of 16 MiB, and the base and the result of a delta. A step of 256 MiB
	// holds such a thread for files of up to about 100 MiB, and leaves what else a larger limit gives to what grows with the
	// repository.
	threadMemory = 256 << 20
	// maxThreads is the most threads that index-pack takes by itself: its source says that more do not help.
	maxThreads = 20
)

// packThreads is the pack.threads of a container with the memory limit, in bytes, whose processes may use so many
// processors. A limit that is zero, which is one that is not known or none, gives one thread.
func packThreads(limit int64, processors int) int {
	threads := 1 + max(0, limit-baseMemory)/threadMemory
	return max(1, min(int(threads), processors, maxThreads))
}

// allowedProtocols are the transports Git may use. GIT_ALLOW_PROTOCOL replaces
// every protocol.<name>.allow in the configuration, so a repository config that
// sets protocol.file.allow=always still cannot reach a file, git or ext URL.
const allowedProtocols = "ssh:https"

// configArgs returns the -c options of every command.
func (r *Runner) configArgs() []string {
	args := make([]string, 0, 2*(len(fixedSettings)+3))
	for _, s := range fixedSettings {
		args = append(args, "-c", s.key+"="+s.value)
	}
	if r.ignoreMode {
		// It beats what init found out about the volume and wrote in the config, which the volume may no longer be. It is only
		// ever forced to false: forcing it to true would read the modes of a volume that has none.
		args = append(args, "-c", "core.filemode=false")
	}
	if r.ignoreCase {
		// The config says what the volume of the Git directory did at init, which can be another than the one of the work tree
		// is now. Without it, a name that the volume gives back in another case would be a new file beside the tracked one, and a
		// commit would hold both.
		args = append(args, "-c", "core.ignorecase=true")
	}
	if r.oneThread {
		args = append(args, "-c", "core.preloadIndex=false")
	}
	if r.proxy != "" {
		// After the empty http.proxy of the fixed settings, which it beats: the only proxy that a command goes
		// through is the one of the Treebind.
		args = append(args, "-c", "http.proxy="+r.proxy)
	}
	if r.origin != "" {
		// After the empty credential.helper of the fixed settings, which drops every helper that a config names, so
		// that this is the only one. Git runs it through the shell with the operation after it: the path of the
		// helper has only the characters of safePath, and nothing else is in the command.
		args = append(args, "-c", "credential.helper="+r.token.Helper+" "+CredentialCommand)
	}
	// The processors that the container may use are those that the Go runtime takes: the ones of the node that the agent may
	// run on, and no more than a CPU limit of the container allows, rounded up to at least two.
	args = append(args, "-c", "pack.threads="+strconv.Itoa(packThreads(r.cgroup.memoryLimit(), runtime.GOMAXPROCS(0))))
	// Git skips its ownership check when GIT_DIR is set, which the Runner always
	// does, so this value is only reached by a command that finds its repository
	// by walking up from the current directory. It names the work tree and never
	// "*", so it does not extend to another directory.
	return append(args, "-c", "safe.directory="+r.workTree)
}

// attributesFrom has Git read the attributes from an empty tree, which applies none. The ones of the work tree select filters, diff drivers
// and end-of-line conversion. A command that reads them stops where the tree is not named as the repository names its objects.
func attributesFrom(format Format) string { return "GIT_ATTR_SOURCE=" + format.EmptyTree() }

// environment builds the environment of every command from nothing. Nothing is
// inherited: a GIT_* variable, a proxy, a locale, a home directory or an
// askpass program of the agent's own environment never reaches Git.
func (r *Runner) environment() []string {
	env := []string{
		// Where Git looks for programs it starts itself. The exec path of Git is
		// added in front by Git.
		"PATH=" + r.path,
		// Git and ssh read nothing from the home directory that is named here.
		"HOME=/nonexistent",
		// Plain, parsable messages whatever the container's locale is.
		"LC_ALL=C",
		"GIT_DIR=" + r.gitDir,
		"GIT_WORK_TREE=" + r.workTree,
		// An explicit global and system file replace the lookups in HOME and
		// /etc, whatever the configuration of the image holds.
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		// A prompt would wait for a person who is not there.
		"GIT_TERMINAL_PROMPT=0",
		// Neither of these is ever started: the output is a pipe, and every
		// message the agent writes has its text given.
		"GIT_EDITOR=:",
		"GIT_PAGER=cat",
		// Beats core.sshCommand, which a repository config could set.
		"GIT_SSH_COMMAND=" + sshCommand(r.ssh),
		"GIT_ALLOW_PROTOCOL=" + allowedProtocols,
		attributesFrom(SHA1),
		// A replace ref makes Git see another object where a commit, a tree or a blob is, and
		// the application can make one, in the refs or in packed-refs.
		"GIT_NO_REPLACE_OBJECTS=1",
		// A command that only reads, status above all, does not refresh the index and write it back
		// under index.lock. Left on, the scan for local changes would write the repository outside the
		// check of the writer lock, and a kill in the middle of it would leave a lock behind. The
		// commands that write take the locks they need whatever this says.
		"GIT_OPTIONAL_LOCKS=0",
	}
	if dir := cmp.Or(r.signing.TempDir, r.verification.TempDir); dir != "" {
		// Where Git writes the file that is signed and the signature that is checked, which the application must not be able to
		// change.
		env = append(env, "TMPDIR="+dir)
	}
	if r.caBundle != "" {
		// Read after http.sslCAInfo, so it beats a repository config, which an
		// empty setting cannot (it breaks https to every host).
		env = append(env, "GIT_SSL_CAINFO="+r.caBundle)
	}
	if r.origin != "" {
		// What the credential helper reads: the file of the token, the one origin it is for and the user name. None is secret.
		env = append(env, envTokenFile+"="+r.token.File, envTokenOrigin+"="+r.origin, envTokenUsername+"="+r.token.Username)
	}
	if r.identity != (Identity{}) {
		// The author and the committer are one, and the environment beats user.name and user.email of the
		// repository config, which an application could change.
		env = append(env,
			"GIT_AUTHOR_NAME="+r.identity.Name, "GIT_AUTHOR_EMAIL="+r.identity.Email,
			"GIT_COMMITTER_NAME="+r.identity.Name, "GIT_COMMITTER_EMAIL="+r.identity.Email)
	}
	return env
}

// The bounds that the ssh command puts on a remote that stops answering (#229). Without them ssh waits on its
// own defaults, which are the TCP timeout of the system for a connection that gets no answer and for ever for
// one that was open and went silent, so only the timeout of the Git call ends it: 2 minutes for ls-remote and
// 30 for a fetch or a push, and the report says nothing is wrong until then. They are fixed, like the rest of
// the Runner's configuration, and have no setting.
//
// They have to be short against those 30 minutes and long enough for a slow link and a big pack. A keep-alive
// counts only the silence of the peer and not the length of a transfer, so a pack that takes an hour to send
// never trips it while the peer answers a probe, and the values need no room for a big pack. ConnectTimeout
// bounds the connection and the handshake after it (a host that is slow to answer finishes both in seconds).
// A peer that is silent for ServerAliveInterval is probed, and the connection ends when more than
// ServerAliveCountMax probes in a row get no answer, which is after (count + 1) intervals, 75 seconds.
const (
	sshConnectTimeout      = 30
	sshServerAliveInterval = 15
	sshServerAliveCountMax = 4
)

// sshCommand is the command Git runs as ssh. A repository config cannot change
// it, because GIT_SSH_COMMAND comes before core.sshCommand. The host is verified
// only against the known hosts file that was given, and a connection to a host
// that it does not list fails: with no file given the list is empty, so a
// mistake in the setup fails closed (ADR 0005). Nothing is read from the system
// or the user's ssh configuration (-F), no key comes from an agent or the home
// directory (IdentitiesOnly), no question is asked (BatchMode), the known
// hosts are never written (UpdateHostKeys), and a remote that stops answering
// ends the connection in 30 to 75 seconds (ConnectTimeout, ServerAliveInterval and
// ServerAliveCountMax).
func sshCommand(s SSH) string {
	known := s.KnownHostsFile
	if known == "" {
		known = nullDevice
	}
	args := []string{
		s.Program,
		"-F", nullDevice,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UpdateHostKeys=no",
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "UserKnownHostsFile=" + known,
		"-o", "IdentitiesOnly=yes",
		"-o", "ConnectTimeout=" + strconv.Itoa(sshConnectTimeout),
		"-o", "ServerAliveInterval=" + strconv.Itoa(sshServerAliveInterval),
		"-o", "ServerAliveCountMax=" + strconv.Itoa(sshServerAliveCountMax),
	}
	if s.IdentityFile != "" {
		args = append(args, "-i", s.IdentityFile)
	} else {
		// IdentitiesOnly leaves the default identity files of the user in use when
		// none is named, and ssh finds them through the passwd file, not through
		// HOME. A file that holds no key leaves it with nothing to offer.
		args = append(args, "-o", "IdentityFile="+nullDevice)
	}
	return strings.Join(args, " ")
}
