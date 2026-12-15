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

package controller

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

func TestTheAgentIsToldTheLimitOfAFileOnlyWhenItIsNotTheDefault(t *testing.T) {
	// leaveOut at 100 MiB is the default of the CRD and of the agent, so it is not passed: a pod template that never had the
	// variables is not changed, and its pod is not replaced (docs/adr/0073).
	defaulted := int32(agentconfig.DefaultLargeFileMiB)
	for name, c := range map[string]*treebindv1alpha1.CommitSpec{
		"without a commit section":     nil,
		"with an empty commit":         {},
		"an empty large files":         {LargeFiles: &treebindv1alpha1.LargeFilesSpec{}},
		"the defaults, filled in":      {LargeFiles: &treebindv1alpha1.LargeFilesSpec{Mode: treebindv1alpha1.LargeFilesLeaveOut, MaxMiB: &defaulted}},
		"a secret scan at its default": {SecretScan: &treebindv1alpha1.SecretScanSpec{Mode: treebindv1alpha1.SecretScanLeaveOut}},
	} {
		t.Run(name, func(t *testing.T) {
			treebind := newTreebind(testTreebindName)
			treebind.Spec.Commit = c

			config, env, err := agentConfigOf(t, treebind)

			if err != nil {
				t.Fatal(err)
			}
			for _, variable := range []string{agentconfig.EnvCommitLargeFiles, agentconfig.EnvCommitMaxFileMiB} {
				if value, set := env[variable]; set {
					t.Errorf("%s is %q, want it left out for the default", variable, value)
				}
			}
			if config.LargeFiles != agentconfig.LargeFilesLeaveOut || config.MaxFileMiB != 100 {
				t.Errorf("the agent reads %q and %d MiB, want leaveOut and 100", config.LargeFiles, config.MaxFileMiB)
			}
		})
	}

	disabled := newTreebind(testTreebindName)
	disabled.Spec.Commit = &treebindv1alpha1.CommitSpec{LargeFiles: &treebindv1alpha1.LargeFilesSpec{Mode: treebindv1alpha1.LargeFilesDisabled}}
	config, env, err := agentConfigOf(t, disabled)
	if err != nil || env[agentconfig.EnvCommitLargeFiles] != "disabled" || config.LargeFiles != agentconfig.LargeFilesDisabled {
		t.Errorf("TREEBIND_COMMIT_LARGE_FILES = %q and the agent reads %q, %v, want disabled", env[agentconfig.EnvCommitLargeFiles], config.LargeFiles, err)
	}
	if _, set := env[agentconfig.EnvCommitMaxFileMiB]; set {
		t.Errorf("%s is set for a Treebind that did not give a limit", agentconfig.EnvCommitMaxFileMiB)
	}

	limit := int32(250)
	sized := newTreebind(testTreebindName)
	sized.Spec.Commit = &treebindv1alpha1.CommitSpec{LargeFiles: &treebindv1alpha1.LargeFilesSpec{MaxMiB: &limit}}
	config, env, err = agentConfigOf(t, sized)
	if err != nil || env[agentconfig.EnvCommitMaxFileMiB] != "250" || config.MaxFileMiB != 250 || config.LargeFiles != agentconfig.LargeFilesLeaveOut {
		t.Errorf("TREEBIND_COMMIT_MAX_FILE_MIB = %q and the agent reads %d, %q, %v, want 250 and leaveOut",
			env[agentconfig.EnvCommitMaxFileMiB], config.MaxFileMiB, config.LargeFiles, err)
	}
}

func TestTheAgentLimitsAFileByDefaultAsTheCRDDoes(t *testing.T) {
	if agentconfig.DefaultLargeFiles != string(treebindv1alpha1.LargeFilesLeaveOut) ||
		agentconfig.LargeFilesDisabled != string(treebindv1alpha1.LargeFilesDisabled) {
		t.Errorf("the agent has %q and %q, the API %q and %q", agentconfig.DefaultLargeFiles, agentconfig.LargeFilesDisabled,
			treebindv1alpha1.LargeFilesLeaveOut, treebindv1alpha1.LargeFilesDisabled)
	}
	if treebindv1alpha1.ReasonFileTooLarge != "FileTooLarge" {
		t.Errorf("the reason is %q", treebindv1alpha1.ReasonFileTooLarge)
	}
}

var _ = Describe("commit.largeFiles", func() {
	ctx := context.Background()

	create := func(name string, set func(object map[string]any)) error {
		object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newTreebind(name))
		Expect(err).NotTo(HaveOccurred())
		set(object)
		treebind := &unstructured.Unstructured{Object: object}
		treebind.SetGroupVersionKind(treebindv1alpha1.GroupVersion.WithKind("Treebind"))
		return k8sClient.Create(ctx, treebind, client.DryRunAll)
	}

	It("fills in leaveOut and 100", func() {
		treebind := newTreebind("large-files-default")
		treebind.Spec.Commit = &treebindv1alpha1.CommitSpec{LargeFiles: &treebindv1alpha1.LargeFilesSpec{}}
		Expect(k8sClient.Create(ctx, treebind, client.DryRunAll)).To(Succeed())
		Expect(string(treebind.Spec.Commit.LargeFiles.Mode)).To(Equal(agentconfig.DefaultLargeFiles))
		Expect(treebind.Spec.Commit.LargeFiles.MaxMiB).To(HaveValue(BeEquivalentTo(agentconfig.DefaultLargeFileMiB)))
	})

	It("takes only the modes that the agent takes", func() {
		for i, mode := range []string{agentconfig.LargeFilesLeaveOut, agentconfig.LargeFilesDisabled, "warn", "Disabled", "off", ""} {
			err := create(fmt.Sprintf("large-files-mode-%d", i), func(object map[string]any) {
				Expect(unstructured.SetNestedField(object, mode, "spec", "commit", "largeFiles", "mode")).To(Succeed())
			})
			Expect(err == nil).To(Equal(agentconfig.CheckLargeFiles(mode) == nil), "mode %q: %v", mode, err)
		}
	})

	It("takes the sizes that the agent takes", func() {
		for i, mib := range []int64{-1, 0, 1, 2, 100, 1023, 1024, 1025, 100000} {
			err := create(fmt.Sprintf("large-files-size-%d", i), func(object map[string]any) {
				Expect(unstructured.SetNestedField(object, mib, "spec", "commit", "largeFiles", "maxMiB")).To(Succeed())
			})
			_, agentErr := agentconfig.CheckMaxFileMiB(strconv.FormatInt(mib, 10))
			Expect(err == nil).To(Equal(agentErr == nil), "%d MiB: API %v, agent %v", mib, err, agentErr)
		}
	})
})

// The reasons that the operator knows of the files that are left out are the ones that the agent reports.
func TestTheReasonOfAFileThatIsTooLargeIsTheOneThatTheAgentReports(t *testing.T) {
	found := false
	for _, reason := range leftOutReasons {
		if reason.reason == treebindv1alpha1.ReasonFileTooLarge {
			found = reason.reported == "FileTooLarge" && reflect.ValueOf(reason.says).IsValid()
		}
	}
	if !found {
		t.Errorf("leftOutReasons has no entry that turns the report of FileTooLarge into the reason of the condition")
	}
}
