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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mohanedmoh/treebind/test/conformance/checks"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
)

// appImage is the image of the pod of the application. Busybox has the shell and the tools that the checks use in it.
const appImage = "busybox:1.37.0"

// refusalGrace is how long VolumeReady has to say that the volume is refused before the check says so. The agent checks the volume
// again while a check fails, so a volume that is slow to be ready, as a network volume can be, is not failed for the first answer.
const refusalGrace = 30 * time.Second

// claimAndPodManifest is the claim of the class and the access mode, and the pod of an application that mounts it as an application
// does, with a subPath. The pod is made with the claim because a class that binds at the first use binds when a pod uses the claim,
// and the claim stays Pending until then.
func claimAndPodManifest() string {
	return fmt.Sprintf(`apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  accessModes: [%[3]s]
  storageClassName: %[4]s
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: %[5]s
  namespace: %[2]s
  labels:
    app.kubernetes.io/name: %[6]s
spec:
  # sleep does not end at SIGTERM, and a pod that waits out the default grace period holds up the removal of the namespace.
  terminationGracePeriodSeconds: 1
  # A new volume of many classes belongs to root, and the sync agent cannot write to it. The documentation asks the pod of an
  # application for the agent's group (docs/pod-security.md), so this one has it.
  securityContext:
    fsGroup: 65532
    fsGroupChangePolicy: OnRootMismatch
  containers:
  - name: app
    image: %[7]s
    # A run can take longer than an hour, and a container that ends is started again, with its execs ended.
    command: ["sh", "-c", "while true; do sleep 3600; done"]
    volumeMounts:
    - {name: data, mountPath: %[8]s, subPath: %[9]s}
  volumes:
  - name: data
    persistentVolumeClaim:
      claimName: %[1]s
`, claimName, run.namespace, run.config.AccessMode, strconv.Quote(run.config.StorageClass), appPodName, appLabel, appImage,
		appMount, subPath)
}

// treebindManifest is the Treebind that syncs the claim in both directions with the repository of the remote, with the key and the
// host key that hack/dev-ssh.sh made in the namespace. The interval and the settle time are short so that a check waits for the
// sync and not for its pace; the policy of a conflict is the default.
func treebindManifest() string {
	return fmt.Sprintf(`apiVersion: treebind.example.org/v1alpha1
kind: Treebind
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  repository:
    url: ssh://git@%[3]s%[4]s
    branch: %[5]s
    auth:
      sshKeySecretRef: {name: dev-deploy-key, key: id_ed25519}
      knownHostsConfigMapRef: {name: dev-known-hosts, key: known_hosts}
  target:
    claimName: %[6]s
    subPath: %[7]s
  placement:
    appSelector:
      matchLabels: {app.kubernetes.io/name: %[8]s}
  sync:
    direction: bidirectional
    interval: 5s
    settleTime: 1s
`, treebindName, run.namespace, run.remoteHost(), remoteRepository, branch, claimName, subPath, appLabel)
}

// lastEvent is the last event of an object, the last warning when there is one, in a line, or nothing when it has none: it tells why
// a claim does not bind or a pod does not start.
func lastEvent(ctx context.Context, kind, name string) string {
	output, err := kubectl(ctx, "-n", run.namespace, "get", "events", "--field-selector",
		"involvedObject.kind="+kind+",involvedObject.name="+name, "--sort-by=.lastTimestamp", "-o",
		`jsonpath={range .items[*]}{.type}{"|"}{.reason}{"|"}{.message}{"\n"}{end}`)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	last := ""
	for _, line := range lines {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Warning|") || !strings.HasPrefix(last, "Warning|") {
			last = line
		}
	}
	if last == "" {
		return ""
	}
	kindOf, rest, _ := strings.Cut(last, "|")
	reason, message, _ := strings.Cut(rest, "|")
	if len(message) > 240 {
		message = message[:240] + "..."
	}
	return fmt.Sprintf("the last event of the %s is %s %s: %s", strings.ToLower(kind), kindOf, reason, message)
}

