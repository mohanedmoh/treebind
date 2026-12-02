//go:build conformance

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

package conformance

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/test/utils"
)

// The scenarios of the definition of done that need no access to a node (test/e2e/definition_of_done_test.go): the files that the
// checks write, and what is in them, each named for the check that makes it, so that no file of one check can stand for another's.
const (
	appFile      = "from-the-app.txt"
	appContent   = "written by the application"
	gitFile      = "from-git.txt"
	gitContent   = "pushed from git"
	bothFile     = "both.txt"
	bothApp      = "the version of the application"
	bothGit      = "the version of the repository"
	conflictBase = "ConflictResolved"
)

// remoteService is the Service of the ssh remote, which a check takes away from its pod and brings back, and the label of the pod
// that the Service selects it by (config/dev-ssh).
const (
	remoteService   = "git-remote-ssh"
	remoteSelector  = "app.kubernetes.io/component"
	remoteComponent = "git-remote-ssh"
	// remoteAway is a value of the selector that no pod has, so that the Service has no endpoint.
	remoteAway = "treebind-conformance-away"
	// remoteGone is how long the agent has to commit what the application wrote while the remote is away, before it comes back: the
	// time a file has to be quiet, the scan that follows an event, and what a node that is not quick adds. A commit that is not made
	// by then is made after the remote is back, and the agent settles the two sides the same way, so this decides nothing.
	remoteGone = 8 * time.Second
)

func appPath(name string) string { return appMount + "/" + name }

// readApp is the content of a file in the pod of the application, and what to say of it when a wait ends without it: it is not
// there yet, or it says something else.
func readApp(ctx context.Context, name string) (content string, seen string) {
	content, err := utils.ReadInPod(ctx, run.namespace, appPodName, appPath(name))
	if err != nil {
		return "", fmt.Sprintf("%s is not in the pod of the application yet", name)
	}
	return content, fmt.Sprintf("%s in the pod of the application says %q", name, content)
}

// firstPull waits for the file that the repository was seeded with to be in the pod of the application, and records the mode and the
// owner of what the agent wrote, as the pod sees them.
func firstPull(ctx context.Context) error {
	err := waitFor(ctx, "the seeded file of the repository to be in the pod of the application", 3*time.Minute,
		func(ctx context.Context) (bool, string, error) {
			content, seen := readApp(ctx, seedFile)
			return content == seedContent, seen, nil
		})
	if err != nil {
		return explain(err, syncAgentSays)
	}
	if stat, err := kubectl(ctx, "-n", run.namespace, "exec", appPodName, "--", "stat", "-c", "%a %u:%g", appPath(seedFile)); err == nil {
		mode, owner, _ := strings.Cut(strings.TrimSpace(stat), " ")
		run.measure("sync.file-mode-and-owner", fmt.Sprintf("mode %s, owner %s, of a file that the agent wrote, as the application sees it", mode, owner))
	}
	return nil
}

// syncAgentSays is what the log of the sync pod says last, to tell why a wait for the sync went on: the agent says in a line what
// each step does and why it did not.
func syncAgentSays(ctx context.Context) string {
	logs, err := kubectl(ctx, "-n", run.namespace, "logs", syncPodName, "--tail=3")
	if err != nil || strings.TrimSpace(logs) == "" {
		return podDiagnosis(ctx)
	}
	lines := utils.GetNonEmptyLines(strings.TrimSpace(logs))
	text := strings.Join(lines[max(0, len(lines)-2):], " | ")
	if len(text) > 400 {
		text = text[:400] + "..."
	}
	return "the log of the sync agent ends with: " + text
}

