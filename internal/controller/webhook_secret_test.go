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
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	agentconfig "github.com/mohanedmoh/treebind/internal/agent/config"
)

const (
	testWebhookSecretName = "dashboards-webhook"
	testWebhookSecretKey  = "hook-token"
)

func webhookOf(provider treebindv1alpha1.WebhookProvider) *treebindv1alpha1.WebhookSpec {
	return &treebindv1alpha1.WebhookSpec{
		Provider:  provider,
		SecretRef: treebindv1alpha1.KeySelector{Name: testWebhookSecretName, Key: testWebhookSecretKey},
	}
}

// The agent is told which Git host signs the deliveries and where the secret is, and the secret is mounted as a directory that the
// kubelet updates, with the mode of the other secrets of the agent. The operator never reads the Secret (docs/adr/0087).
func TestTheAgentIsGivenTheWebhookOfItsGitHostAndItsSecretAsAFile(t *testing.T) {
	for _, provider := range []treebindv1alpha1.WebhookProvider{
		treebindv1alpha1.WebhookProviderGitHub, treebindv1alpha1.WebhookProviderGitLab, treebindv1alpha1.WebhookProviderGitea,
	} {
		treebind := newTreebind(testTreebindName)
		treebind.Spec.Repository.Webhook = webhookOf(provider)

		config, env, err := agentConfigOf(t, treebind)
		if err != nil {
			t.Fatalf("%s: the agent refuses the environment of its own pod: %v", provider, err)
		}
		if want := "/etc/treebind/webhook/" + testWebhookSecretKey; config.WebhookProvider != string(provider) || config.WebhookSecretFile != want ||
			env[agentconfig.EnvWebhookSecretFile] != want {
			t.Errorf("%s: the agent has %q and reads the secret from %q, want %q", provider, config.WebhookProvider, config.WebhookSecretFile, want)
		}
		container, pod := agentContainer(t, treebind)
		mode, optional := sshKeyFileMode, true
		// Optional: a Secret that is not there yet, or is mistyped, must not keep the pod from starting and the polls from running.
		volume := corev1.Volume{Name: webhookVolumeName, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  testWebhookSecretName,
			Items:       []corev1.KeyToPath{{Key: testWebhookSecretKey, Path: testWebhookSecretKey}},
			DefaultMode: &mode,
			Optional:    &optional,
		}}}
		if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return reflect.DeepEqual(v, volume) }) {
			t.Errorf("%s: volumes = %+v, want %+v among them", provider, pod.Volumes, volume)
		}
		// Without a subPath, so that the kubelet updates the file when the Secret changes.
		mount := corev1.VolumeMount{Name: webhookVolumeName, MountPath: "/etc/treebind/webhook", ReadOnly: true}
		if !slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, mount) }) {
			t.Errorf("%s: mounts = %+v, want %+v among them", provider, container.VolumeMounts, mount)
		}
	}
}

// A Treebind that takes no webhook has none of this, and the pod is as it was.
func TestATreebindWithNoWebhookHasNothingOfOneInItsPod(t *testing.T) {
	treebind := newTreebind(testTreebindName)

	config, env, err := agentConfigOf(t, treebind)
	if err != nil {
		t.Fatal(err)
	}
	if config.WebhookProvider != "" || env[agentconfig.EnvWebhookProvider] != "" || env[agentconfig.EnvWebhookSecretFile] != "" {
		t.Errorf("the agent has a webhook, %q, for a Treebind that takes none", config.WebhookProvider)
	}
	_, pod := agentContainer(t, treebind)
	if slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == webhookVolumeName }) {
		t.Errorf("volumes = %+v, want none of the webhook", pod.Volumes)
	}
}

// The agent of a pod of the application takes the webhook in the same way, from the same function.
func TestTheSidecarIsGivenTheWebhookOfItsGitHostAsTheSyncPodIs(t *testing.T) {
	treebind := sidecarTreebind()
	treebind.Spec.Repository.Webhook = webhookOf(treebindv1alpha1.WebhookProviderGitLab)

	parts := mustDesiredSidecar(t, treebind, testAgent)

	env := agentEnvironmentOf(parts.Container)
	if env[agentconfig.EnvWebhookProvider] != "GitLab" || env[agentconfig.EnvWebhookSecretFile] != "/etc/treebind/webhook/"+testWebhookSecretKey {
		t.Errorf("the sidecar is told %q and %q, want GitLab and the file of the secret", env[agentconfig.EnvWebhookProvider], env[agentconfig.EnvWebhookSecretFile])
	}
	// The pieces of a sidecar carry the prefix, so that they do not meet the names of the application.
	name := sidecarVolumePrefix + webhookVolumeName
	if !slices.ContainsFunc(parts.Volumes, func(v corev1.Volume) bool {
		return v.Name == name && v.Secret != nil && v.Secret.SecretName == testWebhookSecretName
	}) {
		t.Errorf("volumes = %+v, want the Secret of the webhook as %q among them", parts.Volumes, name)
	}
	if !slices.ContainsFunc(parts.Container.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == name && m.MountPath == webhookMountPath && m.ReadOnly
	}) {
		t.Errorf("mounts = %+v, want the Secret of the webhook mounted from %q", parts.Container.VolumeMounts, name)
	}
}
