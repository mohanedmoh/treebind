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

package facts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The words that the tests repeat.
const (
	envClass         = "STORAGE_CLASS"
	envMode          = "ACCESS_MODE"
	envScale         = "TIMEOUT_SCALE"
	defaultReports   = "/repo/conformance-report"
	dataPath         = "/data"
	noMountAtData    = "no mount at /data"
	conditionFalse   = "False"
	refusalRename    = "NoAtomicRename"
	classStandard    = "standard"
	envKeep          = "KEEP"
	envReportDir     = "REPORT_DIR"
	modeReadOnlyMany = "ReadOnlyMany"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestConfigFromEnvTakesWhatMakeConformanceGives(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want Config
	}{
		"the class alone": {
			map[string]string{envClass: classStandard},
			Config{StorageClass: classStandard, AccessMode: ReadWriteOnce, ReportDir: defaultReports, TimeoutScale: 1},
		},
		"ReadWriteMany, a report directory of its own, and KEEP": {
			map[string]string{envClass: "efs-sc", envMode: ReadWriteMany, envReportDir: "out/here", envKeep: "1"},
			Config{StorageClass: "efs-sc", AccessMode: ReadWriteMany, ReportDir: "/repo/out/here", Keep: true, TimeoutScale: 1},
		},
		"an absolute report directory is kept": {
			map[string]string{envClass: "c", envReportDir: "/tmp/report"},
			Config{StorageClass: "c", AccessMode: ReadWriteOnce, ReportDir: "/tmp/report", TimeoutScale: 1},
		},
		"spaces around the values go": {
			map[string]string{envClass: " standard ", envMode: " ReadWriteMany ", envKeep: " 0 "},
			Config{StorageClass: classStandard, AccessMode: ReadWriteMany, ReportDir: defaultReports, TimeoutScale: 1},
		},
		"a scale of the waits": {
			map[string]string{envClass: "c", envScale: "0.25"},
			Config{StorageClass: "c", AccessMode: ReadWriteOnce, ReportDir: defaultReports, TimeoutScale: 0.25},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ConfigFromEnv(env(tc.env), "/repo")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("config %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestConfigFromEnvRefusesWhatItCannotRunWithAndSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"no class":                     {map[string]string{}, "STORAGE_CLASS is not set"},
		"a class of spaces":            {map[string]string{envClass: "  "}, "STORAGE_CLASS is not set"},
		"ReadWriteOncePod":             {map[string]string{envClass: "c", envMode: "ReadWriteOncePod"}, "makes no sync pod for it"},
		modeReadOnlyMany:               {map[string]string{envClass: "c", envMode: modeReadOnlyMany}, "writes to the volume"},
		"a mode that is none":          {map[string]string{envClass: "c", envMode: "RWX"}, "is not an access mode"},
		"a mode of another case":       {map[string]string{envClass: "c", envMode: "readwriteonce"}, "is not an access mode"},
		"KEEP that is not 1":           {map[string]string{envClass: "c", envKeep: "yes"}, "KEEP=yes"},
		"a scale that is not a number": {map[string]string{envClass: "c", envScale: "fast"}, "TIMEOUT_SCALE=fast"},
		"a scale of zero":              {map[string]string{envClass: "c", envScale: "0"}, "TIMEOUT_SCALE=0"},
		"a negative scale":             {map[string]string{envClass: "c", envScale: "-1"}, "TIMEOUT_SCALE=-1"},
		"a scale that is too large":    {map[string]string{envClass: "c", envScale: "101"}, "TIMEOUT_SCALE=101"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ConfigFromEnv(env(tc.env), "/repo")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one that says %q", err, tc.want)
			}
		})
	}
}

// mountTable is the start of /proc/self/mountinfo of a pod that mounts a claim at /data with a subPath, as the kubelet makes it.
const mountTable = `1815 1790 0:60 / / rw,relatime - overlay overlay rw,lowerdir=/x
1816 1815 0:63 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
1823 1815 253:0 /var/lib/volumes/pvc-1_ns_claim/dashboards /data rw,relatime shared:5 - ext4 /dev/mapper/vg-root rw
1824 1815 253:0 /etc/hostname /etc/hostname rw,relatime - ext4 /dev/mapper/vg-root rw
`