// applicationWrite writes a file in the pod of the application and waits for it to be on the remote, with what was written, and
// records how long that took: from the write to the first look that found it, which a look a second apart makes exact to a second or two.
func applicationWrite(ctx context.Context) error {
	start := time.Now()
	if err := utils.WriteInPod(ctx, run.namespace, appPodName, appPath(appFile), appContent); err != nil {
		return err
	}
	err := waitFor(ctx, "the file of the application to be on the remote", 3*time.Minute, func(ctx context.Context) (bool, string, error) {
		content, err := run.repository(ctx).Show(appFile)
		if err != nil {
			return false, appFile + " is not on the remote yet", nil
		}
		return content == appContent, fmt.Sprintf("%s on the remote says %q", appFile, content), nil
	})
	if err != nil {
		return explain(err, syncAgentSays)
	}
	run.measure("sync.write-to-commit", time.Since(start).Round(100*time.Millisecond).String())
	return nil
}

// gitPush pushes a commit with a file from Git and waits for the file to be in the pod of the application.
func gitPush(ctx context.Context) error {
	if err := run.repository(ctx).PushFromGit(gitFile, gitContent); err != nil {
		return fmt.Errorf("push from Git to the remote: %w", err)
	}
	err := waitFor(ctx, "the file that was pushed from Git to be in the pod of the application", 3*time.Minute,
		func(ctx context.Context) (bool, string, error) {
			content, seen := readApp(ctx, gitFile)
			return content == gitContent, seen, nil
		})
	return explain(err, syncAgentSays)
}

// setRemoteSelector gives the Service of the remote a selector, and waits until it has endpoints (or none) as that says. What it
// returns is for the suite and not for the class, so its callers do not pass on the type of a failure of a wait.
func setRemoteSelector(ctx context.Context, component string, endpoints bool) error {
	patch := fmt.Sprintf(`{"spec":{"selector":{%q:%q}}}`, remoteSelector, component)
	if _, err := kubectl(ctx, "-n", run.remoteNamespace, "patch", "service", remoteService, "--type=merge", "-p", patch); err != nil {
		return err
	}
	want := "the Service of the remote to have no endpoint"
	if endpoints {
		want = "the Service of the remote to have an endpoint"
	}
	return waitFor(ctx, want, 30*time.Second, func(ctx context.Context) (bool, string, error) {
		output, err := kubectl(ctx, "-n", run.remoteNamespace, "get", "endpointslices", "-l", "kubernetes.io/service-name="+remoteService,
			"-o", "jsonpath={.items[*].endpoints[*].addresses[*]}")
		if err != nil {
			return false, err.Error(), nil
		}
		output = strings.TrimSpace(output)
		return (output != "") == endpoints, fmt.Sprintf("the Service has the endpoints %q", output), nil
	})
}

