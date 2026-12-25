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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
	agentconfig "github.com/treebind/treebind/internal/agent/config"
	"github.com/treebind/treebind/internal/agent/pace"
	"github.com/treebind/treebind/internal/agent/status"
)

const (
	// templateHashAnnotation records the hash of the pod template the operator
	// last wrote to the StatefulSet.
	templateHashAnnotation = "treebind.example.org/template-hash"

	defaultMountPath    = "/work"
	sshMountPath        = "/etc/treebind/ssh"
	knownHostsMountPath = "/etc/treebind/known-hosts"
	tokenMountPath      = "/etc/treebind/token"
	// The private key of a GitHub App, when the Treebind names one (docs/adr/0080).
	githubAppMountPath = "/etc/treebind/github-app"
	// The certificate authorities of the Git host, when the Treebind names them (docs/adr/0071).
	caBundleMountPath = "/etc/treebind/ca"
	signingMountPath  = "/etc/treebind/signing"
	webhookMountPath  = "/etc/treebind/webhook"
	// hookMountPath is where the credential of the call after a pull is.
	hookMountPath = "/etc/treebind/hook"
	// The allowed signers that the commits of an update are verified against, when the Treebind names them (docs/adr/0076).
	verifyMountPath = "/etc/treebind/verify"
	// The OpenPGP public keys that a commit signed with OpenPGP is verified against (docs/adr/0077), in a directory of their
	// own: the two files can be keys of the same name in two ConfigMaps.
	verifyKeysMountPath = "/etc/treebind/verify-keys"
	// tmpSizeLimit bounds the temporary files: what is signed is a commit object, which holds no file of the claim.
	tmpSizeLimit = "16Mi"

	// managedByLabel is on every object that the operator makes, the sync pod included, with managedByOperator.
	managedByLabel    = "app.kubernetes.io/managed-by"
	managedByOperator = "treebind-operator"

	agentContainerName   = "agent"
	dataVolumeName       = "data"
	sshVolumeName        = "ssh-key"
	knownHostsVolumeName = "known-hosts"
	caBundleVolumeName   = "ca-bundle"
	signingVolumeName    = "signing-key"
	webhookVolumeName    = "webhook-secret"
	hookVolumeName       = "hook-credentials"
	verifyVolumeName     = "verify-signers"
	verifyKeysVolumeName = "verify-keys"
	// tmpVolumeName is the volume of the temporary files of a pod that signs its commits or verifies the ones that it pulls
	// (docs/adr/0075, docs/adr/0076).
	tmpVolumeName   = "tmp"
	tokenVolumeName = "token"
	// githubAppVolumeName is the volume of the private key of a GitHub App, and githubAppTokenVolumeName the one in memory that holds the
	// token that the agent makes of it, which is not on the disk of the node (docs/adr/0080).
	githubAppVolumeName      = "github-app"
	githubAppTokenVolumeName = "github-app-token"
	githubAppTokenSizeLimit  = "64Ki"

	// The status endpoint of the agent (docs/adr/0011). The probes and the
	// environment name the same port, so that they cannot disagree.
	statusPort           = 8080
	statusPortName       = "status"
	statusKeysVolumeName = "status-keys"
	statusKeysMountPath  = "/etc/treebind/status"
	// statusKeysFile is the key in the ConfigMap that holds the cluster's public
	// signing keys. The agent reads them from there to check the operator's token.
	statusKeysFile = "jwks.json"

	// The probes run every probePeriod. A probe that does not answer within
	// probeTimeout, probeFailures times in a row, counts as failed.
	probePeriodSeconds  = 10
	probeTimeoutSeconds = 2
	probeFailures       = 3

	// sshKeyFileMode is the mode of the SSH key in the pod. The kubelet creates
	// Secret files owned by root, and the agent runs as a non-root user without
	// an fsGroup unless spec.agent or the platform gives it one, so a stricter mode
	// would leave the agent unable to read its key.
	// OpenSSH rejects a key that is readable by the group or others only when
	// the user running it owns the file, and root does, so 0444 is accepted.
	// See docs/adr/0007.
	sshKeyFileMode int32 = 0o444
)

// syncName is the name of the headless Service and of the StatefulSet of a
// Treebind.
func syncName(treebind *treebindv1alpha1.Treebind) string {
	return treebind.Name + "-sync"
}

// podLabels are the labels that select the sync pod. They are immutable on a
// StatefulSet, so they must never depend on the spec.
func podLabels(treebind *treebindv1alpha1.Treebind) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "treebind",
		"app.kubernetes.io/instance":  treebind.Name,
		"app.kubernetes.io/component": "sync-agent",
	}
}

func objectLabels(treebind *treebindv1alpha1.Treebind) map[string]string {
	labels := podLabels(treebind)
	labels[managedByLabel] = managedByOperator
	return labels
}

// statusKeysConfigMapName is the ConfigMap that holds the cluster's public signing
// keys for the agent of a Treebind, under the key statusKeysFile. The sync pod
// mounts it whether it exists or not, so that the agent starts before the
// operator has put the keys there and refuses every caller until they arrive.
func statusKeysConfigMapName(treebind *treebindv1alpha1.Treebind) string {
	return syncName(treebind) + "-keys"
}

// statusAudience is the audience of the token the operator uses to call the agent
// of a Treebind. It names the Treebind, so that a token for one agent is refused
// by every other.
func statusAudience(treebind *treebindv1alpha1.Treebind) string {
	return treebindv1alpha1.GroupVersion.Group + "/" + treebind.Namespace + "/" + treebind.Name
}