func TestFilesystemTypeIsTheTypeOfTheMountAtThePath(t *testing.T) {
	for name, tc := range map[string]struct {
		table, path, want string
		wantErr           string
	}{
		"a claim with an optional field":     {mountTable, dataPath, "ext4", ""},
		"the root":                           {mountTable, "/", "overlay", ""},
		"a path that is not a mount":         {mountTable, "/data/sub", "", "no mount at /data/sub"},
		"a prefix of a mount":                {mountTable, "/dat", "", "no mount at /dat"},
		"an empty table":                     {"", dataPath, "", noMountAtData},
		"a line that is not a mount line":    {"garbage\n- -\n1 2 3 4 /data - ext4\n", dataPath, "", noMountAtData},
		"a network file system":              {"9 1 0:50 / /data rw,relatime shared:3 - nfs4 nfs.example.com:/export rw,vers=4.1\n", dataPath, "nfs4", ""},
		"a fuse type with a subtype":         {"9 1 0:50 / /data rw - fuse.s3fs s3fs rw\n", dataPath, "fuse.s3fs", ""},
		"a line with no type after the dash": {"9 1 0:50 / /data rw -\n", dataPath, "", noMountAtData},
		"the last mount over a path counts": {
			"9 1 0:50 / /data rw - ext4 /dev/a rw\n10 1 0:51 / /data rw - xfs /dev/b rw\n", dataPath, "xfs", "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := FilesystemType(tc.table, tc.path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error %v, want one that says %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("FilesystemType = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestFilesystemTypeDoesNotReturnTheSourceOfTheMount(t *testing.T) {
	got, err := FilesystemType("9 1 0:50 / /data rw - nfs4 nfs.example.com:/export rw\n", dataPath)
	if err != nil || strings.Contains(got, "example.com") || strings.Contains(got, "export") {
		t.Errorf("FilesystemType = %q, %v: the source of a mount can be the name of a server", got, err)
	}
}

func TestVolumeStateOfReadsTheConditionOfVolumeReady(t *testing.T) {
	for name, tc := range map[string]struct {
		status, reason string
		want           VolumeState
		wantRefusal    string
	}{
		"True is ready":                                            {"True", "VolumeChecked", VolumeIsReady, ""},
		"True with any reason is ready":                            {"True", "", VolumeIsReady, ""},
		"a refusal for the exclusive create":                       {conditionFalse, "NoExclusiveCreate", VolumeIsRefused, "NoExclusiveCreate"},
		"a refusal for the rename":                                 {conditionFalse, refusalRename, VolumeIsRefused, refusalRename},
		"an object store":                                          {conditionFalse, "ObjectStoreVolume", VolumeIsRefused, "ObjectStoreVolume"},
		"a volume that cannot be written":                          {conditionFalse, "NotWritable", VolumeIsRefused, "NotWritable"},
		"a volume that is read only":                               {conditionFalse, "ReadOnlyVolume", VolumeIsRefused, "ReadOnlyVolume"},
		"a volume that is not mounted":                             {conditionFalse, "NotMounted", VolumeIsRefused, "NotMounted"},
		"a volume that did not answer":                             {conditionFalse, "TimedOut", VolumeIsRefused, "TimedOut"},
		"a claim that is not found yet":                            {conditionFalse, "ClaimNotFound", VolumeIsPending, ""},
		"a claim that asks for a mode that the suite does not use": {conditionFalse, "ReadOnlyClaim", VolumeIsPending, ""},
		"Unknown while the agent has not said":                     {"Unknown", "AwaitingAgentReport", VolumeIsPending, ""},
		"Unknown with a reason of a refusal":                       {"Unknown", refusalRename, VolumeIsPending, ""},
		"no condition":                                             {"", "", VolumeIsPending, ""},
		"a status that is none":                                    {"Maybe", refusalRename, VolumeIsPending, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, refusal := VolumeStateOf(tc.status, tc.reason)
			if got != tc.want || refusal != tc.wantRefusal {
				t.Errorf("VolumeStateOf(%q, %q) = %q, %q, want %q, %q", tc.status, tc.reason, got, refusal, tc.want, tc.wantRefusal)
			}
		})
	}
}

func TestOperatorFaultIsOfAnOperatorWithoutVolumeReadyOrWithoutAWord(t *testing.T) {
	for name, tc := range map[string]struct {
		ready, volume string
		over          bool
		want          string
	}{
		"Ready and no VolumeReady is an old operator":    {ready: conditionFalse, want: "it is older than the suite"},
		"the same once the wait is over":                 {ready: statusTrue, over: true, want: "it is older than the suite"},
		"no condition yet may still come":                {},
		"no condition once the wait is over":             {over: true, want: "wrote no condition"},
		"VolumeReady that waits is the volume's to tell": {ready: conditionFalse, volume: statusUnknown, over: true},
		"VolumeReady False is the volume's to tell":      {ready: conditionFalse, volume: conditionFalse},
		"VolumeReady without Ready":                      {volume: statusTrue, over: true},
	} {
		t.Run(name, func(t *testing.T) {
			got := OperatorFault(tc.ready, tc.volume, tc.over)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("OperatorFault(%q, %q, %t) = %q, want one that has %q", tc.ready, tc.volume, tc.over, got, tc.want)
			}
		})
	}
}

func TestImageVersionIsTheTagOrTheDigest(t *testing.T) {
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for reference, want := range map[string]string{
		"ghcr.io/mohanedmoh/treebind-operator:v0.0.1-alpha.6":                  "v0.0.1-alpha.6",
		"ghcr.io/mohanedmoh/treebind-operator:v0.0.1-alpha.6@" + digest:        "v0.0.1-alpha.6",
		"ghcr.io/mohanedmoh/treebind-operator@" + digest:                       digest,
		"kind.local/operator:228ba3ef16fe43e63b6d5debf9952a9d087a71b11b9faaaa": "228ba3ef16fe43e63b6d5debf9952a9d087a71b11b9faaaa",
		"localhost:5000/treebind/operator:dev":                                 "dev",
		"localhost:5000/treebind/operator@" + digest:                           digest,
		"localhost:5000/operator":                                              "latest",
		"operator":                                                             "latest",
		"operator:1.2":                                                         "1.2",
	} {
		if got := ImageVersion(reference); got != want {
			t.Errorf("ImageVersion(%q) = %q, want %q", reference, got, want)
		}
	}
}

func TestEndOfTellsAnInterruptFromACheckThatRanOutOfTime(t *testing.T) {
	for name, tc := range map[string]struct {
		err         error
		interrupted bool
		want        Ending
	}{
		"no error":                         {nil, false, NotAnEnding},
		"an error that is not the context": {errors.New("kubectl failed"), false, NotAnEnding},
		"an error that is not the context while the run is done": {errors.New("kubectl failed"), true, NotAnEnding},
		"a cancel is the run's":                                  {context.Canceled, false, RunInterrupted},
		"a cancel while the run is done":                         {context.Canceled, true, RunInterrupted},
		"a wrapped cancel":                                       {fmt.Errorf("exec: %w", context.Canceled), false, RunInterrupted},
		"a deadline of the check":                                {context.DeadlineExceeded, false, CheckTimedOut},
		"a wrapped deadline of the check":                        {fmt.Errorf("exec: %w", context.DeadlineExceeded), false, CheckTimedOut},
		"a deadline when the run is done":                        {context.DeadlineExceeded, true, RunInterrupted},
	} {
		t.Run(name, func(t *testing.T) {
			if got := EndOf(tc.err, tc.interrupted); got != tc.want {
				t.Errorf("EndOf(%v, %t) = %q, want %q", tc.err, tc.interrupted, got, tc.want)
			}
		})
	}
}

func TestReportDirOfDoesNotNeedTheRestOfTheConfiguration(t *testing.T) {
	// A run that is asked for nothing that it can run has a report in the directory that it was asked for.
	got := ReportDirOf(env(map[string]string{envReportDir: "out", "ACCESS_MODE": modeReadOnlyMany}), "/repo")
	if got != "/repo/out" {
		t.Errorf("ReportDirOf = %q, want /repo/out", got)
	}
	if got := ReportDirOf(env(nil), "/repo"); got != defaultReports {
		t.Errorf("ReportDirOf with nothing = %q, want %s", got, defaultReports)
	}
	if got := ReportDirOf(env(map[string]string{envReportDir: "/abs"}), "/repo"); got != "/abs" {
		t.Errorf("ReportDirOf with an absolute path = %q", got)
	}
}