// bothSidesChanged changes the same file in the pod of the application and in the repository while the agent cannot reach the
// remote, so that the volume and the repository have each a commit that the other lacks, brings the remote back, and waits for the
// agent to settle the two by the default policy, followRemote (docs/conflicts.md): the pod has the repository's version, the
// repository still has its own, and Conflict says ConflictResolved.
func bothSidesChanged(ctx context.Context) (err error) {
	// The Service is put back whatever happens below, also when taking it away fails half way, because a remote that stays away
	// leaves the next check and the cleanup with a namespace that cannot be told from a broken one.
	defer func() {
		back, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if restoreErr := setRemoteSelector(back, remoteComponent, true); restoreErr != nil && err == nil {
			err = fmt.Errorf("bring the Service of the remote back: %v", restoreErr)
		}
	}()
	if err := setRemoteSelector(ctx, remoteAway, false); err != nil {
		return fmt.Errorf("take the Service of the remote away: %v", err)
	}

	if err := utils.WriteInPod(ctx, run.namespace, appPodName, appPath(bothFile), bothApp); err != nil {
		return err
	}
	if err := run.repository(ctx).PushFromGit(bothFile, bothGit); err != nil {
		return fmt.Errorf("push from Git to the remote: %w", err)
	}
	select {
	case <-time.After(scaled(remoteGone)):
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := setRemoteSelector(ctx, remoteComponent, true); err != nil {
		return fmt.Errorf("bring the Service of the remote back: %v", err)
	}

	err = waitFor(ctx, "the agent to settle the file that both sides changed", 3*time.Minute, func(ctx context.Context) (bool, string, error) {
		content, seen := readApp(ctx, bothFile)
		output, err := get(ctx, run.namespace, "treebind/"+treebindName, conditionPath("Conflict"))
		if err != nil {
			return false, err.Error(), nil
		}
		status, reason, _ := condition(output)
		seen += fmt.Sprintf("; Conflict is %s with the reason %s", orNone(status), orNone(reason))
		return content == bothGit && status == "False" && reason == conflictBase, seen, nil
	})
	if err != nil {
		return explain(err, syncAgentSays)
	}
	if content, err := run.repository(ctx).Show(bothFile); err != nil || content != bothGit {
		return fail("the remote does not have its own version of %s after the sync: it says %q (%v)", bothFile, content, err)
	}
	return nil
}

// listApp lists the directory that the pod of the application mounts, with the names that begin with a dot, as a set of names.
func listApp(ctx context.Context, when string) ([]string, error) {
	output, err := kubectlUntilItAnswers(ctx, "the files of the claim to be listed "+when,
		"-n", run.namespace, "exec", appPodName, "--", "ls", "-A", appMount)
	return strings.Fields(output), err
}

// deleteKeepsData deletes the Treebind, waits for its sync pod to go, and looks at the claim: it is there, bound, and has the files
// that it had, and the seeded file still says what it said. Files that arrived since are not what is looked for: the agent may
// have been bringing one in when the Treebind was deleted.
func deleteKeepsData(ctx context.Context) error {
	filesBefore, err := listApp(ctx, "before the Treebind is deleted")
	if err != nil {
		return err
	}
	// A claim with nothing on it has nothing to lose, and a check that looks at it passes for nothing.
	if !slices.Contains(filesBefore, seedFile) {
		return fail("%s is not in the claim before the Treebind is deleted, though the repository brought it", seedFile)
	}
	if _, err := kubectl(ctx, "-n", run.namespace, "delete", "treebind", treebindName, "--wait=true", "--timeout=2m"); err != nil {
		return fmt.Errorf("delete the Treebind: %w", err)
	}
	err = waitFor(ctx, "the sync pod to be removed with the Treebind", 2*time.Minute, func(ctx context.Context) (bool, string, error) {
		output, err := kubectl(ctx, "-n", run.namespace, "get", "pods", "-o", "name")
		if err != nil {
			return false, err.Error(), nil
		}
		return !strings.Contains(output, syncPodName), "the pods are " + strings.Join(strings.Fields(output), " "), nil
	})
	if err != nil {
		return err
	}

	phase, err := kubectlUntilItAnswers(ctx, "the claim to be read", "-n", run.namespace, "get", "pvc", claimName,
		"-o", "jsonpath={.status.phase}")
	if err != nil {
		return err
	}
	if phase = strings.TrimSpace(phase); phase != "Bound" {
		return fail("the claim is %q after the Treebind was deleted, and was Bound", phase)
	}
	filesAfter, err := listApp(ctx, "after the Treebind is deleted")
	if err != nil {
		return err
	}
	if lost := slices.DeleteFunc(slices.Clone(filesBefore), func(name string) bool { return slices.Contains(filesAfter, name) }); len(lost) > 0 {
		return fail("the files %s of the claim are gone after the Treebind was deleted", strings.Join(lost, ", "))
	}
	content, err := kubectlUntilItAnswers(ctx, seedFile+" to be read", "-n", run.namespace, "exec", appPodName, "--",
		"cat", appPath(seedFile))
	if err != nil {
		return err
	}
	if content = strings.TrimSpace(content); content != seedContent {
		return fail("%s says %q after the Treebind was deleted, and said %q", seedFile, content, seedContent)
	}
	return nil
}
