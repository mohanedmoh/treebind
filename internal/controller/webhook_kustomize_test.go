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
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// These tests run kustomize on what a user builds: config/default, and the overlay of the end-to-end suite that adds the
// component of the webhook. The component repeats two names in the settings of the operator and in its role, and takes
// the namespace of the operator from its Deployment, which no test of a file on its own can show to be so. They run when
// KUSTOMIZE_BIN names a kustomize, which the chart job of CI sets, and skip without it.

const (
	kustomizeBinVariable = "KUSTOMIZE_BIN"
	configDefault        = "default"
)

// kustomizeBuild builds the directory of the repository with the kustomize of KUSTOMIZE_BIN.
func kustomizeBuild(t *testing.T, directory ...string) string {
	t.Helper()
	return kustomizeBuildAt(t, filepath.Join(append([]string{"..", ".."}, directory...)...))
}

// kustomizeBuildAt builds a directory.
func kustomizeBuildAt(t *testing.T, directory string) string {
	t.Helper()
	bin := os.Getenv(kustomizeBinVariable)
	if bin == "" {
		t.Skip(kustomizeBinVariable + " is not set, so this test does not run kustomize; the chart job of CI sets it")
	}
	cmd := exec.Command(bin, "build", directory)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		t.Fatalf("kustomize build %s: %v\n%s", directory, err, errs.String())
	}
	return out.String()
}

// checkTheBuildNamesWhatTheOperatorIsTold reads what a build made for the webhook, and holds the names that the operator is
// told, the names that its role is for, and the namespace of the operator to be the ones of the objects that were made.
func checkTheBuildNamesWhatTheOperatorIsTold(t *testing.T, output, namespace string) {
	t.Helper()
	objects, all := webhookObjectsIn(t, output)
	if objects.configuration.Name == "" || objects.service.Name == "" || objects.role.Name == "" ||
		objects.binding.Name == "" || objects.policy.Name == "" || objects.deployment.Name == "" {
		t.Fatalf("the build did not make the configuration, the Service, the role, its binding, the policy and the Deployment: %v", all)
	}
	if objects.deployment.Namespace != namespace {
		t.Fatalf("the Deployment of the operator is in %s, want %s", objects.deployment.Namespace, namespace)
	}
	manager := container(t, "the Deployment of the operator", objects.deployment.Spec.Template.Spec.Containers)
	for name, want := range map[string]string{
		webhookEnvEnabled: envTrue, webhookEnvService: objects.service.Name, webhookEnvConfig: objects.configuration.Name,
	} {
		if got, _ := envValue(manager.Env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	checkTheConfigurationCallsTheWebhookOfTheOperator(t, objects.configuration)
	checkTheRoleIsForTheOneConfiguration(t, objects.role, objects.configuration.Name)
	checkThePolicyOpensOnlyTheWebhookPort(t, objects.policy, nil)

	webhook := objects.configuration.Webhooks[0]
	if got := webhook.ClientConfig.Service; got.Name != objects.service.Name || got.Namespace != namespace {
		t.Errorf("the configuration calls %s/%s, want the Service %s/%s", got.Namespace, got.Name, namespace, objects.service.Name)
	}
	if values := webhook.NamespaceSelector.MatchExpressions[0].Values; !slices.Contains(values, namespace) {
		t.Errorf("the namespaces that are left out are %v, want the one of the operator, %s", values, namespace)
	}
	if objects.service.Namespace != namespace || objects.policy.Namespace != namespace {
		t.Errorf("the Service is in %s and the policy in %s, want the namespace of the operator, %s",
			objects.service.Namespace, objects.policy.Namespace, namespace)
	}
	if objects.binding.RoleRef.Name != objects.role.Name || len(objects.binding.Subjects) != 1 ||
		objects.binding.Subjects[0].Kind != rbacv1.ServiceAccountKind ||
		objects.binding.Subjects[0].Name != objects.deployment.Spec.Template.Spec.ServiceAccountName ||
		objects.binding.Subjects[0].Namespace != namespace {
		t.Errorf("the binding is %+v, want the role %s for the service account of the operator in %s",
			objects.binding, objects.role.Name, namespace)
	}
}

func TestRealKustomizeOverlayOfTheWebhookNamesWhatTheOperatorIsTold(t *testing.T) {
	checkTheBuildNamesWhatTheOperatorIsTold(t, kustomizeBuild(t, "test", "e2e", "testdata", webhookComponent), "treebind-system")
}

// The namespace of config/default is the one place that a user changes, and the Service, the policy, the configuration and
// what it leaves out all follow it.
func TestRealKustomizeWebhookFollowsTheNamespaceOfConfigDefault(t *testing.T) {
	const namespace = "tb-ops"
	root := t.TempDir()
	if err := os.CopyFS(filepath.Join(root, dirConfig), os.DirFS(filepath.Join("..", "..", dirConfig))); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, dirConfig, configDefault, "kustomization.yaml")
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "namespace: treebind-system\n", "namespace: "+namespace+"\n", 1)
	if changed == string(data) {
		t.Fatal("config/default has no namespace of treebind-system to change")
	}
	if err := os.WriteFile(base, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(root, "overlay")
	if err := os.Mkdir(overlay, 0o700); err != nil {
		t.Fatal(err)
	}
	kustomization := "resources:\n- ../config/default\ncomponents:\n- ../config/components/" + webhookComponent + "\n"
	if err := os.WriteFile(filepath.Join(overlay, "kustomization.yaml"), []byte(kustomization), 0o600); err != nil {
		t.Fatal(err)
	}

	checkTheBuildNamesWhatTheOperatorIsTold(t, kustomizeBuildAt(t, overlay), namespace)
}

// Without the component, config/default and config/network-policy make nothing for the webhook: no Service, no
// configuration, no role, no policy that opens its port, and the operator is not told to serve one.
func TestRealKustomizeMakesNothingForTheWebhookWithoutTheComponent(t *testing.T) {
	for _, directory := range []string{configDefault, "network-policy"} {
		t.Run(directory, func(t *testing.T) {
			output := kustomizeBuild(t, dirConfig, directory)
			objects, all := webhookObjectsIn(t, output)

			for _, made := range all {
				if strings.Contains(strings.ToLower(made), "webhook") {
					t.Errorf("config/%s made %s, which belongs to the component of the webhook", directory, made)
				}
			}
			if objects.configuration.Name != "" || strings.Contains(output, webhookEnvEnabled) {
				t.Errorf("config/%s makes a webhook or tells the operator to serve one", directory)
			}
		})
	}
}