// agentSettings is what the operator gives the sync pod of every Treebind in the
// cluster, beside what the spec of the Treebind says.
type agentSettings struct {
	// Image is the image of the sync container.
	Image string
	// StatusIssuer and StatusSubject are the iss and sub claims that the operator's
	// token carries: the cluster's issuer, and the operator's service account.
	StatusIssuer, StatusSubject string
	// ArbitraryUserID gives the sync pod the passwd file of the user it runs as, so that
	// it runs under any user ID that the platform gives it (withPasswdFile).
	ArbitraryUserID bool
}

// validate refuses settings that would start agents that exit at once: an agent
// without an issuer or a subject exits with code 2, and a restart does not cure it.
func (a agentSettings) validate() error {
	if a.StatusIssuer == "" || a.StatusSubject == "" {
		return errors.New("the issuer and the subject of the operator's token are both required")
	}
	return nil
}

// desiredService returns the headless Service that gives the sync pod its
// stable identity. The owner reference is added by the caller.
//
// The name of the pod, <name>-sync-0.<name>-sync.<namespace>.svc, is how the
// operator reaches the agent. A headless Service publishes the name of a pod only
// once the pod is ready, and the agent is not ready until it has synced, so
// without publishNotReadyAddresses the operator could not reach an agent that is
// up and has nothing to sync yet. The Service has no port and nothing else uses it.
func desiredService(treebind *treebindv1alpha1.Treebind) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      syncName(treebind),
			Namespace: treebind.Namespace,
			Labels:    objectLabels(treebind),
		},
		Spec: corev1.ServiceSpec{
			ClusterIP:                corev1.ClusterIPNone,
			Selector:                 podLabels(treebind),
			PublishNotReadyAddresses: true,
		},
	}
}

// httpsProxyOf is the proxy of the Git host that the Treebind names, or "".
func httpsProxyOf(treebind *treebindv1alpha1.Treebind) string {
	if agent := treebind.Spec.Agent; agent != nil && agent.Network != nil {
		return agent.Network.HTTPSProxy
	}
	return ""
}

// verificationFiles are what the sync pod needs for the files of public keys that the commits of an update are verified
// against: the volume and the mount of each, and the variable that names it for the agent. They are not looked at for the
// direction: a Treebind that only pulls verifies what it pulls, which is what it has to verify.
func verificationFiles(treebind *treebindv1alpha1.Treebind) (volumes []corev1.Volume, mounts []corev1.VolumeMount, env []corev1.EnvVar) {
	verification := treebind.Spec.Repository.Verification
	if verification == nil {
		return nil, nil, nil
	}
	for _, file := range []struct {
		ref                         *treebindv1alpha1.KeySelector
		volume, mountPath, variable string
	}{
		{verification.AllowedSignersConfigMapRef, verifyVolumeName, verifyMountPath, agentconfig.EnvVerifyAllowedSignersFile},
		{verification.OpenPGPKeysConfigMapRef, verifyKeysVolumeName, verifyKeysMountPath, agentconfig.EnvVerifyOpenPGPKeysFile},
	} {
		if file.ref == nil {
			continue
		}
		// Never with a subPath, so that the kubelet updates the file when the ConfigMap changes: the agent reads it at every pull.
		volumes = append(volumes, corev1.Volume{Name: file.volume, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: file.ref.Name},
			Items:                []corev1.KeyToPath{{Key: file.ref.Key, Path: file.ref.Key}},
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: file.volume, MountPath: file.mountPath, ReadOnly: true})
		env = append(env, corev1.EnvVar{Name: file.variable, Value: path.Join(file.mountPath, file.ref.Key)})
	}
	return volumes, mounts, env
}

// signingKeyRef is the Secret key of the SSH key that the commits are signed with, or nil. Only a Treebind that commits has
// something to sign: the commit block of one that only pulls is not looked at (#299).
func signingKeyRef(treebind *treebindv1alpha1.Treebind) *treebindv1alpha1.KeySelector {
	commit := treebind.Spec.Commit
	if treebind.Spec.Sync.Direction != treebindv1alpha1.SyncDirectionBidirectional || commit == nil || commit.Signing == nil {
		return nil
	}
	return &commit.Signing.SSHKeySecretRef
}

// gitHubAppFiles is the volume of the private key of a GitHub App and where it is mounted: a directory and no subPath, so that the
// kubelet updates the key when the Secret changes, which the agent reads again at every token that it makes, and with the mode of
// the SSH key for the same reason (docs/adr/0080, docs/adr/0007). The operator never reads the Secret.
func gitHubAppFiles(app *treebindv1alpha1.GitHubAppSpec) (corev1.Volume, corev1.VolumeMount) {
	mode := sshKeyFileMode
	key := app.PrivateKeySecretRef
	return corev1.Volume{
		Name: githubAppVolumeName,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  key.Name,
			Items:       []corev1.KeyToPath{{Key: key.Key, Path: key.Key}},
			DefaultMode: &mode,
		}},
	}, corev1.VolumeMount{Name: githubAppVolumeName, MountPath: githubAppMountPath, ReadOnly: true}
}

// pullRequestBranchOf is the branch of its own that the agent sends its commits to, and makes the pull request from, for a Treebind
// that asks for pull requests, and empty for one that does not. It is the branch that the spec names, or treebind/<namespace>/<name>,
// which two Treebinds of a cluster never share, and which is a name that Git takes because a namespace and a name are labels of DNS
// (docs/adr/0082). The operator makes it so that the default is in one place.
func pullRequestBranchOf(treebind *treebindv1alpha1.Treebind) string {
	pullRequest := treebind.Spec.Sync.PullRequest
	switch {
	case pullRequest == nil:
		return ""
	case pullRequest.Branch != "":
		return pullRequest.Branch
	}
	return "treebind/" + treebind.Namespace + "/" + treebind.Name
}

