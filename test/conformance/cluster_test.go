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
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/checks"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
	"github.com/mohanedmoh/treebind/test/utils"
)

// setup reads what the run is asked, looks at the cluster, and makes the namespace of the run and the ssh remote with a repository
// that has one commit. It fails with the cause in words, and the run then did not run to the end. What it makes is removed by
// cleanup, which runs also when a step here fails or the run is interrupted, so each namespace is recorded the moment it is made.
func setup(ctx context.Context) error {
	project, err := utils.GetProjectDir()
	if err != nil {
		return err
	}
	step("reading what the run is asked")
	// A run whose configuration is wrong has a report as well, in the directory that it was asked for, with the class that it was
	// asked for.
	run.mu.Lock()
	run.config.ReportDir = facts.ReportDirOf(os.Getenv, project)
	run.header.Class = strings.TrimSpace(os.Getenv("STORAGE_CLASS"))
	run.header.AccessMode = strings.TrimSpace(os.Getenv("ACCESS_MODE"))
	run.mu.Unlock()
	config, err := facts.ConfigFromEnv(os.Getenv, project)
	if err != nil {
		return err
	}
	run.config = config
	run.id = randomID()
	run.header.Class, run.header.AccessMode = config.StorageClass, config.AccessMode
	recorder, err := report.NewRecorder(config.AccessMode, checks.Definitions())
	if err != nil {
		return fmt.Errorf("the checks of the suite cannot be run: %w", err)
	}
	run.mu.Lock()
	run.recorder = recorder
	run.mu.Unlock()
	for _, definition := range checks.Definitions() {
		if !slices.Contains(registered, definition.Name) {
			return fmt.Errorf("the check %s is defined and the suite has no spec for it", definition.Name)
		}
	}

	// The same as test/e2e: a kuberc of the person who runs the suite, with its aliases and defaults, is not what the suite asked.
	if os.Getenv("KUBECTL_KUBERC") == "" {
		if err := os.Setenv("KUBECTL_KUBERC", "false"); err != nil {
			return err
		}
	}

	step("looking at the cluster")
	if err := preflight(ctx); err != nil {
		return err
	}

	step("making the namespace of the run and the namespace of its remote")
	namespace := "treebind-conformance-" + run.id
	for _, name := range []string{namespace, namespace + "-remote"} {
		// A namespace is recorded before it is made, so that a make that fails half way is removed as well.
		run.mu.Lock()
		if run.namespace == "" {
			run.namespace = name
		} else {
			run.remoteNamespace = name
		}
		run.mu.Unlock()
		if _, err := kubectl(ctx, "create", "namespace", name); err != nil {
			return fmt.Errorf("make the namespace %s: %w", name, err)
		}
		// The label is put on after the namespace is made and not in its manifest: hack/dev-ssh.sh applies the namespace of the
		// remote again, and an apply takes off the labels of an earlier apply that its own manifest does not have.
		if _, err := kubectl(ctx, "label", "namespace", name, facts.RunLabel+"="+run.id); err != nil {
			return fmt.Errorf("label the namespace %s: %w", name, err)
		}
	}

	step("starting the ssh remote, with a deploy key and the host key, in the namespace of its own")
	// Run gives a command an environment of its own, so the variable is put in front of the script with env.
	script := exec.CommandContext(ctx, "env", "REMOTE_NAMESPACE="+run.remoteNamespace, "REMOTE_HOST="+run.remoteHost(), "hack/dev-ssh.sh",
		run.namespace)
	if output, err := utils.Run(script); err != nil {
		return fmt.Errorf("start the ssh remote: %s", oneLine(output, err))
	}

	step("seeding the repository of the remote")
	if err := run.repository(ctx).Seed(seedFile, seedContent); err != nil {
		return fmt.Errorf("seed the repository of the remote: %w", err)
	}
	return nil
}

