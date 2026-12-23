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
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/notify"
)

// The call of the application after a pull (docs/adr/0094). The agent makes it, and the operator only hands it what the Treebind says
// and the Secret, as a file that it does not read.

// postPullOf is the call that the Treebind asks for after a pull, or nil.
func postPullOf(treebind *treebindv1alpha1.Treebind) *treebindv1alpha1.PostPullHookSpec {
	if treebind.Spec.Hooks == nil {
		return nil
	}
	return treebind.Spec.Hooks.PostPull
}

// withPostPull adds what the agent needs for the call to its pieces, and nothing for a Treebind that asks for none.
func withPostPull(pieces agentPieces, hook *treebindv1alpha1.PostPullHookSpec) (agentPieces, error) {
	if hook == nil {
		return pieces, nil
	}
	env, err := postPullEnv(hook)
	if err != nil {
		return agentPieces{}, err
	}
	pieces.env = append(pieces.env, env...)
	if volume := postPullVolume(hook.Auth); volume != nil {
		pieces.volumes = append(pieces.volumes, *volume)
		pieces.mounts = append(pieces.mounts, corev1.VolumeMount{Name: hookVolumeName, MountPath: hookMountPath, ReadOnly: true})
	}
	return pieces, nil
}

// postPullVolume is the volume with the credential of the call, or nil when it has none. It is optional, as the one of the webhook is
// and for the same reason: a Secret that is not there, or has no such key, fails the call, which the condition says, and not the sync.
// It is mounted as a directory, so that the kubelet updates the files when the Secret changes.
func postPullVolume(auth *treebindv1alpha1.HookAuthSpec) *corev1.Volume {
	if auth == nil {
		return nil
	}
	mode, optional := sshKeyFileMode, true
	source := &corev1.SecretVolumeSource{DefaultMode: &mode, Optional: &optional}
	switch {
	case auth.BearerTokenSecretRef != nil:
		source.SecretName = auth.BearerTokenSecretRef.Name
		source.Items = []corev1.KeyToPath{{Key: auth.BearerTokenSecretRef.Key, Path: auth.BearerTokenSecretRef.Key}}
	case auth.BasicSecretRef != nil:
		source.SecretName = auth.BasicSecretRef.Name
		for _, key := range []string{corev1.BasicAuthUsernameKey, corev1.BasicAuthPasswordKey} {
			source.Items = append(source.Items, corev1.KeyToPath{Key: key, Path: key})
		}
	default:
		return nil
	}
	return &corev1.Volume{Name: hookVolumeName, VolumeSource: corev1.VolumeSource{Secret: source}}
}

// postPullEnv is what the agent is told of the call. A setting that the Treebind does not have is left out, and the agent has the default
// of the CRD for it.
func postPullEnv(hook *treebindv1alpha1.PostPullHookSpec) ([]corev1.EnvVar, error) {
	env := []corev1.EnvVar{
		{Name: agentconfig.EnvHookService, Value: hook.Service.Name},
		{Name: agentconfig.EnvHookPort, Value: strconv.Itoa(int(hook.Service.Port))},
		{Name: agentconfig.EnvHookPath, Value: escapeForTheKubelet(hook.Path)},
	}
	add := func(name, value string) {
		if value != "" {
			env = append(env, corev1.EnvVar{Name: name, Value: value})
		}
	}
	add(agentconfig.EnvHookMethod, string(hook.Method))
	if len(hook.Headers) > 0 {
		headers := make([]notify.Header, 0, len(hook.Headers))
		for _, header := range hook.Headers {
			headers = append(headers, notify.Header{Name: header.Name, Value: header.Value})
		}
		encoded, err := json.Marshal(headers)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", agentconfig.EnvHookHeaders, err)
		}
		// As in patternsValue: the kubelet leaves an escape of JSON as it is.
		add(agentconfig.EnvHookHeaders, strings.ReplaceAll(string(encoded), "$", `\u0024`))
	}
	if auth := hook.Auth; auth != nil {
		switch {
		case auth.BearerTokenSecretRef != nil:
			add(agentconfig.EnvHookTokenFile, path.Join(hookMountPath, auth.BearerTokenSecretRef.Key))
		case auth.BasicSecretRef != nil:
			add(agentconfig.EnvHookUsernameFile, path.Join(hookMountPath, corev1.BasicAuthUsernameKey))
			add(agentconfig.EnvHookPasswordFile, path.Join(hookMountPath, corev1.BasicAuthPasswordKey))
		}
	}
	if len(hook.Paths) > 0 {
		value, err := patternsValue(hook.Paths)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", agentconfig.EnvHookPaths, err)
		}
		add(agentconfig.EnvHookPaths, value)
	}
	add(agentconfig.EnvHookPayload, string(hook.Payload))
	if hook.Timeout != nil {
		add(agentconfig.EnvHookTimeout, hook.Timeout.Duration.String())
	}
	return env, nil
}