// pullRequestEnv is what the agent is told of pull requests: the branch of its own, and nothing for a Treebind that does not ask.
func pullRequestEnv(treebind *treebindv1alpha1.Treebind) []corev1.EnvVar {
	if branch := pullRequestBranchOf(treebind); branch != "" {
		return []corev1.EnvVar{{Name: agentconfig.EnvPullRequestBranch, Value: branch}}
	}
	return nil
}

// gitHubAppEnv is what the agent is told of a GitHub App: the numbers, which are public, and the path of the key and never its
// content (docs/adr/0018).
func gitHubAppEnv(app *treebindv1alpha1.GitHubAppSpec) []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: agentconfig.EnvGitHubAppID, Value: strconv.FormatInt(app.AppID, 10)},
		{Name: agentconfig.EnvGitHubAppInstallationID, Value: strconv.FormatInt(app.InstallationID, 10)},
		{Name: agentconfig.EnvGitHubAppKeyFile, Value: path.Join(githubAppMountPath, app.PrivateKeySecretRef.Key)},
	}
}

// caBundleRef is the ConfigMap key of the certificate authorities that the Treebind names, or nil.
func caBundleRef(treebind *treebindv1alpha1.Treebind) *treebindv1alpha1.KeySelector {
	if agent := treebind.Spec.Agent; agent != nil && agent.Network != nil {
		return agent.Network.CABundleConfigMapRef
	}
	return nil
}

// desiredStatefulSet returns the StatefulSet that runs the single sync pod of
// a Treebind, with the hash of its pod template in templateHashAnnotation. The
// owner reference is added by the caller. claimModes are the access modes of the
// claim, none when they are not known; they matter only to a Treebind with an
// appSelector (appAffinity).
func desiredStatefulSet(
	treebind *treebindv1alpha1.Treebind, agent agentSettings, claimModes ...corev1.PersistentVolumeAccessMode,
) (*appsv1.StatefulSet, error) {
	if err := agent.validate(); err != nil {
		return nil, err
	}
	if err := checkAppSelector(treebind.Spec.Placement.AppSelector); err != nil {
		return nil, err
	}
	template, err := desiredPodTemplate(treebind, agent, claimModes)
	if err != nil {
		return nil, err
	}
	hash, err := templateHash(template)
	if err != nil {
		return nil, err
	}

	replicas := int32(1)
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        syncName(treebind),
			Namespace:   treebind.Namespace,
			Labels:      objectLabels(treebind),
			Annotations: map[string]string{templateHashAnnotation: hash},
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    &replicas,
			Selector:    &metav1.LabelSelector{MatchLabels: podLabels(treebind)},
			ServiceName: syncName(treebind),
			// Parallel, not OrderedReady: with one pod there is no order to keep,
			// and OrderedReady stops the StatefulSet controller from replacing a
			// pod that never became Ready, so correcting a wrong Secret name in
			// the spec would never roll the stuck pod. The pod name is still held
			// by the old pod until it is gone, so two pods never overlap.
			PodManagementPolicy: appsv1.ParallelPodManagement,
			UpdateStrategy:      appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType},
			Template:            template,
		},
	}, nil
}

// desiredPodTemplate returns the pod template of the sync pod, with the hash of the rest of the template as the last
// variable of the agent, agentTemplateHash. The agent reports it, which is how the operator tells which template a
// report is of. The variable is a function of the rest of the template, so the template changes exactly when it did
// without the variable, and once more when the operator first sets it: every sync pod is replaced at that upgrade, and
// that is meant.
//
// The affinity to the application is not part of the rest that the hash covers. It is where the pod runs and changes
// nothing that the agent does, and it depends on the claim, which the status poller would otherwise have to read to
// expect the same hash. A change of it still replaces the pod: the annotation of the StatefulSet covers the whole
// template.
func desiredPodTemplate(
	treebind *treebindv1alpha1.Treebind, agent agentSettings, claimModes []corev1.PersistentVolumeAccessMode,
) (corev1.PodTemplateSpec, error) {
	hash, err := agentTemplateHash(treebind, agent)
	if err != nil {
		return corev1.PodTemplateSpec{}, err
	}
	template, err := podTemplateWithoutHash(treebind, agent)
	if err != nil {
		return corev1.PodTemplateSpec{}, err
	}
	container := &template.Spec.Containers[0]
	container.Env = append(container.Env, corev1.EnvVar{Name: agentconfig.EnvTemplateHash, Value: hash})
	template.Spec.Affinity = appAffinity(treebind.Spec.Placement.AppSelector, claimModes)
	return template, nil
}

// agentTemplateHash returns the hash that the agent of the Treebind is given in its pod template, the hash of the rest
// of the template that the spec and the settings of the operator give, without the affinity (desiredPodTemplate). The
// status poller compares the hash in a report with it to tell a report of the current spec from one of the spec before,
// so this is the one place it is computed: a poller that computed it another way would take every report for one of
// another template.
func agentTemplateHash(treebind *treebindv1alpha1.Treebind, agent agentSettings) (string, error) {
	if sidecarMode(treebind) {
		return sidecarHash(treebind, agent)
	}
	template, err := podTemplateWithoutHash(treebind, agent)
	if err != nil {
		return "", err
	}
	return templateHash(template)
}

// agentPieces is what the agent needs of a pod beside the volume of the claim, which is the sync pod's own volume or the
// application's: the volumes and the mounts of the Secrets and the ConfigMaps that the spec names, and the environment of the
// agent. The sync pod and the sidecar are both made of it, so that the two cannot drift (docs/adr/0041).
type agentPieces struct {
	// mountPath is where the claim is mounted, in its shortest form.
	mountPath string
	// volumes and mounts are those that come after the volume of the claim and its mount.
	volumes []corev1.Volume
	mounts  []corev1.VolumeMount
	env     []corev1.EnvVar
}