// preflight looks at what the run needs in the cluster, and fails with what is missing and what to do about it.
func preflight(ctx context.Context) error {
	for _, program := range []string{"kubectl", "ssh-keygen"} {
		if _, err := exec.LookPath(program); err != nil {
			return fmt.Errorf("%s is not installed or not in the path: the suite needs it (docs/conformance.md)", program)
		}
	}

	versionJSON, err := kubectl(ctx, "get", "--raw", "/version")
	if err != nil {
		return fmt.Errorf("the kubeconfig does not reach a cluster: %w", err)
	}
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal([]byte(versionJSON), &version); err != nil || version.GitVersion == "" {
		return fmt.Errorf("the cluster did not say its version: %q", strings.TrimSpace(versionJSON))
	}
	run.mu.Lock()
	run.header.KubernetesVersion = version.GitVersion
	run.mu.Unlock()

	if err := findOperator(ctx); err != nil {
		return err
	}

	established, err := get(ctx, "", "crd/"+treebindCRD, `{.status.conditions[?(@.type=="Established")].status}`)
	if err != nil {
		return fmt.Errorf("the CRD %s is not in the cluster: the operator has to be installed (docs/quickstart.md): %w", treebindCRD, err)
	}
	if established != "True" {
		return fmt.Errorf("the CRD %s is not established (Established is %q)", treebindCRD, established)
	}

	if err := findClass(ctx); err != nil {
		return err
	}

	names, err := get(ctx, "", "nodes", "{.items[*].metadata.name}")
	if err != nil {
		return fmt.Errorf("list the nodes: %w", err)
	}
	run.mu.Lock()
	run.nodeNames = strings.Fields(names)
	run.header.Nodes = len(run.nodeNames)
	run.mu.Unlock()
	return nil
}

// findOperator reads the Deployment of the operator, which has to be available, and takes from it the version of Treebind that the
// run is of: the tag or the digest of the operator image, and the agent image that the operator gives the sync pods.
func findOperator(ctx context.Context) error {
	output, err := kubectl(ctx, "-n", operatorNamespace, "get", "deployment", operatorDeployment, "-o", "json")
	if err != nil {
		if notFound(err) {
			return fmt.Errorf("the operator is not installed: there is no Deployment %s in the namespace %s. Install it first "+
				"(the chart, or docs/quickstart.md)", operatorDeployment, operatorNamespace)
		}
		return fmt.Errorf("read the operator: %w", err)
	}
	var deployment struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name  string `json:"name"`
						Image string `json:"image"`
						Env   []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(output), &deployment); err != nil {
		return fmt.Errorf("read the Deployment of the operator: %w", err)
	}
	available := "not reported"
	for _, condition := range deployment.Status.Conditions {
		if condition.Type == "Available" {
			available = condition.Status
		}
	}
	if len(deployment.Spec.Template.Spec.Containers) == 0 {
		return fmt.Errorf("the Deployment %s has no container", operatorDeployment)
	}
	container := deployment.Spec.Template.Spec.Containers[0]
	agent := ""
	for _, env := range container.Env {
		if env.Name == "AGENT_IMAGE" {
			agent = env.Value
		}
	}
	run.mu.Lock()
	run.header.OperatorImage, run.header.Version, run.header.AgentImage = container.Image, facts.ImageVersion(container.Image), agent
	run.mu.Unlock()
	if available != "True" {
		return fmt.Errorf("the operator is not available: the Deployment %s in %s says Available is %s", operatorDeployment,
			operatorNamespace, available)
	}
	if agent == "" {
		return fmt.Errorf("the operator has no AGENT_IMAGE: it has no agent to give the sync pods")
	}
	return nil
}

