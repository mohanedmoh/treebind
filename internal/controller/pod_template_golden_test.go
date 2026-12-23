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
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// The pod template of a Treebind changes on an upgrade of the operator only on purpose (#87, docs/adr/0060). A template that
// is not byte for byte the one of the release before replaces the sync pod of every such Treebind at the upgrade, and the
// hash of the template is of its JSON, so a field that a new release adds, an order of the variables that changes, or a
// new version of k8s.io/api that writes a field of the template in another way replaces them as well, with nothing in the
// spec or the settings to say why. This test holds the templates of a few Treebinds, with fixed settings of the operator,
// to testdata/pod-templates.json, and fails on any change of one.

// goldenTemplatesFile holds the templates, and updateGoldenVariable is the variable that makes the test write them.
const (
	goldenTemplatesFile  = "pod-templates.json"
	updateGoldenVariable = "UPDATE_GOLDEN"
)

// goldenTemplate is a template as the file holds it: the hash that the annotation of the StatefulSet has, which decides
// whether the pod is replaced, and the template itself, so that a change shows where it is.
type goldenTemplate struct {
	TemplateHash string                 `json:"templateHash"`
	Template     corev1.PodTemplateSpec `json:"template"`
}

// goldenTreebinds are the Treebinds whose templates are held: the smallest one, one with every setting of the spec that
// reaches the template, the same one with the SELinux settings of spec.agent, and the smallest one of an operator that runs
// the sync pods under any user ID. The one with every setting stays without the SELinux settings, which came later, so that
// it holds that a Treebind which does not set them keeps its template. Their values are written here and not taken from
// the constants of other tests, so that a change of those does not look like a change of the template.
func goldenTreebinds() map[string]struct {
	treebind *treebindv1alpha1.Treebind
	settings agentSettings
} {
	settings := agentSettings{
		Image:         "ghcr.io/mohanedmoh/treebind-agent:v0.0.1",
		StatusIssuer:  "https://kubernetes.default.svc.cluster.local",
		StatusSubject: "system:serviceaccount:treebind-system:treebind-controller-manager",
	}
	smallest := func() *treebindv1alpha1.Treebind {
		return &treebindv1alpha1.Treebind{
			ObjectMeta: metav1.ObjectMeta{Name: "wiki", Namespace: "docs"},
			Spec: treebindv1alpha1.TreebindSpec{
				Repository: treebindv1alpha1.RepositorySpec{URL: "https://github.com/example/dashboards.git", Branch: "main"},
				Target:     treebindv1alpha1.TargetSpec{ClaimName: "wiki-data"},
				Sync:       treebindv1alpha1.SyncSpec{Direction: treebindv1alpha1.SyncDirectionBidirectional},
			},
		}
	}

	full := smallest()
	maxDeletions, maxPerHour := int32(25), int32(30)
	runAsUser, runAsGroup, fsGroup := int64(1000), int64(1000), int64(2000)
	full.Spec.Repository = treebindv1alpha1.RepositorySpec{
		URL: "ssh://git@git.example.com/team/dashboards.git", Branch: "release-$1", Path: "grafana/dashboards",
		Auth: &treebindv1alpha1.AuthSpec{
			SSHKeySecretRef:        &treebindv1alpha1.KeySelector{Name: "deploy-key", Key: "id_ed25519"},
			KnownHostsConfigMapRef: &treebindv1alpha1.KeySelector{Name: "known-hosts", Key: "known_hosts"},
			TokenSecretRef:         &treebindv1alpha1.KeySelector{Name: "token", Key: "token"},
		},
	}
	full.Spec.Target = treebindv1alpha1.TargetSpec{ClaimName: "wiki-data", SubPath: "team-a", MountPath: "/var/lib/grafana/"}
	full.Spec.Sync = treebindv1alpha1.SyncSpec{
		Direction: treebindv1alpha1.SyncDirectionBidirectional, Interval: &metav1.Duration{Duration: time.Minute},
		SettleTime: &metav1.Duration{Duration: 10 * time.Second}, MaxDeletions: &maxDeletions,
		ConflictPolicy: treebindv1alpha1.ConflictPolicyFollowLocal,
	}
	full.Spec.Paths = &treebindv1alpha1.PathsSpec{Include: []string{"*.json", "a$b/**"}, Exclude: []string{"tmp/"}}
	full.Spec.Commit = &treebindv1alpha1.CommitSpec{
		AuthorName: "Sync Bot", AuthorEmail: "sync@example.com", MessageTemplate: "sync: {{.Files}}", MaxPerHour: &maxPerHour,
		SecretScan: &treebindv1alpha1.SecretScanSpec{Mode: treebindv1alpha1.SecretScanDisabled, Exclude: []string{"fixtures/"}},
	}
	full.Spec.Placement.AppSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "wiki"}}
	full.Spec.Agent = &treebindv1alpha1.AgentSpec{
		Resources: &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
		},
		NodeSelector: map[string]string{"disktype": "ssd"},
		Tolerations: []corev1.Toleration{{
			Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "sync", Effect: corev1.TaintEffectNoSchedule,
		}},
		PriorityClassName: "background",
		ImagePullSecrets:  []corev1.LocalObjectReference{{Name: "registry-credentials"}},
		Labels:            map[string]string{"team": "writers"},
		Annotations:       map[string]string{"example.com/owner": "writers"},
		RunAsUser:         &runAsUser,
		RunAsGroup:        &runAsGroup,
		FSGroup:           &fsGroup,
	}

	withSELinux := full.DeepCopy()
	withSELinux.Spec.Agent.SELinuxOptions = &corev1.SELinuxOptions{Level: "s0:c26,c5"}
	withSELinux.Spec.Agent.SELinuxChangePolicy = new(corev1.SELinuxChangePolicyRecursive)

	// The verification of signatures puts a volume and an environment variable into the pod template. A Treebind that lists only
	// SSH signers must keep the template that it had before the OpenPGP keys came (docs/adr/0077), so that its sync pod is not
	// replaced by the upgrade.
	signedBySSH := smallest()
	signedBySSH.Spec.Repository.Verification = &treebindv1alpha1.VerificationSpec{
		AllowedSignersConfigMapRef: &treebindv1alpha1.KeySelector{Name: "ssh-signers", Key: "allowed_signers"},
	}
	signedByEither := signedBySSH.DeepCopy()
	signedByEither.Spec.Repository.Verification.OpenPGPKeysConfigMapRef = &treebindv1alpha1.KeySelector{Name: "pgp-keys", Key: "pgp-keys.asc"}

	// A GitHub App puts the key and a volume in memory for the token into the pod, and the numbers into its environment. Only a
	// Treebind that names one has them (docs/adr/0080).
	asApp := smallest()
	asApp.Spec.Repository.Auth = &treebindv1alpha1.AuthSpec{GitHubApp: &treebindv1alpha1.GitHubAppSpec{
		AppID: 123456, InstallationID: 7890123, PrivateKeySecretRef: treebindv1alpha1.KeySelector{Name: "dashboards-app", Key: "private-key.pem"},
	}}

	// Pull requests add one variable to the pod of a Treebind that asks for them, and nothing to any other (docs/adr/0082).
	asksForPullRequests := asApp.DeepCopy()
	asksForPullRequests.Spec.Sync.PullRequest = &treebindv1alpha1.PullRequestSpec{}

	// The call after a pull puts its settings, and the Secret when it has one, into the pod of a Treebind that asks for it, and nothing into
	// any other (docs/adr/0094).
	calls := smallest()
	calls.Spec.Hooks = &treebindv1alpha1.HooksSpec{PostPull: &treebindv1alpha1.PostPullHookSpec{
		Service: treebindv1alpha1.HookServiceSpec{Name: "node-red", Port: 1880}, Path: "/reload-flows",
	}}
	callsWithEverything := smallest()
	callsWithEverything.Spec.Hooks = &treebindv1alpha1.HooksSpec{PostPull: &treebindv1alpha1.PostPullHookSpec{
		Service: treebindv1alpha1.HookServiceSpec{Name: "home-assistant", Port: 8123}, Path: "/api/services/automation/reload?a=$1",
		Method: treebindv1alpha1.HookMethodPut, Headers: []treebindv1alpha1.HookHeader{{Name: "X-Reason", Value: "sync $(NAME)"}},
		Auth:    &treebindv1alpha1.HookAuthSpec{BearerTokenSecretRef: &treebindv1alpha1.KeySelector{Name: "home-assistant", Key: "api-token"}},
		Paths:   []string{"automations.yaml", "packages/**"},
		Payload: "ChangedPaths", Timeout: &metav1.Duration{Duration: 30 * time.Second},
	}}

	anyUserID := settings
	anyUserID.ArbitraryUserID = true
	return map[string]struct {
		treebind *treebindv1alpha1.Treebind
		settings agentSettings
	}{
		"the smallest Treebind":                                          {smallest(), settings},
		"a Treebind with every setting of the spec":                      {full, settings},
		"a Treebind with every setting of the spec and the SELinux ones": {withSELinux, settings},
		"the smallest Treebind, with any user ID set":                    {smallest(), anyUserID},
		"a Treebind that verifies the signatures of SSH":                 {signedBySSH, settings},
		"a Treebind that verifies the signatures of SSH and OpenPGP":     {signedByEither, settings},
		"a Treebind that authenticates as a GitHub App":                  {asApp, settings},
		"a Treebind that makes pull requests":                            {asksForPullRequests, settings},
		"a Treebind that calls its application":                          {calls, settings},
		"a Treebind that calls its application with every setting":       {callsWithEverything, settings},
	}
}