// authEnv tells the agent how it signs in to the Git host: the files that are mounted for it, and what is no secret.
func authEnv(auth *treebindv1alpha1.AuthSpec) []corev1.EnvVar {
	if auth == nil {
		return nil
	}
	var env []corev1.EnvVar
	if ref := auth.SSHKeySecretRef; ref != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSSHKeyFile, Value: path.Join(sshMountPath, ref.Key)})
	}
	if ref := auth.KnownHostsConfigMapRef; ref != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvKnownHostsFile, Value: path.Join(knownHostsMountPath, ref.Key)})
	}
	if ref := auth.TokenSecretRef; ref != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvTokenFile, Value: path.Join(tokenMountPath, ref.Key)})
		if auth.Username != "" {
			env = append(env, corev1.EnvVar{Name: agentconfig.EnvTokenUsername, Value: auth.Username})
		}
	}
	if app := auth.GitHubApp; app != nil {
		env = append(env, gitHubAppEnv(app)...)
	}
	return env
}

// agentPiecesOf returns the pieces that the spec and the settings of the operator say, for an agent that serves its status
// on the port.
func agentPiecesOf(treebind *treebindv1alpha1.Treebind, agent agentSettings, port int32) (agentPieces, error) {
	mountPath := treebind.Spec.Target.MountPath
	if mountPath == "" {
		mountPath = defaultMountPath
	}
	// The agent refuses a path that is not in its shortest form, such as /work/,
	// which the spec allows and the kubelet treats like /work.
	mountPath = path.Clean(mountPath)

	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount

	optional := true
	volumes = append(volumes, corev1.Volume{
		Name: statusKeysVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: statusKeysConfigMapName(treebind)},
			Items:                []corev1.KeyToPath{{Key: statusKeysFile, Path: statusKeysFile}, {Key: pace.Key, Path: pace.Key}},
			Optional:             &optional,
		}},
	})
	mounts = append(mounts, corev1.VolumeMount{Name: statusKeysVolumeName, MountPath: statusKeysMountPath, ReadOnly: true})

	if auth := treebind.Spec.Repository.Auth; auth != nil {
		if ref := auth.SSHKeySecretRef; ref != nil {
			mode := sshKeyFileMode
			volumes = append(volumes, corev1.Volume{
				Name: sshVolumeName,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName:  ref.Name,
					Items:       []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
					DefaultMode: &mode,
				}},
			})
			mounts = append(mounts, corev1.VolumeMount{Name: sshVolumeName, MountPath: sshMountPath, ReadOnly: true})
		}
		if ref := auth.TokenSecretRef; ref != nil {
			// Mounted as a directory and never with a subPath, so that the kubelet updates the file when the Secret
			// changes, and with the mode of the SSH key for the same reason (docs/adr/0049, docs/adr/0007).
			mode := sshKeyFileMode
			volumes = append(volumes, corev1.Volume{
				Name: tokenVolumeName,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName:  ref.Name,
					Items:       []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
					DefaultMode: &mode,
				}},
			})
			mounts = append(mounts, corev1.VolumeMount{Name: tokenVolumeName, MountPath: tokenMountPath, ReadOnly: true})
		}
		if app := auth.GitHubApp; app != nil {
			files, mount := gitHubAppFiles(app)
			size := resource.MustParse(githubAppTokenSizeLimit)
			volumes = append(volumes, files, corev1.Volume{Name: githubAppTokenVolumeName, VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &size},
			}})
			mounts = append(mounts, mount, corev1.VolumeMount{Name: githubAppTokenVolumeName, MountPath: agentconfig.GitHubAppTokenDir})
		}
		if ref := auth.KnownHostsConfigMapRef; ref != nil {
			volumes = append(volumes, corev1.Volume{
				Name: knownHostsVolumeName,
				VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
					Items:                []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
				}},
			})
			mounts = append(mounts, corev1.VolumeMount{
				Name: knownHostsVolumeName, MountPath: knownHostsMountPath, ReadOnly: true,
			})
		}
	}

	if ref := signingKeyRef(treebind); ref != nil {
		// Mounted as a directory and never with a subPath, so that the kubelet updates the key when the Secret changes, and
		// with the mode of the SSH key of the repository for the same reason (docs/adr/0075, docs/adr/0007).
		mode := sshKeyFileMode
		volumes = append(volumes, corev1.Volume{Name: signingVolumeName, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  ref.Name,
			Items:       []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
			DefaultMode: &mode,
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: signingVolumeName, MountPath: signingMountPath, ReadOnly: true})
	}
	verifyVolumes, verifyMounts, verifyEnv := verificationFiles(treebind)
	volumes = append(volumes, verifyVolumes...)
	mounts = append(mounts, verifyMounts...)
	if signingKeyRef(treebind) != nil || len(verifyVolumes) > 0 {
		// The filesystem of the container is read-only, so Git gets a volume of its own for the file that it signs, or for the
		// one that holds the signature that it checks: not the claim, which the application writes, and where it could change what gets
		// signed or checked. One volume for both, whichever the Treebind has.
		size := resource.MustParse(tmpSizeLimit)
		volumes = append(volumes, corev1.Volume{Name: tmpVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &size}}})
		mounts = append(mounts, corev1.VolumeMount{Name: tmpVolumeName, MountPath: agentconfig.SigningTempDir})
	}

	if webhook := treebind.Spec.Repository.Webhook; webhook != nil {
		// A directory and no subPath, so that the kubelet updates the file when the Secret changes, which the agent reads at each
		// delivery, and with the mode of the other secrets of the agent (docs/adr/0087). The operator never reads the Secret.
		// The volume is optional, as the sidecar's is: of all the Secrets of the agent this is the only one that it can sync without, and
		// a Secret that is mistyped, or is made after the Treebind, must not keep the pod from starting and the polls from running.
		// The agent answers a delivery that it cannot check, and says why in its log, until the file is there.
		mode, optional := sshKeyFileMode, true
		ref := webhook.SecretRef
		volumes = append(volumes, corev1.Volume{Name: webhookVolumeName, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  ref.Name,
			Items:       []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
			DefaultMode: &mode,
			Optional:    &optional,
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: webhookVolumeName, MountPath: webhookMountPath, ReadOnly: true})
	}

	if ref := caBundleRef(treebind); ref != nil {
		// Never with a subPath, so that the kubelet updates the file when the ConfigMap changes.
		volumes = append(volumes, corev1.Volume{
			Name: caBundleVolumeName,
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
				Items:                []corev1.KeyToPath{{Key: ref.Key, Path: ref.Key}},
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: caBundleVolumeName, MountPath: caBundleMountPath, ReadOnly: true})
	}

	env := []corev1.EnvVar{
		{Name: agentconfig.EnvName, Value: treebind.Name},
		{Name: agentconfig.EnvNamespace, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
		}},
		// The mount itself takes the path as it is, and the variable is expanded by the kubelet (escapeForTheKubelet).
		{Name: agentconfig.EnvMountPath, Value: escapeForTheKubelet(mountPath)},
	}
	// The variable is left out when the whole claim is synced, so that a pod template
	// that never had a sub path does not change, and its pod is not replaced, when the
	// operator learns to pass one on.
	if subPath := treebind.Spec.Target.SubPath; subPath != "" {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSubPath, Value: escapeForTheKubelet(subPath)})
	}
	// The repository, with the files the credentials are in (docs/adr/0018). Never the
	// credentials themselves: they stay in the Secret and the ConfigMap that are mounted, and
	// the operator does not read them. The address and the branch may hold a '$', which is written
	// for the kubelet like the sub path, the mount path and the path of the repository.
	env = append(env, corev1.EnvVar{Name: agentconfig.EnvRepoURL, Value: escapeForTheKubelet(treebind.Spec.Repository.URL)})
	if branch := treebind.Spec.Repository.Branch; branch != "" {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvRepoBranch, Value: escapeForTheKubelet(branch)})
	}
	// The directory of the repository whose files are the synced directory (docs/adr/0036). The variable is left out when the
	// whole repository is synced, so that a pod template that never had it does not change, and its pod is not replaced, when
	// the operator learns to pass it on. The CRD takes a path with a '$' in it, which is written for the kubelet.
	if repoPath := treebind.Spec.Repository.Path; repoPath != "" {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvRepoPath, Value: escapeForTheKubelet(repoPath)})
	}
	// How to sync, and who the pod is, for the writer lock (docs/adr/0021). Without an interval the
	// agent uses the default of the CRD, which is what the API server fills in.
	if interval := treebind.Spec.Sync.Interval; interval != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSyncInterval, Value: interval.Duration.String()})
	}
	// How long a file has to be quiet before the agent commits it (#34). As for the interval, the agent has
	// the default of the CRD for one that was not set.
	if settle := treebind.Spec.Sync.SettleTime; settle != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSyncSettleTime, Value: settle.Duration.String()})
	}
	// The cap on what one update removes, when the Treebind says (docs/adr/0027). The variable is left out
	// otherwise, so that a pod template that never had it does not change, and its pod is not replaced, when
	// the operator learns to pass it on. It is a number, which the kubelet does not rewrite.
	if limit := treebind.Spec.Sync.MaxDeletions; limit != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSyncMaxDeletions, Value: strconv.FormatInt(int64(*limit), 10)})
	}
	// Which side wins when the checkout and the repository each have commits that the other lacks, for followLocal
	// only (docs/adr/0034). followRemote is the default of the CRD and of the agent, so it is left out, and a pod
	// template that never had the variable does not change.
	if treebind.Spec.Sync.ConflictPolicy == treebindv1alpha1.ConflictPolicyFollowLocal {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvSyncConflictPolicy, Value: string(treebindv1alpha1.ConflictPolicyFollowLocal)})
	}
	env = append(env,
		corev1.EnvVar{Name: agentconfig.EnvSyncDirection, Value: string(treebind.Spec.Sync.Direction)},
		corev1.EnvVar{Name: agentconfig.EnvPodName, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
		}},
	)
	// What to sync, when spec.paths says (docs/adr/0022).
	paths, err := pathsEnv(treebind.Spec.Paths)
	if err != nil {
		return agentPieces{}, err
	}
	env = append(env, paths...)
	// Who commits, with what message, and what is scanned for secrets, when spec.commit says (docs/adr/0031, 0055).
	commit, err := commitEnv(treebind.Spec.Commit)
	if err != nil {
		return agentPieces{}, err
	}
	env = append(env, commit...)
	env = append(env, authEnv(treebind.Spec.Repository.Auth)...)
	env = append(env, pullRequestEnv(treebind)...)
	if ref := signingKeyRef(treebind); ref != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitSigningKeyFile, Value: path.Join(signingMountPath, ref.Key)})
	}
	env = append(env, verifyEnv...)
	if webhook := treebind.Spec.Repository.Webhook; webhook != nil {
		env = append(env,
			corev1.EnvVar{Name: agentconfig.EnvWebhookProvider, Value: string(webhook.Provider)},
			corev1.EnvVar{Name: agentconfig.EnvWebhookSecretFile, Value: path.Join(webhookMountPath, webhook.SecretRef.Key)})
	}
	if ref := caBundleRef(treebind); ref != nil {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvCABundleFile, Value: path.Join(caBundleMountPath, ref.Key)})
	}
	if proxy := httpsProxyOf(treebind); proxy != "" {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvHTTPSProxy, Value: proxy})
	}
	env = append(env,
		corev1.EnvVar{Name: agentconfig.EnvStatusAddr, Value: fmt.Sprintf(":%d", port)},
		corev1.EnvVar{Name: agentconfig.EnvStatusIssuer, Value: agent.StatusIssuer},
		corev1.EnvVar{Name: agentconfig.EnvStatusAudience, Value: statusAudience(treebind)},
		corev1.EnvVar{Name: agentconfig.EnvStatusSubject, Value: agent.StatusSubject},
		corev1.EnvVar{Name: agentconfig.EnvStatusKeysFile, Value: path.Join(statusKeysMountPath, statusKeysFile)},
		corev1.EnvVar{Name: agentconfig.EnvPullFloorFile, Value: path.Join(statusKeysMountPath, pace.Key)},
	)
	return withPostPull(agentPieces{mountPath: mountPath, volumes: volumes, mounts: mounts, env: env}, postPullOf(treebind))
}

