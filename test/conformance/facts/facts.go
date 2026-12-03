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

// Package facts holds what the storage conformance suite (test/conformance) decides from text: what a person asks for in the
// environment, what the mount table of a pod says, what the VolumeReady condition of a Treebind says, and what an image
// reference names. It has no build tag and needs no cluster, so that `make test` holds each decision.
package facts

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// The access modes that a run can use. The other two of the issue template, ReadWriteOncePod and ReadOnlyMany, are claims that
// the operator makes no sync pod for, so a run with one would only show that.
const (
	ReadWriteOnce = "ReadWriteOnce"
	ReadWriteMany = "ReadWriteMany"
)

// Config is what a person asks of a run, in the environment of `make conformance`.
type Config struct {
	// StorageClass is the class to test.
	StorageClass string
	// AccessMode is the access mode of the claim that the run makes.
	AccessMode string
	// ReportDir is where report.json and report.md go, as an absolute path.
	ReportDir string
	// Keep leaves what the run made in the cluster, for a person to look at.
	Keep bool
	// TimeoutScale multiplies every wait of the run, for a class that is slow or a run that has to fail quickly.
	TimeoutScale float64
}

// DefaultReportDir is where the report goes when REPORT_DIR is not set, relative to the directory of the repository.
const DefaultReportDir = "conformance-report"

// RunLabel is the label that every namespace of a run has, with the id of the run as its value. A run that was killed leaves its
// namespaces, and they are found and removed by it (docs/conformance.md).
const RunLabel = "treebind.example.org/conformance-run"

// ConfigFromEnv reads the configuration of a run. get is os.Getenv; base is the directory of the repository, which a relative
// REPORT_DIR is relative to, because the person who ran make is in it and the tests are not.
func ConfigFromEnv(get func(string) string, base string) (Config, error) {
	config := Config{
		StorageClass: strings.TrimSpace(get("STORAGE_CLASS")), AccessMode: strings.TrimSpace(get("ACCESS_MODE")),
		ReportDir: ReportDirOf(get, base), TimeoutScale: 1,
	}
	if config.StorageClass == "" {
		return Config{}, fmt.Errorf("STORAGE_CLASS is not set: name the storage class to test, as in make conformance STORAGE_CLASS=standard")
	}
	switch config.AccessMode {
	case "":
		config.AccessMode = ReadWriteOnce
	case ReadWriteOnce, ReadWriteMany:
	case "ReadWriteOncePod":
		return Config{}, fmt.Errorf("ACCESS_MODE=ReadWriteOncePod is not tested: only one pod can use such a claim, so the sync pod and " +
			"the application cannot both, and the operator makes no sync pod for it (docs/storage-support.md#readwriteoncepod). " +
			"Use ReadWriteOnce or ReadWriteMany")
	case "ReadOnlyMany":
		return Config{}, fmt.Errorf("ACCESS_MODE=ReadOnlyMany is not tested: the sync agent writes to the volume, and the operator makes " +
			"no sync pod for a claim that asks only for it (docs/storage-support.md#storage-that-is-refused). " +
			"Use ReadWriteOnce or ReadWriteMany")
	default:
		return Config{}, fmt.Errorf("ACCESS_MODE=%s is not an access mode that the suite uses: use ReadWriteOnce (the default) or ReadWriteMany", config.AccessMode)
	}
	switch keep := strings.TrimSpace(get("KEEP")); keep {
	case "", "0":
	case "1":
		config.Keep = true
	default:
		return Config{}, fmt.Errorf("KEEP=%s is not understood: set it to 1 to keep what the run made, or leave it out", keep)
	}
	if scale := strings.TrimSpace(get("TIMEOUT_SCALE")); scale != "" {
		value, err := strconv.ParseFloat(scale, 64)
		if err != nil || value <= 0 || value > 100 {
			return Config{}, fmt.Errorf("TIMEOUT_SCALE=%s is not a number above 0 and up to 100: it multiplies every wait of the run", scale)
		}
		config.TimeoutScale = value
	}
	return config, nil
}

// FilesystemType is the type of the file system that is mounted at the path, from the contents of /proc/self/mountinfo. A mount
// that was made over another comes later in the table and is the one that holds the files, so the last line for the path counts.
// Nothing else of the line is returned: the source of a mount can be the name of a server.
func FilesystemType(mountinfo, mountPath string) (string, error) {
	found := ""
	for line := range strings.Lines(mountinfo) {
		fields := strings.Fields(line)
		// The fields before the separator are the id, the parent, the device, the root, the mount point and the options, then
		// the optional fields, and after the separator "-" the type, the source and the options of the super block.
		separator := slices.Index(fields, "-")
		if separator < 6 || separator+1 >= len(fields) {
			continue
		}
		if fields[4] == mountPath {
			found = fields[separator+1]
		}
	}
	if found == "" {
		return "", fmt.Errorf("the mount table of the pod has no mount at %s", mountPath)
	}
	return found, nil
}

// VolumeState is what the VolumeReady condition of a Treebind says of the volume.
type VolumeState string

