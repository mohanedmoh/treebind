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

package push

import (
	"strings"
	"testing"
)

const (
	// hostWords is a line that a host says, which the tests look for in what is reported.
	hostWords = "Changes must be made through a pull request."
	refMain   = "refs/heads/main"
	toLine    = "To ssh://git@example.invalid/acme/dashboards.git\n"

	// movedWhilePushing is what the message says of a branch that the host found at another commit than the push expected.
	movedWhilePushing = "moved while the push was made"

	// refNotUpdated is the reason that Git before 2.51 writes for a ref that the host could not update, whatever the cause.
	refNotUpdated = "failed to update ref"
	// oldValueWrong is the reason that Git 2.51 and later writes for a ref that is not at the commit that the update expected.
	oldValueWrong = "incorrect old value provided"
	// refExists is the reason that Git 2.51 and later writes for a branch that is there where the push expected none, and for one
	// whose lock file is there.
	refExists = "reference already exists"
	// lockFileThere is what Git says of a lock file that is there.
	lockFileThere = "File exists"
)

// porcelain is what `git push --porcelain` writes to standard output for one ref.
func porcelain(flag, ref, summary string) string {
	return toLine + flag + "\t" + ref + ":" + ref + "\t" + summary + "\nDone\n"
}

// The first three outputs are the ones that real Git, 2.34.1, wrote in the tests of this package. The ones of the
// hosts below are SAMPLES, written from the wording that each host documents or is known to use, and not captured
// from a host: they say what the classifier does with that wording, and not that a host words it so today.
func TestTheClassifierReadsOnlyWhatGitWritesAndKeepsWhatTheHostSaid(t *testing.T) {
	cases := []struct {
		name       string
		stdout     string
		stderr     string
		reason     string
		wantInText []string
	}{
		{
			name:   "git: fetch first, the remote has commits that are not here",
			stdout: porcelain("!", refMain, "[rejected] (fetch first)"),
			stderr: "error: failed to push some refs to 'x'\nhint: Updates were rejected because the remote contains work that you do\n",
			reason: ReasonNonFastForward,
		},
		{
			name:   "git: non-fast-forward, the tip of the remote is known here",
			stdout: porcelain("!", refMain, "[rejected] (non-fast-forward)"),
			reason: ReasonNonFastForward,
		},
		{
			name:       "git: a hook of the repository declines, with its own words",
			stdout:     porcelain("!", refMain, "[remote rejected] (pre-receive hook declined)"),
			stderr:     "remote: GH006: Protected branch update failed for refs/heads/main.        \nremote: Changes must be made through a pull request.        \nerror: failed to push some refs to 'x'\n",
			reason:     ReasonPushRejected,
			wantInText: []string{"pre-receive hook declined", "GH006: Protected branch update failed for refs/heads/main.", hostWords},
		},
		{
			name:   "SAMPLE GitHub: a protected branch",
			stdout: porcelain("!", refMain, "[remote rejected] (protected branch hook declined)"),
			stderr: "remote: error: GH006: Protected branch update failed for refs/heads/main.\nremote: error: Changes must be made through a pull request.\n",
			reason: ReasonPushRejected, wantInText: []string{"protected branch hook declined", hostWords},
		},
		{
			name:   "SAMPLE GitHub: push protection found a secret",
			stdout: porcelain("!", refMain, "[remote rejected] (push declined due to repository rule violations)"),
			stderr: "remote: error: GH013: Repository rule violations found for refs/heads/main.\nremote: - GITHUB PUSH PROTECTION\nremote:   Resolve the following violations before pushing again\n",
			reason: ReasonPushRejected, wantInText: []string{"repository rule violations", "GITHUB PUSH PROTECTION"},
		},
		{
			name:   "SAMPLE GitHub: a file that is too large",
			stdout: porcelain("!", refMain, "[remote rejected] (pre-receive hook declined)"),
			stderr: "remote: error: File big.bin is 120.00 MB; this exceeds GitHub's file size limit of 100.00 MB\n",
			reason: ReasonPushRejected, wantInText: []string{"exceeds GitHub's file size limit"},
		},
		{
			name:   "SAMPLE GitLab: a protected branch",
			stdout: porcelain("!", refMain, "[remote rejected] (pre-receive hook declined)"),
			stderr: "remote: GitLab: You are not allowed to push code to protected branches on this project.\n",
			reason: ReasonPushRejected, wantInText: []string{"You are not allowed to push code to protected branches"},
		},
		{
			name:   "SAMPLE Gitea: a branch that does not take a push",
			stdout: porcelain("!", refMain, "[remote rejected] (pre-receive hook declined)"),
			stderr: "remote: Gitea: branch main is protected from force push\n",
			reason: ReasonPushRejected, wantInText: []string{"is protected from force push"},
		},
		{
			name:   "SAMPLE Bitbucket: a branch restriction",
			stdout: porcelain("!", refMain, "[remote rejected] (hook declined)"),
			stderr: "remote: Bitbucket: Push rejected because of a branch restriction on refs/heads/main.\n",
			reason: ReasonPushRejected, wantInText: []string{"hook declined", "branch restriction"},
		},
		{
			// The line of the soak of #457, with shortened shas: the host found the branch at another commit than the push expected, so
			// another writer got to it between the look and the push. It is the race of `fetch first`, one step later.
			name:       "SAMPLE GitHub: the branch moved while the push was made, which the ref update of the host found",
			stdout:     porcelain("!", refMain, "[remote rejected] (cannot lock ref 'refs/heads/main': is at 4f2a9c1e0b7d but expected 9d03e5a7c1b2)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': is at 4f2a9c1e0b7d but expected 9d03e5a7c1b2\nerror: failed to push some refs to 'x'\n",
			reason:     ReasonNonFastForward,
			wantInText: []string{branchMain, movedWhilePushing, "commits that the checkout does not have", "does not force it"},
		},
		{
			// What Git 2.34.1 receive-pack writes when the ref moved under it: the reason of the line is its own, and the words of the race
			// are on standard error, with and without the prefix that the host puts there. The shas are made up.
			name:   "git: the plain host words the race as failed to update ref and says it on standard error",
			stdout: porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr: "remote: error: cannot lock ref 'refs/heads/main': is at 43b2b4b71073 but expected 34bb68891733        \n" +
				"To ssh://git@example.invalid/acme/dashboards.git\nerror: failed to push some refs to 'ssh://git@example.invalid/acme/dashboards.git'\n",
			reason:     ReasonNonFastForward,
			wantInText: []string{branchMain, movedWhilePushing},
		},
		{
			name:       "git: failed to update ref, with the words of the race on a line of standard error with no prefix",
			stdout:     porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr:     "error: cannot lock ref 'refs/heads/main': is at 43b2b4b71073 but expected 34bb68891733\n",
			reason:     ReasonNonFastForward,
			wantInText: []string{movedWhilePushing},
		},
		{
			name:       "git: failed to update ref, and standard error says another thing",
			stdout:     porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr:     "remote: error: unable to write the ref refs/heads/main: No space left on device\nerror: failed to push some refs to 'x'\n",
			reason:     ReasonPushRejected,
			wantInText: []string{refNotUpdated, "No space left on device"},
		},
		{
			name:       "git: failed to update ref, and standard error has nothing from the host",
			stdout:     porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr:     "error: failed to push some refs to 'x'\n",
			reason:     ReasonPushRejected,
			wantInText: []string{refNotUpdated},
		},
		{
			name:       "git: failed to update ref, and a lock that cannot be made for another cause",
			stdout:     porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': Unable to create '/srv/git/acme/dashboards.git/refs/heads/main.lock': File exists.\n",
			reason:     ReasonPushRejected,
			wantInText: []string{refNotUpdated, lockFileThere},
		},
		{
			name:       "git: failed to update ref, and standard error has the pieces of the race on different lines",
			stdout:     porcelain("!", refMain, "[remote rejected] (failed to update ref)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main'\nremote: the branch is at 43b2b4b71073 but expected 34bb68891733\n",
			reason:     ReasonPushRejected,
			wantInText: []string{refNotUpdated},
		},
		{
			// What receive-pack of Git 2.51 and later writes when the ref moved under it, as Git 2.56.1 did in the tests of this package:
			// the reason is the one that Git gives only to a ref that is not at the commit that the update expected, and the words of the
			// race are on standard error. The shas are made up.
			name:   "git: a newer plain host words the race as incorrect old value provided and says it on standard error",
			stdout: porcelain("!", refMain, "[remote rejected] ("+oldValueWrong+")"),
			stderr: "remote: error: cannot lock ref 'refs/heads/main': is at 43b2b4b71073 but expected 34bb68891733        \n" +
				"To ssh://git@example.invalid/acme/dashboards.git\nerror: failed to push some refs to 'ssh://git@example.invalid/acme/dashboards.git'\n",
			reason:     ReasonNonFastForward,
			wantInText: []string{branchMain, movedWhilePushing},
		},
		{
			// Git gives that reason to nothing but the race, and the words of standard error can be in the language of the host, so the
			// reason is enough.
			name:       "git: incorrect old value provided, and standard error has nothing from the host",
			stdout:     porcelain("!", refMain, "[remote rejected] ("+oldValueWrong+")"),
			stderr:     "error: failed to push some refs to 'x'\n",
			reason:     ReasonNonFastForward,
			wantInText: []string{movedWhilePushing},
		},
		{
			name:       "git: a newer plain host that finds a branch where the push expected none is not the branch moving",
			stdout:     porcelain("!", refMain, "[remote rejected] (reference already exists)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': reference already exists\n",
			reason:     ReasonPushRejected,
			wantInText: []string{refExists},
		},
		{
			// What Git 2.56.1 wrote for a push to a branch whose lock file was there, where Git 2.34.1 writes failed to update ref.
			name:   "git: a newer plain host that finds the lock file of the branch there is not the branch moving",
			stdout: porcelain("!", refMain, "[remote rejected] (reference already exists)"),
			stderr: "remote: error: cannot lock ref 'refs/heads/main': Unable to create '/srv/git/acme/dashboards.git/./refs/heads/main.lock': " +
				"File exists.        \nremote: \nremote: Another git process seems to be running in this repository, or the lock file may be stale        \n",
			reason:     ReasonPushRejected,
			wantInText: []string{refExists, lockFileThere},
		},
		{
			name:       "SAMPLE: the words of the reason of the race in a longer reason of the host",
			stdout:     porcelain("!", refMain, "[remote rejected] (declined by policy: "+oldValueWrong+")"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': is at 43b2b4b71073 but expected 34bb68891733\n",
			reason:     ReasonPushRejected,
			wantInText: []string{"declined by policy"},
		},
		{
			name:       "SAMPLE: the host says the words of the race on standard error in a rejection that has another reason",
			stdout:     porcelain("!", refMain, "[remote rejected] (pre-receive hook declined)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': is at 43b2b4b71073 but expected 34bb68891733\n",
			reason:     ReasonPushRejected,
			wantInText: []string{"is at 43b2b4b71073 but expected 34bb68891733"},
		},
		{
			name:       "SAMPLE: a lock of a ref that cannot be made is not the branch moving",
			stdout:     porcelain("!", refMain, "[remote rejected] (cannot lock ref 'refs/heads/main': Unable to create '/srv/git/acme/dashboards.git/refs/heads/main.lock': File exists.)"),
			reason:     ReasonPushRejected,
			wantInText: []string{"cannot lock ref 'refs/heads/main'", lockFileThere},
		},
		{
			name:       "SAMPLE: a ref that cannot be locked because it exists already is not the branch moving",
			stdout:     porcelain("!", refMain, "[remote rejected] (cannot lock ref 'refs/heads/main': reference already exists)"),
			reason:     ReasonPushRejected,
			wantInText: []string{refExists},
		},
		{
			name:       "SAMPLE: the host says the words of the race in a rejection that is its own decision",
			stdout:     porcelain("!", refMain, "[remote rejected] (protected branch hook declined)"),
			stderr:     "remote: error: cannot lock ref 'refs/heads/main': is at 4f2a9c1e0b7d but expected 9d03e5a7c1b2\n",
			reason:     ReasonPushRejected,
			wantInText: []string{"protected branch hook declined", "is at 4f2a9c1e0b7d but expected 9d03e5a7c1b2"},
		},
		{
			name:       "SAMPLE: a failure of the host that is its own",
			stdout:     porcelain("!", refMain, "[remote rejected] (Internal Server Error)"),
			reason:     ReasonPushRejected,
			wantInText: []string{"Internal Server Error"},
		},
		{
			name:   "SAMPLE: a rejection of Git that is not of the branch moving",
			stdout: porcelain("!", refMain, "[rejected] (already exists)"),
			reason: ReasonPushRejected, wantInText: []string{"already exists"},
		},
		{
			name:   "SAMPLE: a failure of the remote that Git words as a failure",
			stdout: porcelain("!", refMain, "[remote failure] (unpacker error)"),
			reason: ReasonPushRejected, wantInText: []string{"unpacker error"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status := parsePorcelain(c.stdout, refMain)
			if !status.found || status.flag != '!' {
				t.Fatalf("parsePorcelain = %+v, want the rejected ref found", status)
			}
			reason, message := rejection(status, c.stderr, "main")
			if reason != c.reason {
				t.Errorf("reason = %s, want %s", reason, c.reason)
			}
			for _, want := range c.wantInText {
				if !strings.Contains(message, want) {
					t.Errorf("message = %q, want it to hold %q", message, want)
				}
			}
			if strings.Contains(message, "\n") || strings.Contains(message, "  ") {
				t.Errorf("message = %q, want one line with its spaces collapsed", message)
			}
		})
	}
}

func TestPorcelainOfASuccessAndOfNothingToPush(t *testing.T) {
	for name, tc := range map[string]struct {
		stdout string
		flag   byte
	}{
		"a new branch":      {porcelain("*", refMain, "[new branch]"), '*'},
		"a fast-forward":    {porcelain(" ", refMain, "f62870c..62118ec"), ' '},
		"up to date":        {porcelain("=", refMain, "[up to date]"), '='},
		"a forced update":   {porcelain("+", refMain, "f62870c...62118ec (forced update)"), '+'},
		"a deletion":        {porcelain("-", refMain, "[deleted]"), '-'},
		"with extra output": {"remote: hello\n" + porcelain("*", refMain, "[new branch]"), '*'},
	} {
		t.Run(name, func(t *testing.T) {
			status := parsePorcelain(tc.stdout, refMain)
			if !status.found || status.flag != tc.flag {
				t.Errorf("parsePorcelain = %+v, want the flag %q", status, tc.flag)
			}
		})
	}
}

func TestPorcelainFindsNothingWhenGitSaidNothingOfTheBranch(t *testing.T) {
	for name, stdout := range map[string]string{
		"nothing at all":           "",
		"only the repository":      toLine,
		"another ref":              porcelain("!", "refs/heads/other", "[rejected] (fetch first)"),
		"a line with no tabs":      toLine + "! refs/heads/main:refs/heads/main [rejected]\nDone\n",
		"a line with two fields":   toLine + "!\trefs/heads/main:refs/heads/main\n",
		"a flag of two characters": toLine + "!!\trefs/heads/main:refs/heads/main\t[rejected] (fetch first)\n",
		"no flag":                  toLine + "\trefs/heads/main:refs/heads/main\t[rejected] (fetch first)\n",
	} {
		t.Run(name, func(t *testing.T) {
			if status := parsePorcelain(stdout, refMain); status.found {
				t.Errorf("parsePorcelain = %+v, want nothing found", status)
			}
		})
	}
}

func TestWhatTheHostSaidIsTheRemoteLinesOnlyBoundedAndInOneLine(t *testing.T) {
	stderr := "Counting objects: 3, done.\nremote: first line   \nremote:\nremote:    indented\nerror: failed to push some refs\nhint: not the host\n" +
		strings.Repeat("remote: filler filler filler filler filler\n", 200)
	got := hostText(stderr)

	if !strings.HasPrefix(got, "first line indented filler") {
		t.Errorf("hostText = %q, want the remote lines, in order, without the prefix and the blank ones", got[:min(len(got), 80)])
	}
	if strings.Contains(got, "hint") || strings.Contains(got, "Counting") || strings.Contains(got, "failed to push") {
		t.Errorf("hostText = %q, want what Git itself says left out", got)
	}
	if len(got) > maxHostText {
		t.Errorf("hostText is %d bytes, want at most %d", len(got), maxHostText)
	}
	if hostText("error: nothing from the host\n") != "" {
		t.Error("a standard error with no remote line has host text")
	}
}

func TestWhatTheHostSaidKeepsItsUTF8Whole(t *testing.T) {
	got := hostText("remote: " + strings.Repeat("é日", maxHostText) + "\n")
	if len(got) > maxHostText {
		t.Fatalf("hostText is %d bytes, want at most %d", len(got), maxHostText)
	}
	if strings.ToValidUTF8(got, "") != got {
		t.Error("the text was cut in the middle of a character")
	}
}

func TestWhatTheHostSaidHasTheCredentialsOfAnyURLRemovedWhateverTheRunnerDidBefore(t *testing.T) {
	// The Runner removes them from standard error already. This is a second protection, for text that reaches
	// the message by another way.
	got := hostText("remote: see ssh://git:hunter2@example.invalid/acme/dashboards.git and https://example.invalid/x?token=abc123\n")

	if strings.Contains(got, "hunter2") || strings.Contains(got, "abc123") {
		t.Errorf("hostText = %q, want the credentials of the URLs removed", got)
	}
	if !strings.Contains(got, "example.invalid/acme/dashboards.git") {
		t.Errorf("hostText = %q, want the rest of what the host said kept", got)
	}
}