// podTemplateWithoutHash returns the pod template that the spec and the settings of the operator say, without the variable
// that holds its hash and without the affinity.
func podTemplateWithoutHash(treebind *treebindv1alpha1.Treebind, agent agentSettings) (corev1.PodTemplateSpec, error) {
	pieces, err := agentPiecesOf(treebind, agent, statusPort)
	if err != nil {
		return corev1.PodTemplateSpec{}, err
	}
	volumes := append([]corev1.Volume{{
		Name: dataVolumeName,
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: treebind.Spec.Target.ClaimName,
			},
		},
	}}, pieces.volumes...)
	mounts := append([]corev1.VolumeMount{{Name: dataVolumeName, MountPath: pieces.mountPath}}, pieces.mounts...)
	env := pieces.env

	runAsNonRoot, noEscalation, readOnlyRoot, noToken := true, false, true, false
	onRootMismatch := corev1.FSGroupChangeOnRootMismatch
	template := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: objectLabels(treebind)},
		Spec: corev1.PodSpec{
			// The agent holds no Kubernetes credential (docs/adr/0011): the operator
			// reaches it with a token that the agent checks itself.
			AutomountServiceAccountToken: &noToken,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   &runAsNonRoot,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				// With an fsGroup, the kubelet walks the claim only while its root does not have the group, and not at
				// every start: each walk opens the agent's state directory to the group until the agent takes it back,
				// and lasts as long as the claim is large (docs/adr/0061). It is set whether spec.agent gives an fsGroup
				// or not, because a platform such as OpenShift gives one to a pod that names none, after the operator has
				// written the template. A pod without an fsGroup does not read it.
				FSGroupChangePolicy: &onRootMismatch,
			},
			Containers: []corev1.Container{{
				Name:  agentContainerName,
				Image: agent.Image,
				Env:   env,
				Ports: []corev1.ContainerPort{{Name: statusPortName, ContainerPort: statusPort, Protocol: corev1.ProtocolTCP}},
				// Not ready until the agent has synced, which it cannot yet. A failing
				// check of the volume does not make it unhealthy: a restart would not
				// cure a volume.
				ReadinessProbe: statusProbe(status.ReadyPath),
				LivenessProbe:  statusProbe(status.HealthPath),
				VolumeMounts:   mounts,
				Resources:      defaultAgentResources(),
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &noEscalation,
					ReadOnlyRootFilesystem:   &readOnlyRoot,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
			Volumes: volumes,
		},
	}
	// What spec.agent says of the pod, before the passwd file, whose init container takes the resources of the sync
	// container (docs/adr/0044).
	withAgentPodSpec(&template, treebind.Spec.Agent, agent.ArbitraryUserID)
	// Only when the operator is told to, or spec.agent names a user that the image has no entry for, so that a pod
	// template stays the one it was (docs/adr/0042).
	if agent.ArbitraryUserID || needsPasswdFile(treebind.Spec.Agent) {
		withPasswdFile(&template, agent.Image)
	}
	markLocalVolumes(&template)
	// Last, so that a label or an annotation that the operator sets keeps its value.
	withAgentMetadata(&template.ObjectMeta, treebind.Spec.Agent)
	return template, nil
}