func TestThePodTemplateChangesOnlyOnPurpose(t *testing.T) {
	made := map[string]goldenTemplate{}
	for name, golden := range goldenTreebinds() {
		statefulSet, err := desiredStatefulSet(golden.treebind, golden.settings, corev1.ReadWriteOnce)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		made[name] = goldenTemplate{
			TemplateHash: statefulSet.Annotations[templateHashAnnotation], Template: statefulSet.Spec.Template,
		}
	}
	path := filepath.Join("testdata", goldenTemplatesFile)
	if os.Getenv(updateGoldenVariable) != "" {
		data, err := json.MarshalIndent(made, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", path)
		return
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var held map[string]json.RawMessage
	if err := json.Unmarshal(data, &held); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	names := make([]string, 0, len(made))
	for name := range made {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		want, found := held[name]
		if !found {
			t.Errorf("%s holds no template of %q: write it with %s=1", path, name, updateGoldenVariable)
			continue
		}
		got, err := json.MarshalIndent(made[name], "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, want, "", "  "); err != nil {
			t.Fatal(err)
		}
		if line, differs := firstDifference(indented.String(), string(got)); differs {
			t.Errorf("the pod template of %s is not the one of %s. Every sync pod of such a Treebind is replaced at the "+
				"upgrade to this release, a few at a time (docs/adr/0060). If that is meant, say what changes and why in "+
				"the upgrade notes (docs/agent-status.md#upgrading-the-operator) and write the file again with "+
				"%s=1 go test ./internal/controller -run %s. The first line that differs:\n%s",
				name, path, updateGoldenVariable, t.Name(), line)
		}
	}
	for name := range held {
		if _, made := made[name]; !made {
			t.Errorf("%s holds a template of %q, which the test does not make", path, name)
		}
	}
}

// sha256Hex matches a hash of a template, which changes with any line of it.
var sha256Hex = regexp.MustCompile(`[0-9a-f]{64}`)

// firstDifference returns the first line of two texts that differs, as both have it, and whether there is one. A line
// that differs only in a hash says only that something else differs, so the first line that differs otherwise is the one
// returned, and a hash only when nothing else differs.
func firstDifference(want, got string) (string, bool) {
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	first := -1
	for i := range max(len(wantLines), len(gotLines)) {
		var was, is string
		if i < len(wantLines) {
			was = wantLines[i]
		}
		if i < len(gotLines) {
			is = gotLines[i]
		}
		if was == is {
			continue
		}
		if first < 0 {
			first = i
		}
		if sha256Hex.ReplaceAllString(was, "") != sha256Hex.ReplaceAllString(is, "") {
			first = i
			break
		}
	}
	if first < 0 {
		return "", false
	}
	line := func(lines []string) string {
		if first < len(lines) {
			return strings.TrimSpace(lines[first])
		}
		return "(none)"
	}
	return "  line " + strconv.Itoa(first+1) + ", held: " + line(wantLines) + "\n  line " + strconv.Itoa(first+1) +
		", made: " + line(gotLines), true
}