// claimBinds makes the claim, with the pod that uses it, and waits for the claim to be bound.
func claimBinds(ctx context.Context) error {
	if _, err := kubectlStdin(ctx, claimAndPodManifest(), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("make the claim and the pod of the application: %w", err)
	}
	err := waitFor(ctx, "the claim to be Bound", 5*time.Minute, func(ctx context.Context) (bool, string, error) {
		output, err := get(ctx, run.namespace, "pvc/"+claimName, `{.status.phase}{"|"}{.spec.volumeName}`)
		if err != nil {
			return false, err.Error(), nil
		}
		phase, volume, _ := strings.Cut(output, "|")
		if phase != "Bound" {
			return false, "the claim is " + phase, nil
		}
		run.mu.Lock()
		run.volumeName = volume
		run.mu.Unlock()
		return true, "the claim is Bound to a volume", nil
	})
	if err != nil {
		return explain(err, func(ctx context.Context) string { return lastEvent(ctx, "PersistentVolumeClaim", claimName) })
	}
	// What becomes of the volume when the claim goes is the volume's policy. A user who may not read volumes gets no answer, and the
	// cleanup then says that it did not look at the volume.
	run.mu.Lock()
	volume := run.volumeName
	run.mu.Unlock()
	if policy, err := get(ctx, "", "pv/"+volume, "{.spec.persistentVolumeReclaimPolicy}"); err == nil {
		run.mu.Lock()
		run.volumePolicy = policy
		run.mu.Unlock()
	}
	return nil
}

// podMountsClaim waits for the pod of the application to run: the volume is attached to its node and mounted in it.
func podMountsClaim(ctx context.Context) error {
	err := waitFor(ctx, "the pod of the application to run", 5*time.Minute, func(ctx context.Context) (bool, string, error) {
		output, err := get(ctx, run.namespace, "pod/"+appPodName,
			`{.status.phase}{"|"}{.status.containerStatuses[0].ready}{"|"}{.status.containerStatuses[0].state.waiting.reason}`)
		if err != nil {
			return false, err.Error(), nil
		}
		fields := strings.SplitN(output, "|", 3)
		for len(fields) < 3 {
			fields = append(fields, "")
		}
		if fields[0] == "Running" && fields[1] == "true" {
			return true, "the pod runs", nil
		}
		state := "the pod is " + fields[0]
		if fields[2] != "" {
			state += " (" + fields[2] + ")"
		}
		return false, state, nil
	})
	return explain(err, func(ctx context.Context) string { return lastEvent(ctx, "Pod", appPodName) })
}

// classFacts records what the class is: from the StorageClass, and from the mount table of the pod of the application, which has the
// type of the file system that the volume is mounted as. It decides nothing, and it fails only when the mount table cannot be read
// for half a minute.
func classFacts(ctx context.Context) error {
	run.mu.Lock()
	class := run.class
	run.mu.Unlock()
	run.measure("class.provisioner", class.provisioner)
	run.measure("class.binding-mode", class.bindingMode)
	run.measure("class.reclaim-policy", class.reclaimPolicy)

	table, err := kubectlUntilItAnswers(ctx, "the mount table of the pod of the application to be read",
		"-n", run.namespace, "exec", appPodName, "--", "cat", "/proc/self/mountinfo")
	if err != nil {
		return err
	}
	filesystem, err := facts.FilesystemType(table, appMount)
	if err != nil {
		return fail("%v", err)
	}
	run.measure("volume.filesystem-type", filesystem)
	return nil
}