// statusProbe is an HTTP probe of one of the probe paths of the agent. They need
// no token.
func statusProbe(probePath string) *corev1.Probe {
	return statusProbeOn(probePath, intstr.FromString(statusPortName))
}

// statusProbeOn is the probe of the path on the port, which is a name or a number.
func statusProbeOn(probePath string, port intstr.IntOrString) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
			Path: probePath, Port: port,
		}},
		PeriodSeconds:    probePeriodSeconds,
		TimeoutSeconds:   probeTimeoutSeconds,
		FailureThreshold: probeFailures,
	}
}

// pathsEnv returns the variables of the lists of spec.paths that are not empty, each a JSON array of
// strings (docs/adr/0022). A list that is empty is left out, so that a pod template that has none
// does not change, and its pod is not replaced, when the operator learns to pass them on. JSON
// escapes '<', '>', '&' and the control characters, and the agent reads them back as they were. A
// string from the API server is UTF-8, so JSON replaces nothing in it. The CRD keeps the patterns of
// a list to agentconfig.MaxPathPatternsLength characters in all, so that the JSON, six bytes a
// character at most, fits in one environment variable.
func pathsEnv(paths *treebindv1alpha1.PathsSpec) ([]corev1.EnvVar, error) {
	if paths == nil {
		return nil, nil
	}
	var env []corev1.EnvVar
	for _, list := range []struct {
		name     string
		patterns []string
	}{{agentconfig.EnvPathsInclude, paths.Include}, {agentconfig.EnvPathsExclude, paths.Exclude}} {
		if len(list.patterns) == 0 {
			continue
		}
		value, err := patternsValue(list.patterns)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", list.name, err)
		}
		env = append(env, corev1.EnvVar{Name: list.name, Value: value})
	}
	return env, nil
}

