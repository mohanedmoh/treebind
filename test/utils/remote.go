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

package utils

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// ShellQuote makes a word of a shell of a string, whatever it holds: in single quotes, with each single quote closed, escaped and
// opened.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Remote is the ssh Git remote of hack/dev-ssh.sh as a test reaches it: the Deployment of its pod, which holds the bare
// repositories, in the namespace that the script made it in.
type Remote struct {
	Namespace, Deployment string
	// Context ends the commands that run on the remote. Without one they are not ended.
	Context context.Context
}

// Shell runs a script as the user git in the pod of the remote, and returns what it printed without the white space at the end.
func (r Remote) Shell(script string) (string, error) {
	ctx := r.Context
	if ctx == nil {
		ctx = context.Background()
	}
	output, err := Run(exec.CommandContext(ctx, "kubectl", "-n", r.Namespace, "exec", "deploy/"+r.Deployment, "--", "su", "git", "-c", script))
	return strings.TrimSpace(output), err
}

// Repository is a bare repository on the remote, with the clone in the pod of the remote that seeds it and pushes to it as a person
// with Git does.
type Repository struct {
	Remote Remote
	// Path is the path of the bare repository in the pod, Branch the branch that a Treebind follows, and Clone the path of the clone.
	Path, Branch, Clone string
}

// Seed puts the first commit in the empty repository, with one file, from a clone that PushFromGit uses as well.
func (r Repository) Seed(file, content string) error {
	_, err := r.Remote.Shell("git init -q --initial-branch=" + r.Branch + " " + r.Clone + " && cd " + r.Clone +
		" && git config user.name dev && git config user.email dev@example.com && echo " + ShellQuote(content) + " > " +
		ShellQuote(file) + " && git add -A && git commit -q -m first && git push -q " + r.Path + " " + r.Branch)
	return err
}

// PushFromGit makes a commit with a file in the clone that the seeding made, after taking what the repository has, and pushes it.
func (r Repository) PushFromGit(name, content string) error {
	_, err := r.Remote.Shell("cd " + r.Clone + " && git pull -q " + r.Path + " " + r.Branch + " && echo " + ShellQuote(content) +
		" > " + ShellQuote(name) + " && git add -A && git commit -q -m " + ShellQuote("from git: "+name) + " && git push -q " +
		r.Path + " " + r.Branch)
	return err
}

// Files lists the files of the branch of the repository.
func (r Repository) Files() ([]string, error) {
	output, err := r.Remote.Shell("git -C " + r.Path + " ls-tree -r --name-only " + r.Branch)
	return GetNonEmptyLines(output), err
}

// Tip is the full id of the tip of the branch of the repository.
func (r Repository) Tip() (string, error) {
	return r.Remote.Shell("git -C " + r.Path + " rev-parse --verify refs/heads/" + r.Branch)
}

// Show is the content of a file of the branch of the repository.
func (r Repository) Show(name string) (string, error) {
	return r.Remote.Shell("git -C " + r.Path + " show " + ShellQuote(r.Branch+":"+name))
}

// WriteInPod writes a file in a pod, as an application does: the content and a newline.
func WriteInPod(ctx context.Context, namespace, pod, path, content string) error {
	_, err := Run(exec.CommandContext(ctx, "kubectl", "-n", namespace, "exec", pod, "--", "sh", "-c",
		"echo "+ShellQuote(content)+" > "+ShellQuote(path)))
	if err != nil {
		return fmt.Errorf("write %s in the pod %s: %w", path, pod, err)
	}
	return nil
}

// ReadInPod is the content of a file in a pod, without the white space at the end.
func ReadInPod(ctx context.Context, namespace, pod, path string) (string, error) {
	output, err := Run(exec.CommandContext(ctx, "kubectl", "-n", namespace, "exec", pod, "--", "cat", path))
	return strings.TrimSpace(output), err
}