// volumeReady makes the Treebind on the claim and waits for VolumeReady. True is a pass. A refusal that holds for refusalGrace is a
// failure with the reason of the agent, and the checks that need the volume are skipped as refused. An operator that does not give
// the condition says nothing of the volume, so the run does not run to the end.
func volumeReady(ctx context.Context) error {
	if _, err := kubectlStdin(ctx, treebindManifest(), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("make the Treebind: %w", err)
	}
	var refusedSince time.Time
	var refusal *checkFailure
	// The conditions of the last look that the cluster answered, to tell at the end of the wait whose it was.
	var ready, volume string
	answered := false
	err := waitFor(ctx, "VolumeReady of the Treebind to be True", 5*time.Minute, func(ctx context.Context) (bool, string, error) {
		// One read, so that Ready and VolumeReady are those of one moment.
		output, err := get(ctx, run.namespace, "treebind/"+treebindName,
			`{.status.conditions[?(@.type=="Ready")].status}{"|"}`+conditionPath("VolumeReady"))
		if err != nil {
			return false, err.Error(), nil
		}
		var of string
		ready, of, _ = strings.Cut(output, "|")
		status, reason, message := condition(of)
		volume, answered = status, true
		if fault := facts.OperatorFault(ready, volume, false); fault != "" {
			return false, "", errors.New(fault)
		}
		state, agent := facts.VolumeStateOf(status, reason)
		seen := fmt.Sprintf("VolumeReady is %s with the reason %s", orNone(status), orNone(reason))
		switch state {
		case facts.VolumeIsReady:
			return true, seen, nil
		case facts.VolumeIsRefused:
			if refusedSince.IsZero() {
				refusedSince = time.Now()
			}
			if time.Since(refusedSince) >= scaled(refusalGrace) {
				refusal = &checkFailure{refusal: agent, reason: fmt.Sprintf("the sync agent refused the volume: %s. %s", agent, message)}
				return true, seen, nil
			}
		default:
			refusedSince = time.Time{}
		}
		return false, seen, nil
	})
	if err != nil {
		var timeout *checkFailure
		if errors.As(err, &timeout) && answered {
			if fault := facts.OperatorFault(ready, volume, true); fault != "" {
				return errors.New(fault)
			}
		}
		return explain(err, podDiagnosis)
	}
	if refusal != nil {
		return refusal
	}
	return nil
}

// agentProbe records what the sync agent said it measured of the volume, which it logs before it says that the volume is ready. It
// decides nothing. A log with no such line skips the check: the agent measured nothing, or is of a release that does not measure.
func agentProbe(ctx context.Context) error {
	logs, err := kubectlUntilItAnswers(ctx, "the log of the sync pod to be read",
		"-n", run.namespace, "logs", syncPodName, "-c", agentContainer)
	if err != nil {
		return err
	}
	measured, ok := facts.VolumeProbe(logs)
	if !ok {
		return report.Skip("the log of the sync pod has no line of what the agent measured of the volume: it measured nothing, or " +
			"it is of 0.0.1-alpha.8 or before, which does not measure")
	}
	run.measure(checks.VolumeProbeMeasure, measured)
	return nil
}

// conditionPath is the jsonpath that reads the status, the reason and the message of a condition of a Treebind.
func conditionPath(conditionType string) string {
	where := `.status.conditions[?(@.type=="` + conditionType + `")]`
	return "{" + where + `.status}{"|"}{` + where + `.reason}{"|"}{` + where + `.message}`
}

// condition splits what conditionPath read. A message may hold a bar, so it is what is left after the second.
func condition(output string) (status, reason, message string) {
	fields := strings.SplitN(output, "|", 3)
	for len(fields) < 3 {
		fields = append(fields, "")
	}
	return fields[0], fields[1], fields[2]
}

// explain adds to the failure of a wait what the cluster says of the object that it waited for, which is read once, when the wait
// has ended, and not at each look. Any other error is returned as it is.
func explain(err error, describe func(context.Context) string) error {
	var failure *checkFailure
	if !errors.As(err, &failure) {
		return err
	}
	// The wait may have ended with the time of its check, so what is read now has a time of its own.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if text := describe(ctx); text != "" {
		return &checkFailure{reason: failure.reason + "; " + text, refusal: failure.refusal}
	}
	return err
}

func orNone(text string) string {
	if text == "" {
		return "(none)"
	}
	return text
}

// podDiagnosis says how the sync pod of the Treebind is, to tell why a wait for the volume goes on: it is not scheduled, its volume
// does not mount, or its image is not pulled.
func podDiagnosis(ctx context.Context) string {
	output, err := get(ctx, run.namespace, "pod/"+syncPodName,
		`{.status.phase}{"|"}{.status.containerStatuses[0].state.waiting.reason}`)
	if err != nil {
		return "the sync pod is not there yet"
	}
	phase, waiting, _ := strings.Cut(output, "|")
	text := "the sync pod is " + phase
	if waiting != "" {
		text += " (" + waiting + ")"
	}
	if event := lastEvent(ctx, "Pod", syncPodName); event != "" {
		text += "; " + event
	}
	return text
}