// patternsValue is a list of patterns as the value of a variable: a JSON array of strings. The kubelet expands $(NAME) and
// $$ in the value of a variable, and a pattern may hold a '$'. JSON may write it as \u0024, which the kubelet leaves as it
// is and the agent reads as '$'. No byte of a JSON escape or of a UTF-8 sequence is a '$', so each one is a character of a
// pattern, and six bytes are still the most that one takes.
func patternsValue(patterns []string) (string, error) {
	encoded, err := json.Marshal(patterns)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(encoded), "$", `\u0024`), nil
}

// escapeForTheKubelet returns a setting of the spec as it is written in the value of a plain environment variable. The
// kubelet expands $(NAME) and $$ in that value (#179), so a '$' of the spec would reach the agent as another value, and
// each '$' is written as '$$', which the kubelet turns back into one: the agent reads the setting as the spec writes
// it. It is the same for every '$', in front of a '(' or not, so there is no case to tell apart, and a value without a
// '$' is returned as it is, so that the pod template of a Treebind whose settings have none does not change.
func escapeForTheKubelet(value string) string {
	return strings.ReplaceAll(value, "$", "$$")
}

// commitEnv returns the variables of the settings of spec.commit that the spec has (docs/adr/0031). One that
// is empty is left out, so that a pod template that has none does not change, and its pod is not replaced, when
// the operator learns to pass them on, and the agent has a default for each. A name or a message template may
// hold a '$', which is written for the kubelet.
func commitEnv(commit *treebindv1alpha1.CommitSpec) ([]corev1.EnvVar, error) {
	if commit == nil {
		return nil, nil
	}
	var env []corev1.EnvVar
	for _, setting := range []struct{ name, value string }{
		{agentconfig.EnvCommitAuthorName, commit.AuthorName},
		{agentconfig.EnvCommitAuthorEmail, commit.AuthorEmail},
		{agentconfig.EnvCommitMessageTemplate, commit.MessageTemplate},
	} {
		if setting.value == "" {
			continue
		}
		env = append(env, corev1.EnvVar{Name: setting.name, Value: escapeForTheKubelet(setting.value)})
	}
	// The limit of commits in an hour is a number, and is left out when it is the default of the CRD and of the agent, as the
	// conflict policy is, so that the pod template of a Treebind that has the default filled in by the API server is the one
	// that it had (docs/adr/0035).
	if limit := commit.MaxPerHour; limit != nil && int(*limit) != agentconfig.DefaultCommitMaxPerHour {
		env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitMaxPerHour, Value: strconv.FormatInt(int64(*limit), 10)})
	}
	// The scan for secrets is on by default, and its variables are left out for the default (docs/adr/0055).
	if scan := commit.SecretScan; scan != nil {
		if scan.Mode == treebindv1alpha1.SecretScanDisabled {
			env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitSecretScan, Value: agentconfig.SecretScanDisabled})
		}
		if len(scan.Exclude) > 0 {
			value, err := patternsValue(scan.Exclude)
			if err != nil {
				return nil, fmt.Errorf("encode %s: %w", agentconfig.EnvCommitSecretScanExclude, err)
			}
			env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitSecretScanExclude, Value: value})
		}
	}
	// The limit on the size of a file is on by default, at 100 MiB, and its variables are left out for the defaults
	// (docs/adr/0073).
	if large := commit.LargeFiles; large != nil {
		if large.Mode == treebindv1alpha1.LargeFilesDisabled {
			env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitLargeFiles, Value: agentconfig.LargeFilesDisabled})
		}
		if large.MaxMiB != nil && int(*large.MaxMiB) != agentconfig.DefaultLargeFileMiB {
			env = append(env, corev1.EnvVar{Name: agentconfig.EnvCommitMaxFileMiB, Value: strconv.FormatInt(int64(*large.MaxMiB), 10)})
		}
	}
	return env, nil
}