// findClass reads the storage class the run is asked to test.
func findClass(ctx context.Context) error {
	class := "storageclass/" + run.config.StorageClass
	output, err := get(ctx, "", class, `{.provisioner}{"|"}{.volumeBindingMode}{"|"}{.reclaimPolicy}`)
	if err != nil {
		if !notFound(err) {
			return fmt.Errorf("read the storage class %s: %w", run.config.StorageClass, err)
		}
		classes, _ := get(ctx, "", "storageclass", "{.items[*].metadata.name}")
		return fmt.Errorf("the storage class %q is not in the cluster; its classes are: %s", run.config.StorageClass,
			strings.Join(strings.Fields(classes), ", "))
	}
	fields := strings.SplitN(output, "|", 3)
	if len(fields) != 3 {
		return fmt.Errorf("read the storage class %s: kubectl answered %q", run.config.StorageClass, output)
	}
	info := classInfo{provisioner: fields[0], bindingMode: fields[1], reclaimPolicy: fields[2]}
	// A class that says neither has the defaults of the API.
	if info.bindingMode == "" {
		info.bindingMode = "Immediate"
	}
	if info.reclaimPolicy == "" {
		info.reclaimPolicy = "Delete"
	}
	run.mu.Lock()
	run.class = info
	run.header.Provisioner = info.provisioner
	run.mu.Unlock()
	return nil
}

// randomID is five characters of a name: letters and digits that every namespace name takes.
func randomID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	id := make([]byte, 5)
	for i := range id {
		id[i] = alphabet[rand.IntN(len(alphabet))]
	}
	return string(id)
}

// cleanup removes what the run made: the namespaces, and with them the Treebind, its sync pod, the pod of the application, the
// claim and the remote, and then waits for the volume that the claim was bound to to go. It runs after the checks, after a step of
// the setup that failed, and after an interrupt, and what it could not remove is said in the report. It is for one run, once.
// KEEP=1 leaves it all and says how to remove it.
func cleanup() {
	run.mu.Lock()
	if run.cleanedUp {
		run.mu.Unlock()
		return
	}
	run.cleanedUp = true
	namespaces := []string{}
	for _, namespace := range []string{run.namespace, run.remoteNamespace} {
		if namespace != "" {
			namespaces = append(namespaces, namespace)
		}
	}
	volume, policy, keep := run.volumeName, run.volumePolicy, run.config.Keep
	run.mu.Unlock()

	if len(namespaces) == 0 {
		return
	}
	if keep {
		run.leave(fmt.Sprintf("KEEP=1: the namespaces %s are kept. Remove them with: kubectl delete namespace %s", strings.Join(namespaces, " and "),
			strings.Join(namespaces, " ")))
		return
	}

	// The cluster of a person who stops the run is the same as before, so the cleanup has the time that it needs and not the time
	// that is left of the run.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	step("removing the namespaces of the run")
	args := append([]string{"delete", "namespace", "--ignore-not-found", "--wait=true", "--timeout=5m"}, namespaces...)
	_, _ = kubectl(ctx, args...)
	for _, namespace := range namespaces {
		if _, err := get(ctx, "", "namespace/"+namespace, "{.metadata.name}"); !notFound(err) {
			run.leave(fmt.Sprintf("the namespace %s is still in the cluster. Remove it with: kubectl delete namespace %s", namespace, namespace))
		}
	}

	if volume == "" {
		return
	}
	switch policy {
	case "":
		run.leave(fmt.Sprintf("the volume %s was not looked at, as the run could not read it. If it is still in the cluster, remove it, "+
			"and the storage behind it, as the documentation of the class says", volume))
		return
	case "Delete":
	default:
		run.leave(fmt.Sprintf("the volume %s is kept: it has the reclaim policy %s, which keeps a volume when its claim goes. "+
			"Remove it, and the storage behind it, as the documentation of the class says", volume, policy))
		return
	}
	step("waiting for the provisioner to remove the volume")
	gone := false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline) && !gone; {
		_, err := get(ctx, "", "pv/"+volume, "{.metadata.name}")
		if gone = notFound(err); !gone {
			time.Sleep(2 * time.Second)
		}
	}
	if !gone {
		run.leave(fmt.Sprintf("the volume %s is still in the cluster, and it has the reclaim policy Delete: nothing has removed it. "+
			"Look at it with: kubectl get pv %s", volume, volume))
	}
}