const (
	// VolumeIsReady means the agent went past its checks of the volume: the claim lets it write, and the volume holds a checkout.
	VolumeIsReady VolumeState = "ready"
	// VolumeIsRefused means the agent, or the operator for a claim that the sync pod cannot use, said that the volume cannot hold a
	// checkout, with a reason that is the volume's.
	VolumeIsRefused VolumeState = "refused"
	// VolumeIsPending means the condition does not say yet: it is Unknown, it is not there, or it is False for a reason that is
	// not the volume's and that the next poll of the operator can change.
	VolumeIsPending VolumeState = "pending"
)

// volumeRefusals are the reasons of VolumeReady False that say the volume is not one that can hold a checkout: those of the
// checks that the agent makes of it (docs/storage-support.md#storage-that-is-refused, ADR 0057). A False with another reason is the
// claim: not found yet, or an access mode that the suite does not use.
var volumeRefusals = []string{
	treebindv1alpha1.ReasonMountPathInvalid, treebindv1alpha1.ReasonNotMounted, treebindv1alpha1.ReasonObjectStoreVolume,
	treebindv1alpha1.ReasonNotWritable, treebindv1alpha1.ReasonReadOnlyVolume, treebindv1alpha1.ReasonWriteFailed,
	treebindv1alpha1.ReasonInsufficientSpace, treebindv1alpha1.ReasonGitDirUnsafe, treebindv1alpha1.ReasonNoExclusiveCreate,
	treebindv1alpha1.ReasonNoAtomicRename, treebindv1alpha1.ReasonTimedOut,
}

// VolumeStateOf reads the VolumeReady condition: its status (True, False, Unknown, or empty when it is not there) and its reason.
// For a refusal it returns the reason of the agent.
func VolumeStateOf(status, reason string) (VolumeState, string) {
	switch {
	case status == "True":
		return VolumeIsReady, ""
	case status == "False" && slices.Contains(volumeRefusals, reason):
		return VolumeIsRefused, reason
	}
	return VolumeIsPending, ""
}

// OperatorFault says why a Treebind without VolumeReady tells of the operator and nothing of the volume, and is empty when it
// does not. ready is the status of the condition Ready in the same read, empty when that one is not there either, and over says
// that the wait for VolumeReady has ended. The operator writes both in one update, so Ready without VolumeReady is an operator
// that does not have the condition. A Treebind with neither is the operator's only once the wait is over: before that, it may not
// have looked yet.
func OperatorFault(ready, volume string, over bool) string {
	const where = " (docs/conformance.md#on-your-own-cluster)"
	switch {
	case volume != "":
		return ""
	case ready != "":
		return "the operator wrote Ready on the Treebind and no VolumeReady: it is older than the suite. Install a release newer " +
			"than 0.0.1-alpha.6 and run the suite of that release" + where
	case over:
		return "the operator wrote no condition on the Treebind: it does not serve the namespace of the run, as one that " +
			"rbac.namespaced limits, or it is not at work. Its log says which" + where
	}
	return ""
}

// ImageVersion is the version that an image reference names: its tag, or its digest when it has none. A reference with both, as
// ko and the release give, is named by the tag, which a person can read.
func ImageVersion(reference string) string {
	name, digest, hasDigest := strings.Cut(reference, "@")
	// The port of a registry is a colon in the part before the last slash, and is not a tag.
	if slash := strings.LastIndex(name, "/"); strings.Contains(name[slash+1:], ":") {
		_, tag, _ := strings.Cut(name[slash+1:], ":")
		return tag
	}
	if hasDigest {
		return digest
	}
	return "latest"
}

// Ending is what the error that a check ends with means.
type Ending string

const (
	// NotAnEnding is an error that is not the end of the context: the check failed for another reason, or did not fail.
	NotAnEnding Ending = ""
	// RunInterrupted means the run was interrupted, or ended by its own timeout, while the check ran. It is nothing that the class
	// did, so the check is not failed for it.
	RunInterrupted Ending = "interrupted"
	// CheckTimedOut means the check had its time and ran out of it, and the run was not interrupted.
	CheckTimedOut Ending = "timed out"
)

// EndOf says what the error that a check ended with means. interrupted is whether the context of the run was done when the check
// ended, which is read after the check has returned and not before. A context that is cancelled is always the run's, because the
// context of a check is cancelled only by its parent, and one that ran out of time is the check's own unless the run's was done as well.
func EndOf(err error, interrupted bool) Ending {
	switch {
	case errors.Is(err, context.Canceled):
		return RunInterrupted
	case errors.Is(err, context.DeadlineExceeded) && interrupted:
		return RunInterrupted
	case errors.Is(err, context.DeadlineExceeded):
		return CheckTimedOut
	}
	return NotAnEnding
}

// ReportDirOf is where the report goes, which does not depend on the rest of the configuration: a run whose configuration is wrong
// has a report too, and it says so there.
func ReportDirOf(get func(string) string, base string) string {
	dir := strings.TrimSpace(get("REPORT_DIR"))
	if dir == "" {
		dir = DefaultReportDir
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(base, dir)
	}
	return dir
}