// templateHash returns the SHA-256 of the JSON encoding of the pod template.
// The API server fills defaults into the template of the stored StatefulSet,
// so comparing the stored template with the desired one would always differ.
// Comparing hashes of what the operator wrote does not. The agent is given the hash of the template without the
// variable that carries it, and the annotation holds the hash of the template with it.
func templateHash(template corev1.PodTemplateSpec) (string, error) {
	encoded, err := json.Marshal(template)
	if err != nil {
		return "", fmt.Errorf("encode pod template: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// ensureService creates the headless Service or brings it back to the desired
// state. It writes only when something differs.
func (r *TreebindReconciler) ensureService(ctx context.Context, treebind *treebindv1alpha1.Treebind) error {
	desired := desiredService(treebind)
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace}}

	result, err := controllerutil.CreateOrUpdate(ctx, r.Client, service, func() error {
		if err := notMadeForTheTreebind(service, treebind); err != nil {
			return err
		}
		service.Labels = mergeMap(service.Labels, desired.Labels)
		service.Spec.Selector = desired.Spec.Selector
		service.Spec.PublishNotReadyAddresses = desired.Spec.PublishNotReadyAddresses
		// The cluster IP cannot change after creation.
		if service.CreationTimestamp.IsZero() {
			service.Spec.ClusterIP = desired.Spec.ClusterIP
		}
		return controllerutil.SetControllerReference(treebind, service, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("ensure Service %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	logResult(ctx, "Service", client.ObjectKeyFromObject(service).String(), result)
	return nil
}

// replacementOutcome is what a pass did about a change of the pod template that is the operator's own (replacement.go):
// waits says that the change waits for other sync pods to be replaced, staggered that the pass took a place and wrote it,
// and recheck is how soon a pass should look again for it, zero when nothing asks for one.
type replacementOutcome struct {
	waits, staggered bool
	recheck          time.Duration
}

// ensureStatefulSet creates the sync StatefulSet or brings it back to the
// desired state, and returns it as the API server last reported it. It always
// restores one replica, rewrites the pod template only when its hash changed,
// and sets the fields a StatefulSet cannot change only on creation, so a
// reconcile with nothing to do writes nothing. A change of the template that the
// spec did not make waits while as many sync pods as the operator allows are being
// replaced for such a change (decideReplacement), and outcome says so.
//
// claim is what the read of the claim found. While the claim cannot be read, no
// StatefulSet is created, since nothing says where its pod may run or whether the
// claim is one to refuse, and that is err. One that is there keeps the affinity it
// has and is otherwise brought up to date as always, so that one failed read does
// not hold back the replica or a change of the template. The failure is then
// claimErr when it may pass by itself, and err when only a person cures it.
func (r *TreebindReconciler) ensureStatefulSet(
	ctx context.Context, treebind *treebindv1alpha1.Treebind, claim claimVerdict,
) (ensured *appsv1.StatefulSet, outcome replacementOutcome, claimErr, err error) {
	readErr := claim.err
	desired, err := desiredStatefulSet(treebind, r.agentSettings(), claim.modes...)
	if err != nil {
		return nil, outcome, nil, fmt.Errorf("build StatefulSet for Treebind %s/%s: %w", treebind.Namespace, treebind.Name, err)
	}
	statefulSet := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace}}

	var plan replacementPlan
	result, err := controllerutil.CreateOrUpdate(ctx, r.Client, statefulSet, func() error {
		if err := notMadeForTheTreebind(statefulSet, treebind); err != nil {
			return err
		}
		if readErr != nil {
			if statefulSet.CreationTimestamp.IsZero() {
				return readErr
			}
			if err := keepAffinity(desired, statefulSet.Spec.Template.Spec.Affinity); err != nil {
				return err
			}
		}
		statefulSet.Labels = mergeMap(statefulSet.Labels, desired.Labels)
		if statefulSet.CreationTimestamp.IsZero() {
			statefulSet.Spec.Selector = desired.Spec.Selector
			statefulSet.Spec.ServiceName = desired.Spec.ServiceName
			statefulSet.Spec.PodManagementPolicy = desired.Spec.PodManagementPolicy
			statefulSet.Spec.UpdateStrategy = desired.Spec.UpdateStrategy
		}
		statefulSet.Spec.Replicas = desired.Spec.Replicas

		wanted := desired.Annotations[templateHashAnnotation]
		switch {
		case statefulSet.Annotations[templateHashAnnotation] == wanted:
			plan = finishedReplacement(statefulSet, r.clock())
		case statefulSet.CreationTimestamp.IsZero():
			// A new Treebind waits for nothing.
			plan = replacementPlan{write: true}
		default:
			var err error
			if plan, err = r.decideReplacement(ctx, treebind, statefulSet, desired.Spec.Template, wanted); err != nil {
				return err
			}
		}
		// A pass that kept the affinity has not written what the spec says of the placement.
		plan.unmarked = plan.unmarked || readErr != nil
		applyReplacement(statefulSet, desired, plan, treebind.Generation)
		return controllerutil.SetControllerReference(treebind, statefulSet, r.Scheme)
	})
	key := client.ObjectKeyFromObject(statefulSet)
	if err != nil {
		if plan.staggered {
			r.gate.release(key)
		}
		return nil, outcome, nil, fmt.Errorf("ensure StatefulSet %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	switch {
	case plan.staggered:
		r.gate.written(key)
	case plan.write:
		r.gate.rewritten(key, desired.Annotations[templateHashAnnotation], plan.keep)
	}
	logResult(ctx, "StatefulSet", key.String(), result)
	r.recordReplacement(treebind, plan)
	now := r.clock()
	own, _ := replacementCounts(statefulSet, now)
	outcome = replacementOutcome{waits: plan.wait, staggered: plan.staggered, recheck: recheckAfter(plan, own, now)}
	if onlyAPersonCures(readErr) {
		return statefulSet, outcome, nil, readErr
	}
	return statefulSet, outcome, readErr, nil
}

// errNotTheTreebinds is the error of an object of the name of a sync object that the Treebind does not control.
var errNotTheTreebinds = errors.New("an object of this name exists and is not the Treebind's")

// notMadeForTheTreebind returns an error when object is there and the Treebind is not its controller. A person who may
// create a Treebind, and may not change StatefulSets or Services, would otherwise have the operator change and own one
// that someone else made, by naming the Treebind after it.
func notMadeForTheTreebind(object metav1.Object, treebind *treebindv1alpha1.Treebind) error {
	if created := object.GetCreationTimestamp(); created.IsZero() || metav1.IsControlledBy(object, treebind) {
		return nil
	}
	return fmt.Errorf("%w: rename or delete it, or give the Treebind another name", errNotTheTreebinds)
}

func mergeMap(dst, src map[string]string) map[string]string {
	if dst == nil {
		dst = make(map[string]string, len(src))
	}
	maps.Copy(dst, src)
	return dst
}

func logResult(ctx context.Context, kind, name string, result controllerutil.OperationResult) {
	if result == controllerutil.OperationResultNone {
		return
	}
	logf.FromContext(ctx).Info("Applied sync object", "kind", kind, "name", name, "result", result)
}
