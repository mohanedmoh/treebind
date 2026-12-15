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

func TestTheAgentIsGivenTheCertificateAuthoritiesOfItsGitHost(t *testing.T) {
	const caKey = "root.pem"
	treebind := newTreebind(testTreebindName)
	treebind.Spec.Repository.URL = httpsRepositoryURL
	treebind.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()}
	treebind.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: &treebindv1alpha1.NetworkSpec{
		CABundleConfigMapRef: &treebindv1alpha1.KeySelector{Name: testCAName, Key: caKey},
	}}

	config, env, err := agentConfigOf(t, treebind)
	if err != nil {
		t.Fatalf("the agent refuses the environment of its own pod: %v", err)
	}
	if want := "/etc/treebind/ca/" + caKey; config.CABundleFile != want || env[agentconfig.EnvCABundleFile] != want {
		t.Errorf("the agent reads the authorities from %q, want %q", config.CABundleFile, want)
	}
	if want := "/etc/treebind/token/" + testTokenKey; config.TokenFile != want {
		t.Errorf("the agent reads the token from %q, want %q", config.TokenFile, want)
	}
	container, pod := agentContainer(t, treebind)
	volume := corev1.Volume{Name: caBundleVolumeName, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: testCAName},
		Items:                []corev1.KeyToPath{{Key: caKey, Path: caKey}},
	}}}
	if !slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return reflect.DeepEqual(v, volume) }) {
		t.Errorf("volumes = %+v, want %+v among them", pod.Volumes, volume)
	}
	// Without a subPath, so that the kubelet updates the file when the ConfigMap changes.
	mount := corev1.VolumeMount{Name: caBundleVolumeName, MountPath: "/etc/treebind/ca", ReadOnly: true}
	if !slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return reflect.DeepEqual(m, mount) }) {
		t.Errorf("mounts = %+v, want %+v among them", container.VolumeMounts, mount)
	}

	// A Treebind without the field has none of this, and an empty network changes nothing: no pod is replaced.
	plain := newTreebind(testTreebindName)
	if _, env, _ := agentConfigOf(t, plain); env[agentconfig.EnvCABundleFile] != "" {
		t.Errorf("%s is set for a Treebind without a CA bundle", agentconfig.EnvCABundleFile)
	}
	empty := plain.DeepCopy()
	empty.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: &treebindv1alpha1.NetworkSpec{}}
	want := mustDesiredStatefulSet(t, plain, testImage).Spec.Template
	if got := mustDesiredStatefulSet(t, empty, testImage).Spec.Template; !reflect.DeepEqual(got, want) {
		t.Errorf("an empty spec.agent.network changes the pod template: %+v", got)
	}
}

func TestTheAgentIsGivenTheProxyOfItsGitHostAndNothingElse(t *testing.T) {
	plain := newTreebind(testTreebindName)
	plain.Spec.Repository.URL = httpsRepositoryURL
	plain.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{TokenSecretRef: tokenRef()}
	proxied := plain.DeepCopy()
	proxied.Spec.Agent = &treebindv1alpha1.AgentSpec{Network: &treebindv1alpha1.NetworkSpec{HTTPSProxy: testProxyAddress}}

	config, env, err := agentConfigOf(t, proxied)

	if err != nil {
		t.Fatalf("the agent refuses the environment of its own pod: %v", err)
	}
	if config.HTTPSProxy != testProxyAddress || env[agentconfig.EnvHTTPSProxy] != testProxyAddress {
		t.Errorf("the agent is given the proxy %q, want %q", config.HTTPSProxy, testProxyAddress)
	}
	if _, env, _ := agentConfigOf(t, plain); env[agentconfig.EnvHTTPSProxy] != "" {
		t.Errorf("%s is set for a Treebind without a proxy", agentconfig.EnvHTTPSProxy)
	}
	// The proxy is one variable: no volume, no mount, no other variable, and with a token the token is unchanged.
	without := mustDesiredStatefulSet(t, plain, testImage).Spec.Template.Spec
	with := mustDesiredStatefulSet(t, proxied, testImage).Spec.Template.Spec
	if !reflect.DeepEqual(with.Volumes, without.Volumes) ||
		!reflect.DeepEqual(with.Containers[0].VolumeMounts, without.Containers[0].VolumeMounts) {
		t.Errorf("a proxy adds a volume or a mount: %+v", with.Volumes)
	}
	// The hash of the template is of the whole pod, so it changes with any variable.
	extra := slices.DeleteFunc(slices.Clone(with.Containers[0].Env), func(e corev1.EnvVar) bool {
		return e.Name == agentconfig.EnvTemplateHash || slices.ContainsFunc(without.Containers[0].Env, func(w corev1.EnvVar) bool { return reflect.DeepEqual(e, w) })
	})
	if want := []corev1.EnvVar{{Name: agentconfig.EnvHTTPSProxy, Value: testProxyAddress}}; !reflect.DeepEqual(extra, want) {
		t.Errorf("a proxy adds the variables %+v, want only %+v", extra, want)
	}
}
