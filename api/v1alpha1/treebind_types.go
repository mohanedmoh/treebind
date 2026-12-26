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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SyncDirection says which way changes flow between the repository and the
// volume.
// +kubebuilder:validation:Enum=pull;bidirectional
type SyncDirection string

const (
	// SyncDirectionPull mirrors the repository into the volume. Local edits are
	// never committed or pushed.
	SyncDirectionPull SyncDirection = "pull"
	// SyncDirectionBidirectional also commits the application's edits and
	// pushes them to the repository.
	SyncDirectionBidirectional SyncDirection = "bidirectional"
)

// ConflictPolicy says which side wins when the repository and the volume have
// both changed the same file.
// +kubebuilder:validation:Enum=followRemote;followLocal
type ConflictPolicy string

const (
	// ConflictPolicyFollowRemote keeps the repository's version.
	ConflictPolicyFollowRemote ConflictPolicy = "followRemote"
	// ConflictPolicyFollowLocal keeps the version on the volume.
	ConflictPolicyFollowLocal ConflictPolicy = "followLocal"
)

// PlacementMode says where the sync pod runs in relation to the application
// that uses the volume.
// +kubebuilder:validation:Enum=standalone;sidecar
type PlacementMode string

const (
	// PlacementModeStandalone runs the sync pod on its own, next to the
	// application's pods when the claim is ReadWriteOnce.
	PlacementModeStandalone PlacementMode = "standalone"
	// PlacementModeSidecar runs the sync container inside the application's own
	// pods, which is how a ReadWriteOncePod claim can be shared.
	PlacementModeSidecar PlacementMode = "sidecar"
)

// KeySelector names a key in a Secret or ConfigMap. The object is always in
// the same namespace as the Treebind, so a Treebind cannot read another
// namespace's data.
type KeySelector struct {
	// name is the name of the Secret or ConfigMap.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// key is the key inside the Secret or ConfigMap that holds the value.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// AuthSpec holds the credentials the agent uses to reach the repository. The
// Secret and ConfigMap are mounted into the agent pod, so the operator never
// reads their contents.
type AuthSpec struct {
	// sshKeySecretRef points to the Secret key that holds the private SSH key.
	// It is required when the repository url uses ssh://.
	// +optional
	SSHKeySecretRef *KeySelector `json:"sshKeySecretRef,omitempty"`

	// knownHostsConfigMapRef points to the ConfigMap key that holds the
	// known_hosts entries used to verify the Git host. It is required when the
	// repository url uses ssh://, because host keys are always verified.
	// +optional
	KnownHostsConfigMapRef *KeySelector `json:"knownHostsConfigMapRef,omitempty"`

	// tokenSecretRef points to the Secret key that holds a token for an https://
	// repository, such as a fine-grained personal access token of GitHub or a
	// project access token of GitLab. The agent gives it as the password of the
	// user that username names, and only to the host, the scheme and the port of
	// url, and reads it again at every sync, so a rotated Secret is used without a
	// restart. It is not set together with sshKeySecretRef, and only with an
	// https:// url.
	// +optional
	TokenSecretRef *KeySelector `json:"tokenSecretRef,omitempty"`

	// username is the user name that goes with the token of tokenSecretRef, for a
	// host that needs a particular one: the name of a deploy token of GitLab, or
	// x-token-auth for an access token of Bitbucket Cloud. It is x-access-token when
	// this is not set, which GitHub and GitLab take with every other token.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="self.matches('^[!-9;-~]+$')",message="username must not have a colon, a space, a control character or a letter beyond ASCII"
	Username string `json:"username,omitempty"`

	// githubApp makes the sync authenticate as a GitHub App that is installed on the
	// account of the repository, for an https:// repository of GitHub or of GitHub
	// Enterprise. The agent makes a token of the installation, limited to this one
	// repository and to the right to read for a Treebind that only pulls and to
	// read and write for one that syncs in both directions, and renews it before it
	// ends, so there is no token to make or to rotate. It is not set together with
	// sshKeySecretRef or tokenSecretRef.
	// +optional
	GitHubApp *GitHubAppSpec `json:"githubApp,omitempty"`
}

// GitHubAppSpec says which GitHub App, and which installation of it, the agent
// authenticates as, and where the private key of the App is. The operator mounts
// the Secret and never reads it.
type GitHubAppSpec struct {
	// appID is the number that GitHub gives the App, which the settings page of the
	// App shows as its App ID.
	// +required
	// +kubebuilder:validation:Minimum=1
	AppID int64 `json:"appID"`

	// installationID is the number of the installation of the App on the account that
	// owns the repository, which the address of the settings page of the installation
	// ends with.
	// +required
	// +kubebuilder:validation:Minimum=1
	InstallationID int64 `json:"installationID"`

	// privateKeySecretRef points to the Secret key that holds a private key of the
	// App in PEM form, as GitHub gives it. The key is read again at every token, so a
	// rotated key is used without a restart.
	// +required
	PrivateKeySecretRef KeySelector `json:"privateKeySecretRef"`
}

// RepositorySpec describes the Git repository to sync with.
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.tokenSecretRef) || !has(self.auth.sshKeySecretRef)",message="auth.tokenSecretRef and auth.sshKeySecretRef must not both be set: a repository takes a token over https:// or a key over ssh://"
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.tokenSecretRef) || (isURL(self.url) && url(self.url).getScheme() == 'https')",message="auth.tokenSecretRef needs an https:// url: a token is never sent over another transport"
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.username) || has(self.auth.tokenSecretRef)",message="auth.username needs auth.tokenSecretRef: it is the user name that goes with the token"
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.githubApp) || !has(self.auth.sshKeySecretRef)",message="auth.githubApp and auth.sshKeySecretRef must not both be set: a repository takes one way to authenticate"
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.githubApp) || !has(self.auth.tokenSecretRef)",message="auth.githubApp and auth.tokenSecretRef must not both be set: a repository takes one way to authenticate"
// +kubebuilder:validation:XValidation:rule="!has(self.auth) || !has(self.auth.githubApp) || (self.url.matches(r'^https://[^/@?#]+/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+(\\.git)?/?$') && !self.url.matches(r'^https://[^/]+/\\.{1,2}/') && !self.url.matches(r'/(\\.{1,2}|\\.{0,2}\\.git)/?$'))",message="auth.githubApp needs an address of the form https://host/owner/name: the token of the App is for that one repository, and is never sent over another transport"
// +kubebuilder:validation:XValidation:rule="!isURL(self.url) || url(self.url).getScheme() != 'ssh' || (has(self.auth) && has(self.auth.sshKeySecretRef) && has(self.auth.knownHostsConfigMapRef))",message="an ssh:// repository needs auth.sshKeySecretRef and auth.knownHostsConfigMapRef; host keys are always verified"
type RepositorySpec struct {
	// url is the address of the repository, for example
	// ssh://git@github.com/acme/dashboards.git. The scheme must be explicit and
	// in lower case, because Git refuses it in capitals, and the address has to
	// name a host; the scp-style git@host:path shorthand is not accepted.
	// http:// is refused, because Git over plain http sends the files and any
	// credential in the clear (docs/adr/0069). Credentials never go in the URL:
	// they are supplied through auth.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getScheme() in ['ssh', 'https', 'http']",message="url must use an explicit ssh:// or https:// scheme; scp-style host:path is not accepted"
	// +kubebuilder:validation:XValidation:rule="!isURL(self) || (self.matches('^(ssh|https|http)://') && url(self).getHostname() != '')",message="url must start with ssh:// or https:// in lower case and name a host"
	// +kubebuilder:validation:XValidation:rule="!isURL(self) || url(self).getScheme() != 'http'",message="url must not use http://: Git over plain http sends the files and any credential in the clear; use ssh:// or https://"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'[\\x00-\\x20\\x7f]')",message="url must not contain whitespace or control characters"
	// +kubebuilder:validation:XValidation:rule="!self.matches('^[a-zA-Z][a-zA-Z0-9+.-]*://[^/@]*:[^/@]*@')",message="url must not embed a password; supply credentials through auth"
	// +kubebuilder:validation:XValidation:rule="!self.matches('^https?://[^/]*@')",message="http and https urls must not embed credentials; supply credentials through auth"
	URL string `json:"url"`

	// branch is the branch to follow. The repository's default branch is used
	// when it is empty.
	// +optional
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="!self.contains('..') && !self.contains('@{') && !self.startsWith('-') && !self.startsWith('/') && !self.endsWith('.lock') && !self.endsWith('/')",message="branch must not contain '..' or '@{', start with '-' or '/', or end with '.lock' or '/'"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'[\\x00-\\x20\\x7f~^:?*\\[\\\\]') && !self.contains('//') && self != '@' && !self.matches(r'(^|/)\\.') && !self.endsWith('.')",message="branch must not contain whitespace, control characters, '~', '^', ':', '?', '*', '[' or a backslash, nor '//', a component that starts with '.', or a trailing '.'"
	Branch string `json:"branch,omitempty"`

	// path is a directory inside the repository. Only that directory is synced
	// with the volume: its files are the files of the synced directory, at the
	// root of it (target.subPath, or the whole claim), and nothing else of the
	// repository is written to the volume. The patterns of paths are relative to
	// it. The whole repository is used when it is empty. The branch has to have
	// the directory when the Treebind starts, so that a mistake in the name does
	// not make the agent commit the application's files into a new directory of
	// the repository. A commit of the agent changes the files of the directory
	// and nothing outside it.
	//
	// A volume that is synced with the whole repository is not changed to
	// sync only a directory of it, nor the other way round: the agent refuses
	// to start it, with every file where it is, and says how to keep what is
	// there and how to start again.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('/') && self != '.' && !self.contains('\\\\') && !self.contains('//') && !('..' in self.split('/'))",message="path must be relative, must not be '.' and must not contain '..', '//' or a backslash"
	// +kubebuilder:validation:XValidation:rule="!self.endsWith('/') && !('.' in self.split('/')) && !('.git' in self.split('/'))",message="path must not end with '/' or contain a '.' or '.git' segment"
	Path string `json:"path,omitempty"`

	// auth names the credentials for the repository.
	// +optional
	Auth *AuthSpec `json:"auth,omitempty"`

	// verification makes the agent apply a commit that it pulls only when a key that the Treebind lists signed it. Before it
	// writes a file of an update to the volume, for the first checkout and for every later pull alike, it checks the signature
	// of the commit that the update would make the tip of the directory: the tip of the branch, and for a repository.path the
	// tip of the repository and not the commit that the agent made of the directory. An update whose tip is not signed, or is
	// signed by another key, is not applied, and nothing is written for it: Synced is False with VerificationFailed, the log
	// of the sync pod says why, and the next pull asks again and finds the update once a listed key signs it or the key is
	// listed. Only the tip is checked, not the commits before it: sign the tip, as a merge or a push by a person who holds a
	// listed key does. A signature is SSH or OpenPGP, and is checked against the list of its own format. Without the field, the
	// commits that are pulled are not checked (docs/adr/0076 and 0077).
	// +optional
	Verification *VerificationSpec `json:"verification,omitempty"`

	// webhook makes the agent take the webhook of the Git host: a push to the repository is a pull that comes at once, and not at
	// the next interval. The operator receives the deliveries and forwards them, and the agent checks the signature with the
	// secret and asks for the pull (docs/adr/0087). A webhook only says that something changed: nothing of what it carries is
	// applied, and the polls at the interval go on as they were, so that a delivery that is lost costs nothing but the wait.
	// +optional
	Webhook *WebhookSpec `json:"webhook,omitempty"`
}

// WebhookProvider is the Git host that signs the deliveries of a webhook.
// +kubebuilder:validation:Enum=GitHub;GitLab;Gitea
type WebhookProvider string

const (
	// WebhookProviderGitHub signs the body of a delivery with HMAC-SHA256 (X-Hub-Signature-256).
	WebhookProviderGitHub WebhookProvider = "GitHub"
	// WebhookProviderGitLab sends the secret as it is (X-Gitlab-Token), which is no signature of the body: use https.
	WebhookProviderGitLab WebhookProvider = "GitLab"
	// WebhookProviderGitea signs the body of a delivery with HMAC-SHA256 (X-Gitea-Signature). Forgejo does the same.
	WebhookProviderGitea WebhookProvider = "Gitea"
)

// WebhookSpec names the Git host that sends the webhook and the secret that its deliveries are checked with.
type WebhookSpec struct {
	// provider is the Git host, which decides the headers that the agent reads the signature and the event from. It is not
	// guessed from the address of the repository, which a host that runs on its own name does not give away.
	// +required
	Provider WebhookProvider `json:"provider"`

	// secretRef points to the Secret key that holds the secret that the Git host signs its deliveries with, as it is written in
	// the settings of the webhook there. A line break at the end of the value is not part of the secret. The operator mounts the
	// Secret in the container of the agent, which reads it at each delivery, so that a secret that is changed is used at once;
	// the operator never reads it. The Secret does not have to be there for the Treebind to sync: until it is, the agent cannot
	// check a delivery and answers that it cannot, and the polls go on.
	// +required
	SecretRef KeySelector `json:"secretRef"`
}

// VerificationSpec names the signers whose commits the agent applies (docs/adr/0076 and 0077).
// +kubebuilder:validation:XValidation:rule="has(self.allowedSignersConfigMapRef) || has(self.openPGPKeysConfigMapRef)",message="verification needs allowedSignersConfigMapRef, openPGPKeysConfigMapRef or both"
type VerificationSpec struct {
	// allowedSignersConfigMapRef points to the ConfigMap key that holds the allowed signers of SSH signatures, in the format of
	// the gpg.ssh.allowedSignersFile of Git (see ALLOWED SIGNERS in ssh-keygen(1)): a line of a principal, an optional list of
	// options, and a public key, for each key that may sign. The agent reads the file at every pull, so a key that is added or
	// taken off is used at the next one, without a restart. A file that is missing, empty or unreadable refuses every update
	// that is signed with SSH: the agent never applies one that it cannot check.
	// +optional
	AllowedSignersConfigMapRef *KeySelector `json:"allowedSignersConfigMapRef,omitempty"`

	// openPGPKeysConfigMapRef points to the ConfigMap key that holds the OpenPGP public keys that may sign, armored, as
	// gpg --armor --export writes them, one block or more. It is read like the allowed signers. A commit of a key that has
	// expired or is revoked is not applied. A Git host that signs what its merge button makes has a key for it: listing that key
	// trusts everyone whom the host lets merge. For github.com it is https://github.com/web-flow.gpg.
	// +optional
	OpenPGPKeysConfigMapRef *KeySelector `json:"openPGPKeysConfigMapRef,omitempty"`
}

// TargetSpec describes the volume the files live on. claimName and subPath
// are immutable because together they name the synced directory; retargeting
// a live Treebind would mix the histories of two directories.
// +kubebuilder:validation:XValidation:rule="self.claimName == oldSelf.claimName",message="claimName is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.subPath) == has(oldSelf.subPath) && (!has(self.subPath) || self.subPath == oldSelf.subPath)",message="subPath is immutable"
type TargetSpec struct {
	// claimName is the name of an existing PersistentVolumeClaim in the same
	// namespace as the Treebind. It cannot be changed after creation.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	ClaimName string `json:"claimName"`

	// subPath is a directory inside the claim. Only that directory is synced
	// with the repository. The whole claim is used when it is empty. It cannot
	// be changed after creation.
	//
	// The sync agent keeps its Git directory and the rest of its own state in a
	// directory called .treebind at the root of the claim. With a subPath it is
	// beside the synced directory, so an application that mounts the claim with
	// the same subPath does not see it. Without one it is inside the synced
	// directory, where the application can see it. So an application should mount
	// only the subPath, and the subPath cannot start with .treebind.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('/') && self != '.' && !self.contains('\\\\') && !self.contains('//') && !('..' in self.split('/'))",message="subPath must be relative, must not be '.' and must not contain '..', '//' or a backslash"
	// +kubebuilder:validation:XValidation:rule="!self.endsWith('/') && !('.' in self.split('/')) && !('.git' in self.split('/'))",message="subPath must not end with '/' or contain a '.' or '.git' segment"
	// +kubebuilder:validation:XValidation:rule="self.split('/')[0] != '.treebind'",message="subPath must not start with '.treebind', which the sync agent keeps for its own state"
	SubPath string `json:"subPath,omitempty"`

	// mountPath is where the claim is mounted inside the sync container. It
	// does not affect where the application mounts the claim.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="self.startsWith('/') && !('..' in self.split('/'))",message="mountPath must be an absolute path without '..'"
	// +kubebuilder:validation:XValidation:rule="!self.contains('//') && !('.' in self.split('/')) && !self.matches('^/(bin|dev|etc|home|ko-app|lib|lib64|proc|root|run|sbin|sys|tmp|usr)(/|$)') && !self.matches('^/(var(/run)?/?)?$') && !self.startsWith('/var/run/')",message="mountPath must not be '/', hold '//' or a '.' segment, or be on or above a directory of the agent image such as /etc, /usr or /ko-app: the files of the claim would take the place of the agent's programs, certificates or credentials"
	MountPath string `json:"mountPath,omitempty"`
}

// SyncSpec controls when and in which direction files are synced.
type SyncSpec struct {
	// direction is pull for a read-only mirror, or bidirectional to also commit
	// and push the application's edits.
	// +required
	Direction SyncDirection `json:"direction"`

	// interval is how often the agent polls the repository for new commits.
	// +optional
	// +kubebuilder:default="30s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="interval must be at least 1s"
	Interval *metav1.Duration `json:"interval,omitempty"`

	// maxDeletions is the most files that one update may remove from the directory. An update that
	// would remove more is not applied: the agent says so, and asks again at every interval. The
	// agent applies up to 100 when this is not set. Raise it to let through an update that removes
	// more files, or remove the files yourself. An update that would leave the repository with no
	// file at all is refused whatever this says.
	//
	// It guards the repository as well: when the directory loses more than half of its files, and more
	// of them than this, or nearly all of them, nothing is committed until you say that it is meant.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2147483647
	MaxDeletions *int32 `json:"maxDeletions,omitempty"`

	// settleTime is the quiet period after the last local edit before the agent
	// commits, so a file that is still being written is not committed half done.
	// +optional
	// +kubebuilder:default="5s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="settleTime must be at least 1s"
	SettleTime *metav1.Duration `json:"settleTime,omitempty"`

	// conflictPolicy says which side wins when both changed the same file. It has no effect with
	// direction pull, which makes no commits: there, an update that would write over a file that
	// was changed on the volume is not applied.
	// +optional
	// +kubebuilder:default=followRemote
	ConflictPolicy ConflictPolicy `json:"conflictPolicy,omitempty"`

	// pullRequest makes the agent send the commits that it makes to a branch of its own and open a pull request of that branch
	// into the branch that it follows, so that a person merges them, in place of pushing to the followed branch. It is for a
	// repository that does not take the push of the agent, as one with a protected branch, and for one where a person wants to look
	// at the changes of the application before they reach the branch. It needs sync.direction bidirectional and a GitHub App
	// (repository.auth.githubApp) that has the permission to make pull requests, and it does not go with repository.path. The
	// pull request has a fixed title and text, so nothing that a person wrote goes out in the name of the App. It does not make the
	// branch safe: the App keeps the right to write to the repository, and only a protection rule that requires a review, which
	// the App may not bypass, keeps the commits off the followed branch (docs/adr/0082).
	// +optional
	PullRequest *PullRequestSpec `json:"pullRequest,omitempty"`
}

// PullRequestSpec turns on pull requests, and says where the commits of the agent go.
type PullRequestSpec struct {
	// branch is the branch of the agent's own that the commits are sent to, and that the pull request is made from: the pull request
	// is into repository.branch, which has to be set when this is. It is treebind/<namespace>/<name> when it is empty, which is a
	// branch of this Treebind only. Name a new branch: one that is there already and that the followed branch contains is taken over.
	// Removing sync.pullRequest, or naming another branch, leaves the open pull request and its branch behind, and the commits that
	// wait are pushed to the followed branch when it takes them (docs/pull-requests.md). It is not the branch that is
	// followed, in another case or in the directory of it: the agent never writes over what it did not push there, and it replaces
	// this branch with a lease over the commit that it pushed last when a pull makes its commits again.
	// +optional
	// +kubebuilder:validation:MaxLength=200
	// +kubebuilder:validation:XValidation:rule="!self.contains('..') && !self.contains('@{') && !self.startsWith('-') && !self.startsWith('/') && !self.endsWith('.lock') && !self.endsWith('/')",message="branch must not contain '..' or '@{', start with '-' or '/', or end with '.lock' or '/'"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'[\\x00-\\x20\\x7f~^:?*\\[\\\\]') && !self.contains('//') && self != '@' && !self.matches(r'(^|/)\\.') && !self.endsWith('.')",message="branch must not contain whitespace, control characters, '~', '^', ':', '?', '*', '[' or a backslash, nor '//', a component that starts with '.', or a trailing '.'"
	Branch string `json:"branch,omitempty"`
}

// CommitSpec controls the commits the agent creates from local edits. Every commit is by one author, who is also
// its committer, so that a commit of the agent is easy to tell from one by a person, and a name and an email are
// set together or not at all. The agent has a default for what is not set: the author treebind-bot, with an
// email that cannot exist, and the message "treebind: sync {{.Files}}". The agent is the judge of every
// value, and the rules here refuse what it could never use, so that the mistake is found when the Treebind is
// written, and not when the first commit fails (docs/adr/0031).
// +kubebuilder:validation:XValidation:rule="has(self.authorName) == has(self.authorEmail)",message="authorName and authorEmail must be set together"
type CommitSpec struct {
	// authorName is the name recorded as the author of every commit. Git drops a newline, '<' and '>' anywhere in a
	// name, and a space, a control character and any of . , : ; " ' \ from its ends, so a name with one of them is
	// refused: the commits would say another name than the one written here.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'[<>\\x00-\\x1f\\x7f]')",message="authorName must not contain '<', '>' or a control character such as a newline"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'^[\\x00-\\x20.,:;\\x22\\x27\\x5c]|[\\x00-\\x20.,:;\\x22\\x27\\x5c]$')",message="authorName must not start or end with a space or one of . , : ; \" ' \\, which Git drops"
	AuthorName string `json:"authorName,omitempty"`

	// authorEmail is the email recorded as the author of every commit. It is one bare address, such as
	// bot@example.org, with no name and no comment.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:XValidation:rule="self.matches(r'^[^@\\s]+@[^@\\s]+$')",message="authorEmail must be an address of the form name@host, with no space"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'[<>()\\x00-\\x1f\\x7f]')",message="authorEmail must be a bare address: no name, no comment, no '<' or '>' and no control character"
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'^[.,:;\\x22\\x27\\x5c]|[.,:;\\x22\\x27\\x5c]$')",message="authorEmail must not start or end with one of . , : ; \" ' \\, which Git drops"
	AuthorEmail string `json:"authorEmail,omitempty"`

	// messageTemplate is the commit message, as a Go text/template. {{.Files}} is the path of the file when the
	// commit holds one, and else how many there are, as in "3 files"; {{.Count}} is the number alone. It is
	// "treebind: sync {{.Files}}" when this is not set. Only the built-in functions of the package are there, so a
	// template cannot run a program or read a file. The whitespace around the message is trimmed, and the first line
	// is the subject.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=4096
	// +kubebuilder:validation:XValidation:rule="!self.matches(r'\\x00')",message="messageTemplate must not contain a NUL"
	MessageTemplate string `json:"messageTemplate,omitempty"`

	// maxPerHour is the most commits that the agent makes in an hour, the commits of the files that the application
	// changed and the commits that resolving a conflict makes, counted together. At the limit the agent makes no
	// more commits until one of the commits of the hour is an hour old: the changes stay on the volume, and the
	// Commit check says TooManyCommits. It is what stops a loop that the agent cannot tell from the application's own
	// work, such as an application that answers what a pull brings, from making commits for ever. Raise it when the
	// application really writes that often.
	// +optional
	// +kubebuilder:default=60
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	MaxPerHour *int32 `json:"maxPerHour,omitempty"`

	// secretScan controls the scan for secrets of what the agent commits, which is on unless it says otherwise. The agent
	// scans every file that it is to commit, up to 10 MiB, with the rules of gitleaks for tokens of a known form and
	// private keys; the rule generic-api-key, which finds a value that looks random beside a name such as password, is
	// off. A file in which the scan finds what the version of the file in the repository does not hold is left out of the
	// commits, and the other files are committed and pushed. The FilesLeftOut condition counts such a file with the reason
	// SecretFound, and the log of the sync pod, its report and the message of every commit made meanwhile name the file
	// and the rule, never what was found. A larger file is committed without a scan, and the message of its commit says
	// so. The settings come from the Treebind only, never from the repository or a comment in a file (docs/adr/0055).
	// +optional
	SecretScan *SecretScanSpec `json:"secretScan,omitempty"`

	// largeFiles limits the size of a file that the agent commits, which is on unless it says otherwise. A changed file that
	// is larger than maxMiB is left out of the commits, and the other files are committed and pushed: a Git host refuses a
	// push that holds a file above its limit, and a later commit that removes the file does not help. The agent only looks at
	// the size of the file and does not read it. The FilesLeftOut condition counts such a file with the reason FileTooLarge,
	// the log of the sync pod and its report name the file and its size, and every commit made meanwhile ends with a line
	// that names the file and the limit. A file that the repository holds already and that grew past the limit is left out
	// too, and the repository keeps the version that it has. A file that is renamed or rotated above the limit is removed
	// under its old name in the repository and left out under the new one. A file is committed again once it is not larger
	// than the limit and has settled, and one that spec.paths leaves out is not synced at all (docs/adr/0073).
	// +optional
	LargeFiles *LargeFilesSpec `json:"largeFiles,omitempty"`

	// signing signs the commits that the agent pushes, so that a Git host can show them as verified and a repository can
	// require signed commits: the commits of the files that the application changed and the commits that resolving a conflict
	// makes. Nothing is committed unsigned in place of a signed commit: with a key that cannot be used, the agent commits
	// nothing new and says SigningFailed. Without it, the commits are not signed (docs/adr/0075).
	// +optional
	Signing *SigningSpec `json:"signing,omitempty"`
}

// SigningSpec names the key that the agent signs its commits with (docs/adr/0075).
type SigningSpec struct {
	// sshKeySecretRef points to the Secret key that holds an SSH private key with no passphrase, in the OpenSSH format and
	// with its final newline. The commits show as verified at the Git host once its public key is registered there as a
	// signing key of the account of spec.commit.authorEmail. The agent reads the key at every commit, so a rotated Secret is
	// used without a restart.
	// +required
	SSHKeySecretRef KeySelector `json:"sshKeySecretRef"`
}

// LargeFilesMode says what the agent does with a changed file that is larger than the limit.
// +kubebuilder:validation:Enum=leaveOut;disabled
type LargeFilesMode string

const (
	// LargeFilesLeaveOut leaves a file that is larger than the limit out of the commits.
	LargeFilesLeaveOut LargeFilesMode = "leaveOut"
	// LargeFilesDisabled commits every file, whatever its size.
	LargeFilesDisabled LargeFilesMode = "disabled"
)

// LargeFilesSpec limits the size of a file that the agent commits (docs/adr/0073).
type LargeFilesSpec struct {
	// mode is leaveOut, the default, to leave a file that is larger than maxMiB out of the commits, or disabled, to commit
	// every file whatever its size, for a Git host that takes large files.
	// +optional
	// +kubebuilder:default=leaveOut
	Mode LargeFilesMode `json:"mode,omitempty"`

	// maxMiB is the size, in MiB, above which a file is left out: a file of exactly that size is committed. The default of 100
	// is where GitHub refuses a push, and hosts differ, so give the limit of yours.
	// +optional
	// +kubebuilder:default=100
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1024
	MaxMiB *int32 `json:"maxMiB,omitempty"`
}

// SecretScanMode says what the agent does with a changed file that holds what looks like a secret.
// +kubebuilder:validation:Enum=leaveOut;disabled
type SecretScanMode string

const (
	// SecretScanLeaveOut leaves a file that holds what looks like a secret out of the commits.
	SecretScanLeaveOut SecretScanMode = "leaveOut"
	// SecretScanDisabled commits every file without a scan.
	SecretScanDisabled SecretScanMode = "disabled"
)

// SecretScanSpec controls the scan for secrets of what the agent commits (docs/adr/0055).
type SecretScanSpec struct {
	// mode is leaveOut, the default, to leave a file with a new finding out of the commits, or disabled, to commit every
	// file without a scan.
	// +optional
	// +kubebuilder:default=leaveOut
	Mode SecretScanMode `json:"mode,omitempty"`

	// exclude lists the patterns of the files that are committed without a scan, such as test fixtures that hold keys
	// that are not secret. The patterns are those of spec.paths.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.map(p, size(p)).sum() <= 16384",message="the patterns of a list must have at most 16384 characters in all"
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !('..' in self.split('/'))",message="patterns must be relative and must not contain '..'"
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('!')",message="patterns must not start with '!': there is no negation; write '\\!' for a name that starts with '!'"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'\\x00')",message="patterns must not contain a NUL"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'(^|/)\\.?/|(^|/)\\.$')",message="patterns must not have an empty or '.' segment"
	// +kubebuilder:validation:items:XValidation:rule="self.matches(r'^(?:(?:\\*\\*|\\*?(?:(?:\\\\[^/]|\\[(?:[!^](?:\\]|\\\\[^/]|[^\\\\\\[\\]/])|\\]|\\\\[^/]|[^\\\\\\[\\]/!^])(?:\\\\[^/]|[^\\\\\\[\\]/])*\\]|[^\\\\\\[*/])\\*?)*)(?:/|$))+$')",message="patterns must close each '[' within its segment, must have no '[' or '/' in a class and no '\\' at the end or before a '/', and may have '**' only as a whole segment"
	Exclude []string `json:"exclude,omitempty"`
}

// PathsSpec limits which files of the synced directory the agent commits. The files of the
// repository are written to the volume as they are. A pattern is a line of a .gitignore file,
// relative to the synced directory: "*", "?", "[...]", "\" and "**" as Git reads them, with no
// negation and no comment, and with spaces kept. A pattern is refused when it starts with '/' or
// '!', has an empty, '.' or '..' segment, ends with '\' or has one before a '/', leaves a '['
// open in its segment, has a '[' or a '/' inside a class (classes like [:alpha:] are not
// supported), or has a '**' that is not a whole segment. Whatever the lists say, the agent never
// commits some files, such as those of .git and files named like secrets (docs/adr/0022).
type PathsSpec struct {
	// include lists the patterns of the files to commit. Every file is included when the
	// list is empty.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.map(p, size(p)).sum() <= 16384",message="the patterns of a list must have at most 16384 characters in all"
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !('..' in self.split('/'))",message="patterns must be relative and must not contain '..'"
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('!')",message="patterns must not start with '!': there is no negation; write '\\!' for a name that starts with '!'"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'\\x00')",message="patterns must not contain a NUL"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'(^|/)\\.?/|(^|/)\\.$')",message="patterns must not have an empty or '.' segment"
	// +kubebuilder:validation:items:XValidation:rule="self.matches(r'^(?:(?:\\*\\*|\\*?(?:(?:\\\\[^/]|\\[(?:[!^](?:\\]|\\\\[^/]|[^\\\\\\[\\]/])|\\]|\\\\[^/]|[^\\\\\\[\\]/!^])(?:\\\\[^/]|[^\\\\\\[\\]/])*\\]|[^\\\\\\[*/])\\*?)*)(?:/|$))+$')",message="patterns must close each '[' within its segment, must have no '[' or '/' in a class and no '\\' at the end or before a '/', and may have '**' only as a whole segment"
	Include []string `json:"include,omitempty"`

	// exclude lists the patterns of the files never to commit, for example build output.
	// An exclude wins over an include.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.map(p, size(p)).sum() <= 16384",message="the patterns of a list must have at most 16384 characters in all"
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !('..' in self.split('/'))",message="patterns must be relative and must not contain '..'"
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('!')",message="patterns must not start with '!': there is no negation; write '\\!' for a name that starts with '!'"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'\\x00')",message="patterns must not contain a NUL"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'(^|/)\\.?/|(^|/)\\.$')",message="patterns must not have an empty or '.' segment"
	// +kubebuilder:validation:items:XValidation:rule="self.matches(r'^(?:(?:\\*\\*|\\*?(?:(?:\\\\[^/]|\\[(?:[!^](?:\\]|\\\\[^/]|[^\\\\\\[\\]/])|\\]|\\\\[^/]|[^\\\\\\[\\]/!^])(?:\\\\[^/]|[^\\\\\\[\\]/])*\\]|[^\\\\\\[*/])\\*?)*)(?:/|$))+$')",message="patterns must close each '[' within its segment, must have no '[' or '/' in a class and no '\\' at the end or before a '/', and may have '**' only as a whole segment"
	Exclude []string `json:"exclude,omitempty"`
}

// HooksSpec is what the agent does around the steps of the sync.
type HooksSpec struct {
	// postPull makes the agent call the application after a pull that changed files on the volume, so that it reads them again.
	// +optional
	PostPull *PostPullHookSpec `json:"postPull,omitempty"`
}

// HookMethod is the method of the request that a hook makes.
// +kubebuilder:validation:Enum=POST;PUT
type HookMethod string

const (
	// HookMethodPost sends the request with POST.
	HookMethodPost HookMethod = "POST"
	// HookMethodPut sends the request with PUT.
	HookMethodPut HookMethod = "PUT"
)

// HookPayload is what the body of the request of a hook is.
// +kubebuilder:validation:Enum=None;ChangedPaths
type HookPayload string

const (
	// HookPayloadNone sends no body.
	HookPayloadNone HookPayload = "None"
	// HookPayloadChangedPaths sends a JSON object with the name of the Treebind, the commit and the files that changed.
	HookPayloadChangedPaths HookPayload = "ChangedPaths"
)

// PostPullHookSpec is a plain HTTP request to a Service of the namespace of the Treebind (docs/adr/0094). The agent makes it after
// a pull that changed files on the volume, the first checkout included, and between two pulls, so that no file changes while the
// application reads them. A 2xx answer is a success. Anything else is tried again after 10 seconds, then after longer waits up to 5
// minutes, until it goes well, also by an agent that has started again meanwhile: the HookFailed condition says why, and neither
// Synced nor Ready changes. The application can be called more than once for the same files. One request reaches one pod of the
// Service.
type PostPullHookSpec struct {
	// service is the Service that is called, which has to be in the namespace of the Treebind.
	// +required
	Service HookServiceSpec `json:"service"`

	// path is what is asked of the Service: a path that begins with a slash, with a query if it needs one. A '%' starts an escape
	// of two hexadecimal digits. Do not put a credential in it: everyone who can read the Treebind reads it.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="self.matches('^/[!-\"$-~]*$')",message="path must begin with a slash and be of printable ASCII characters, with no space and no '#'"
	// +kubebuilder:validation:XValidation:rule="!self.matches('%($|[^0-9A-Fa-f]|[0-9A-Fa-f]($|[^0-9A-Fa-f]))')",message="path must have two hexadecimal digits after each '%'"
	Path string `json:"path"`

	// method is the method of the request, POST or PUT.
	// +optional
	// +kubebuilder:default=POST
	Method HookMethod `json:"method,omitempty"`

	// headers are added to the request. A header with a credential belongs in auth, which takes it from a Secret.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	Headers []HookHeader `json:"headers,omitempty"`

	// auth is what the agent authenticates with. The request is plain HTTP, so the credential crosses the network of the cluster in
	// the clear: use one that can do no more than the reload needs.
	// +optional
	Auth *HookAuthSpec `json:"auth,omitempty"`

	// paths are patterns, written as those of spec.paths, of the files whose change is a call. A pull that changed none of them
	// makes none. Every change is a call when the list is empty.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.map(p, size(p)).sum() <= 16384",message="the patterns of a list must have at most 16384 characters in all"
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=512
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !('..' in self.split('/'))",message="patterns must be relative and must not contain '..'"
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('!')",message="patterns must not start with '!': there is no negation; write '\\!' for a name that starts with '!'"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'\\x00')",message="patterns must not contain a NUL"
	// +kubebuilder:validation:items:XValidation:rule="!self.matches(r'(^|/)\\.?/|(^|/)\\.$')",message="patterns must not have an empty or '.' segment"
	// +kubebuilder:validation:items:XValidation:rule="self.matches(r'^(?:(?:\\*\\*|\\*?(?:(?:\\\\[^/]|\\[(?:[!^](?:\\]|\\\\[^/]|[^\\\\\\[\\]/])|\\]|\\\\[^/]|[^\\\\\\[\\]/!^])(?:\\\\[^/]|[^\\\\\\[\\]/])*\\]|[^\\\\\\[*/])\\*?)*)(?:/|$))+$')",message="patterns must close each '[' within its segment, must have no '[' or '/' in a class and no '\\' at the end or before a '/', and may have '**' only as a whole segment"
	Paths []string `json:"paths,omitempty"`

	// payload is None for a request with no body, or ChangedPaths for a JSON object with treebind, the namespace and the name of the
	// Treebind; commit, the commit of the repository that the files are of; and changedPaths, the files that changed as far as paths
	// matches them, or null when every file may have changed.
	// +optional
	// +kubebuilder:default=None
	Payload HookPayload `json:"payload,omitempty"`

	// timeout is how long a call may take, from 1s to 50s. No pull and no commit is made meanwhile.
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('50s')",message="timeout must be from 1s to 50s"
	Timeout *metav1.Duration `json:"timeout,omitempty"`
}

// HookServiceSpec names a port of a Service of the namespace of the Treebind. It is not an address, so that a Treebind cannot make the
// sync pod send a credential to a host of its choice.
type HookServiceSpec struct {
	// name is the name of the Service.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// port is the number of the port of the Service.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`
}

// HookHeader is a header of the request of a hook.
type HookHeader struct {
	// name is the name of the header. The credential has a field of its own, and Host, Content-Length, Transfer-Encoding and the
	// headers that begin with Treebind- are the agent's.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="self.matches(\"^[!#$%&'*+.^_`|~0-9A-Za-z-]+$\")",message="name must be the name of an HTTP header"
	// +kubebuilder:validation:XValidation:rule="!(self.lowerAscii() in ['authorization', 'host', 'content-length', 'transfer-encoding']) && !self.lowerAscii().startsWith('treebind-')",message="name must not be Authorization (use auth), Host, Content-Length, Transfer-Encoding or begin with Treebind-"
	Name string `json:"name"`

	// value is the value of the header, of printable ASCII characters.
	// +required
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="self.matches('^[ -~]*$')",message="value must be of printable ASCII characters"
	Value string `json:"value"`
}

// HookAuthSpec is the credential of a hook, one of the two. The operator mounts the Secret in the container of the agent, which reads
// it at each call, so that a Secret that is changed is used at the next one; the operator never reads it. The Secret does not have to
// be there for the Treebind to sync: until it is, a call that is due is not made, and HookFailed says HookUnauthorized.
// +kubebuilder:validation:XValidation:rule="has(self.bearerTokenSecretRef) != has(self.basicSecretRef)",message="auth needs bearerTokenSecretRef or basicSecretRef, and not both"
type HookAuthSpec struct {
	// bearerTokenSecretRef points to the Secret key that holds a token, which is sent as Authorization: Bearer. A line break at the
	// end of the value is not part of it.
	// +optional
	// +kubebuilder:validation:XValidation:rule="self.key.matches('^[-._a-zA-Z0-9]+$') && self.key != '.' && !self.key.startsWith('..')",message="key must be a key of a Secret: letters, digits, '-', '_' and '.', and neither '.' nor a name that starts with '..'"
	BearerTokenSecretRef *KeySelector `json:"bearerTokenSecretRef,omitempty"`

	// basicSecretRef names a Secret with the keys username and password, as one of the type kubernetes.io/basic-auth has, which
	// are sent as Authorization: Basic.
	// +optional
	BasicSecretRef *HookSecretRef `json:"basicSecretRef,omitempty"`
}

// HookSecretRef names a Secret of the namespace of the Treebind.
type HookSecretRef struct {
	// name is the name of the Secret.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// PlacementSpec says where the sync pod runs.
type PlacementSpec struct {
	// mode is standalone to run the sync pod on its own, or sidecar to run the
	// sync container inside the application's pods, which have the label
	// treebind.example.org/treebind with the name of the Treebind as its value. The
	// operator then makes no sync pod: a pod of the application that has the label is
	// the one that gets the container, and the Ready condition says when none does.
	// A claim that asks for ReadWriteOncePod can be used this way. The fields of
	// spec.agent that say where a pod runs and how it is set up, and appSelector,
	// have no effect in this mode, and the SpecSupported condition names them.
	// +optional
	// +kubebuilder:default=standalone
	Mode PlacementMode `json:"mode,omitempty"`

	// appSelector selects the pods of the application that uses the claim, in the
	// namespace of the Treebind. Name pods that mount the claim, and only those.
	// Unless the claim lists ReadWriteMany, or only ReadOnlyMany, the sync pod
	// gets a required pod affinity to them, so that it runs on their node: it is
	// Pending while there is none. A claim that is not there counts as one that
	// one node mounts. Sync pods are never counted as the application's. The
	// affinity holds when the sync pod is scheduled. When no selected pod is left
	// on its node and one has been on another node for 30 seconds, the operator
	// deletes the sync pod, at most once in 2 minutes, so that its replacement
	// runs beside the application. Without appSelector the scheduler puts the
	// sync pod anywhere.
	// +optional
	// +kubebuilder:validation:XValidation:rule="(has(self.matchLabels) && size(self.matchLabels) > 0) || (has(self.matchExpressions) && size(self.matchExpressions) > 0)",message="appSelector needs an entry in matchLabels or matchExpressions: an empty selector would match every pod"
	AppSelector *metav1.LabelSelector `json:"appSelector,omitempty"`
}

// AgentSpec overrides how the sync pod is scheduled and run. What the operator
// sets itself, the labels that select the pod, its annotations and the security
// context that keeps it non-root, is not overridden. resources.claims is accepted
// but not applied, and the SpecSupported condition reports it when it is set.
type AgentSpec struct {
	// resources are the compute resources of the sync container. Each request
	// and limit takes the place of the default of its resource (requests 10m CPU,
	// 32Mi memory and 128Mi ephemeral storage, limit 128Mi memory), and a default
	// is raised or lowered so that it never conflicts with what is set. claims
	// are not applied.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// nodeSelector restricts the nodes the sync pod can run on.
	// +optional
	// +kubebuilder:validation:MaxProperties=32
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// tolerations lets the sync pod run on nodes with matching taints.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// priorityClassName is the priority class of the sync pod.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// imagePullSecrets names the Secrets in the Treebind's namespace used to
	// pull the agent image.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:XValidation:rule="size(self.name) > 0",message="imagePullSecrets entries need a name"
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// labels are added to the sync pod. A label that the operator sets keeps the
	// operator's value.
	// +optional
	// +kubebuilder:validation:MaxProperties=32
	Labels map[string]string `json:"labels,omitempty"`

	// annotations are added to the sync pod. An annotation that the operator sets
	// keeps the operator's value, and those of the deprecated AppArmor and seccomp
	// fields are left out.
	// +optional
	// +kubebuilder:validation:MaxProperties=32
	Annotations map[string]string `json:"annotations,omitempty"`

	// runAsUser is the user ID the sync pod runs as. 0 is refused: the sync pod
	// runs as non-root. A user other than 65532, the image's, gives the sync pod
	// a passwd entry for it in an init container.
	// +optional
	// +kubebuilder:validation:Minimum=0
	RunAsUser *int64 `json:"runAsUser,omitempty"`

	// runAsGroup is the group ID the sync pod runs as. With a runAsUser and no
	// runAsGroup the sync pod runs in group 65532, the image's, and not in group 0.
	// +optional
	// +kubebuilder:validation:Minimum=0
	RunAsGroup *int64 `json:"runAsGroup,omitempty"`

	// fsGroup is the group ID that owns the mounted volume, so the sync
	// container can write to a claim that the application's user created. Every
	// container of the sync pod has it as a supplementary group. On a volume to
	// which Kubernetes applies fsGroup, the kubelet gives every file of the claim
	// the group, with group read and write, when the root of the claim does not
	// have it yet: the sync pod sets fsGroupChangePolicy OnRootMismatch. Give it
	// the fsGroup of the application, so that the two pods do not walk the claim
	// in turn. The agent takes its state directory back after such a walk. With
	// the placement mode sidecar the group of the volumes is the application's
	// pod's, so a pod whose fsGroup is another gets no sidecar.
	// +optional
	// +kubebuilder:validation:Minimum=0
	FSGroup *int64 `json:"fsGroup,omitempty"`

	// seLinuxOptions are the SELinux options of the sync pod, which every
	// container of it has, the passwd init container too. Usually only level is
	// set. On a node that enforces SELinux, the container runtime gives a pod
	// that sets no level one of its own, and the claim is labelled for the pod
	// that mounts it: a pod with another level that uses the claim then loses
	// access to it, or does not start beside it. Give the sync pod the level of
	// the application's pod. Where the platform gives the pods the level of the
	// namespace, as OpenShift's restricted-v2 does, leave it unset. Only a level
	// and the types that the Pod Security level baseline allows are taken.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.user) || self.user == ''",message="seLinuxOptions.user must not be set: Pod Security baseline allows no SELinux user, and spec.agent does not loosen the sync pod"
	// +kubebuilder:validation:XValidation:rule="!has(self.role) || self.role == ''",message="seLinuxOptions.role must not be set: Pod Security baseline allows no SELinux role, and spec.agent does not loosen the sync pod"
	// +kubebuilder:validation:XValidation:rule="!has(self.type) || self.type in ['', 'container_t', 'container_init_t', 'container_kvm_t', 'container_engine_t']",message="seLinuxOptions.type must be container_t, container_init_t, container_kvm_t or container_engine_t, the types that Pod Security baseline allows, or not set"
	SELinuxOptions *corev1.SELinuxOptions `json:"seLinuxOptions,omitempty"`

	// seLinuxChangePolicy is how the SELinux label of the sync pod is applied to
	// its volumes: MountOption, the default of Kubernetes, or Recursive. Give it
	// the policy of the application's pod. Where the kubelet mounts the claim
	// with the label, two pods with two policies cannot use the claim on one node
	// at once, and the second stays in ContainerCreating. It matters only to a
	// pod with an SELinux level, on a node with SELinux enabled.
	// +optional
	// +kubebuilder:validation:Enum=MountOption;Recursive
	SELinuxChangePolicy *corev1.PodSELinuxChangePolicy `json:"seLinuxChangePolicy,omitempty"`

	// network says how the sync agent reaches and trusts the Git host.
	// +optional
	Network *NetworkSpec `json:"network,omitempty"`
}

// NetworkSpec says how the sync agent reaches and trusts an https:// Git host.
type NetworkSpec struct {
	// caBundleConfigMapRef points to the ConfigMap key that holds, in PEM form, the
	// certificate authorities that the agent trusts for the Git host, in the place of the
	// public ones of its image: give it what signed the certificate of the host. The agent
	// reads a changed ConfigMap without a restart. Only with an https:// url.
	// +optional
	CABundleConfigMapRef *KeySelector `json:"caBundleConfigMapRef,omitempty"`

	// httpsProxy is the proxy that the sync agent reaches the Git host through, as
	// http://host:port: the port is required, and there is no user, password or path. Git asks
	// the proxy to open a connection to the host with CONNECT, so TLS runs from the agent to
	// the host and the proxy sees the name of the host and not the token. A proxy that asks
	// for a login, a proxy that is spoken to over TLS and SOCKS are not supported. Only with
	// an https:// url.
	// +optional
	// +kubebuilder:validation:MaxLength=300
	// +kubebuilder:validation:XValidation:rule="self.matches('^http://((?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.](?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9]))|(?:(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?[.])*[A-Za-z](?:[A-Za-z0-9-]*[A-Za-z0-9])?)|(?:[[][0-9A-Fa-f.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*[]])):([0-9]{1,5})$') && int(self.substring(self.lastIndexOf(':') + 1)) >= 1 && int(self.substring(self.lastIndexOf(':') + 1)) <= 65535",message="httpsProxy has to be http://host:port, with a port and with no user, password or path"
	HTTPSProxy string `json:"httpsProxy,omitempty"`
}

// TreebindSpec defines the desired state of Treebind.
// +kubebuilder:validation:XValidation:rule="!has(self.agent) || !has(self.agent.network) || !has(self.agent.network.httpsProxy) || (isURL(self.repository.url) && url(self.repository.url).getScheme() == 'https')",message="agent.network.httpsProxy needs an https:// url: ssh does not go through a proxy"
// +kubebuilder:validation:XValidation:rule="!has(self.agent) || !has(self.agent.network) || !has(self.agent.network.caBundleConfigMapRef) || (isURL(self.repository.url) && url(self.repository.url).getScheme() == 'https')",message="agent.network.caBundleConfigMapRef needs an https:// url: ssh checks the host key of known_hosts, not a certificate"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || self.sync.direction == 'bidirectional'",message="sync.pullRequest needs sync.direction bidirectional: the pull request is of the commits that the agent makes, and a Treebind that only pulls makes none"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || (has(self.repository.auth) && has(self.repository.auth.githubApp))",message="sync.pullRequest needs repository.auth.githubApp: the pull request is made with the token of the App, which has the permission to make pull requests"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || !has(self.repository.path)",message="sync.pullRequest does not go with repository.path: the commits that the agent sends for a directory of the repository are made again, and are not the ones of the pull request"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || !has(self.sync.pullRequest.branch) || !has(self.repository.branch) || (self.sync.pullRequest.branch.lowerAscii() != self.repository.branch.lowerAscii() && !self.sync.pullRequest.branch.lowerAscii().startsWith(self.repository.branch.lowerAscii() + '/') && !self.repository.branch.lowerAscii().startsWith(self.sync.pullRequest.branch.lowerAscii() + '/'))",message="sync.pullRequest.branch must not be the branch that the checkout follows, differ from it only in case, or be in the directory of it or have it in its own: a volume that folds case takes them for one ref, and Git has one for a name and not for a directory of the same name"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || !has(self.sync.pullRequest.branch) || size(self.sync.pullRequest.branch) == 0 || (has(self.repository.branch) && size(self.repository.branch) > 0)",message="sync.pullRequest.branch needs repository.branch: the pull request is into the followed branch, which the branch of the agent's own must not be"
// +kubebuilder:validation:XValidation:rule="!has(self.sync.pullRequest) || (has(self.sync.pullRequest.branch) && size(self.sync.pullRequest.branch) > 0) || !has(self.repository.branch) || (self.repository.branch.lowerAscii() != 'treebind' && !self.repository.branch.lowerAscii().startsWith('treebind/'))",message="sync.pullRequest with no branch sends the commits to treebind/<namespace>/<name>, so repository.branch must not be treebind or in it: set sync.pullRequest.branch"
// +kubebuilder:validation:XValidation:rule="!has(self.suspend) || !self.suspend || !has(self.placement) || !has(self.placement.mode) || self.placement.mode != 'sidecar'",message="suspend must not be true with placement.mode sidecar: the agent is a container of the application's own pods, which the operator cannot take out; scale the application to no pod instead"
type TreebindSpec struct {
	// repository is the Git repository to sync with.
	// +required
	Repository RepositorySpec `json:"repository"`

	// target is the volume the files live on.
	// +required
	Target TargetSpec `json:"target"`

	// sync controls the direction and timing of the sync.
	// +required
	Sync SyncSpec `json:"sync"`

	// commit controls the commits created from local edits.
	// +optional
	Commit *CommitSpec `json:"commit,omitempty"`

	// paths limits which files are synced.
	// +optional
	Paths *PathsSpec `json:"paths,omitempty"`

	// hooks is what the agent does around the steps of the sync, as calling the application after a pull.
	// +optional
	Hooks *HooksSpec `json:"hooks,omitempty"`

	// placement says where the sync pod runs. It is defaulted as a whole so a
	// Treebind without it reads back as standalone.
	// +optional
	// +kubebuilder:default={mode: standalone}
	Placement PlacementSpec `json:"placement,omitzero"`

	// agent overrides how the sync pod is scheduled and run.
	// +optional
	Agent *AgentSpec `json:"agent,omitempty"`

	// suspend stops the sync while it is true. The operator stops the sync pod and keeps everything else, so that nothing
	// of this Treebind uses the claim: Ready is False with the reason Suspending while the pod stops, and with Suspended
	// once it is gone. When it is taken off, the pod starts again and goes on as after any restart. With sync.direction
	// bidirectional, what the application changed meanwhile is committed then, and a file that changed on both sides
	// follows sync.conflictPolicy. It cannot be true with placement.mode sidecar.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// TreebindStatus defines the observed state of Treebind.
type TreebindStatus struct {
	// observedGeneration is the generation of the spec that the status
	// describes. A status older than metadata.generation is not up to date.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// lastSyncedCommit is the commit of the repository at which the sync agent
	// last found the volume and the repository in agreement, after a pull or a
	// push. It is the full id of the commit of the repository, also when
	// spec.repository.path syncs only one directory of it, and it is absent until
	// they have agreed once. A step that fails, a restart of the sync pod and a
	// poll that does not get the report change nothing here: the Synced condition
	// says whether they agree now.
	// +optional
	LastSyncedCommit string `json:"lastSyncedCommit,omitempty"`

	// lastSyncTime is when the volume and the repository came to agree at
	// lastSyncedCommit. It moves when lastSyncedCommit does, and not at every
	// pull that finds nothing new, so a Treebind with nothing to sync keeps it.
	// Whether the report is current is what the AgentUnreachable and Synced
	// conditions say.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// volume describes the claim of spec.target.claimName as the operator last
	// read it: the access modes and the storage class that it asks for, and the
	// size and the driver of the volume that it is bound to. Its fsType is the
	// type of the file system of the volume as the sync agent sees it. It lets
	// whoever may read the Treebind see what storage the sync runs on, with no
	// right to read PersistentVolumes or StorageClasses, which are objects of
	// the cluster. The operator writes it from the claim, which it reads at every
	// pass, and fsType from the report of the sync agent, and a user never sets
	// it. It is absent while the claim is not there, and a read of the claim that
	// fails leaves it as it was.
	// +optional
	Volume *VolumeStatus `json:"volume,omitempty"`

	// conditions represent the current state of the Treebind resource. Each
	// condition has a unique type. The status of each condition is one of True,
	// False, or Unknown.
	//
	// SpecSupported, Ready and VolumeReady are set by the reconciler. Synced, Conflict,
	// FilesLeftOut, GitHostReachable, VolumeRoomLow and PullsDelayed are set by the status poller from the sync agent's
	// reports, and are Unknown until the first report arrives. So is HookFailed, which only
	// a Treebind with spec.hooks.postPull has. AgentUnreachable is set by the status poller
	// and says whether the operator can read the agent's report. It does not
	// change Ready.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// VolumeStatus is what the operator found of the storage that a Treebind syncs
// on (docs/adr/0064). The fields of the claim are copied from it, driver from
// the PersistentVolume or the StorageClass (docs/adr/0065), and fsType from the
// report of the sync agent (docs/adr/0066).
type VolumeStatus struct {
	// accessModes are the access modes that the claim asks for, its
	// spec.accessModes, each once and in the order of the claim.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=4
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`

	// storageClassName is the storage class that the claim names, its
	// spec.storageClassName. It is absent when the claim names none, and
	// empty when the claim names "", which binds it only to a volume that has
	// no class.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	StorageClassName *string `json:"storageClassName,omitempty"`

	// capacity is the size of the volume that the claim is bound to, its
	// status.capacity.storage. It is absent while the claim is not Bound.
	// +optional
	Capacity *resource.Quantity `json:"capacity,omitempty"`

	// driver is the name of the driver of the volume. For a claim that is
	// Bound it is the CSI driver of its PersistentVolume. For a volume of a
	// plugin that is built into Kubernetes it is the CSI driver that Kubernetes
	// marked the volume as migrated to, or else the kind of the volume, such as
	// nfs or hostPath. While the claim is Pending it is the provisioner of its
	// storage class. Nothing else of the PersistentVolume or the StorageClass
	// is copied. It is absent without the optional role that lets the operator
	// read them, and while no driver is known: a claim that is not bound and
	// names no class, a class that provisions nothing, and a claim whose volume
	// is lost. A read
	// that fails for another cause leaves it as it was. It is at most 317
	// characters long, as the provisioner of a StorageClass, which Kubernetes
	// takes as a qualified name: a prefix of 253, a slash and a name of 63. The
	// name of a CSI driver is at most 63.
	// +optional
	// +kubebuilder:validation:MaxLength=317
	Driver string `json:"driver,omitempty"`

	// fsType is the type of the file system of the volume, as the mount table of
	// the sync agent shows it, such as ext4, xfs, nfs4 or fuse.sshfs, where a
	// FUSE file system can give a subtype after a dot. The operator writes it
	// from the report of the sync agent, and nothing else of the mount is
	// copied: neither its source nor its options. It is absent until a report
	// that has it arrives, which a sync agent of an earlier release does not
	// send. A report without it, and a sync pod that does not run or does not
	// answer, leave it as it was. It is absent while the claim is not there, as
	// the whole of status.volume is. It is printable ASCII with no space, since
	// the mount table writes a space as \040, and at most 263 characters long.
	// Linux sets no short limit on the type of a FUSE file system, whose
	// program names the subtype: 263 is fuseblk, a dot and a subtype of 255
	// bytes, the longest that fsconfig(2) takes, as long as the table escapes
	// none of them. A type that is longer, or that holds another character, is
	// left out.
	// +optional
	// +kubebuilder:validation:MaxLength=263
	// +kubebuilder:validation:Pattern=`^[!-~]+$`
	FSType string `json:"fsType,omitempty"`

	// scanInterval is the longest that the sync agent waits between two looks
	// for files that changed on the volume, for a Treebind that syncs in both
	// directions. It is 30s, and longer on a volume where file events do not
	// cover every writer and a look is slow, up to 5m0s. The operator writes it
	// from the report of the sync agent, as it does fsType. It is absent for a
	// Treebind that only pulls, and until a report has it.
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s')",message="scanInterval must be at least 1s"
	ScanInterval *metav1.Duration `json:"scanInterval,omitempty"`

	// fileEvents says which writes of the volume the file events of the sync
	// pod cover, and so which changes are found at once and not only at the
	// next look: All, ThisNodeOnly, for a volume that another node can write,
	// or one of which this is not known, and None. It is written and absent
	// as scanInterval is.
	// +optional
	// +kubebuilder:validation:Enum=All;ThisNodeOnly;None
	FileEvents string `json:"fileEvents,omitempty"`
}

const (
	// ConditionSpecSupported is the type of the condition that says whether the
	// operator implements every field set in the spec.
	ConditionSpecSupported = "SpecSupported"

	// ReasonSupported means every field set in the spec is implemented.
	ReasonSupported = "Supported"
	// ReasonNotImplemented means the spec sets a field that is accepted but
	// not implemented yet, so the operator ignores it.
	ReasonNotImplemented = "NotImplemented"

	// ConditionReady is the type of the condition that says whether the sync
	// pod is running and ready.
	ConditionReady = "Ready"

	// ReasonSyncPodReady means the sync StatefulSet reports its pod ready, or, for a Treebind that runs its
	// agent in the pods of the application, that the sync container runs in one of them and has synced.
	ReasonSyncPodReady = "SyncPodReady"
	// ReasonSyncPodNotReady means the sync StatefulSet has no ready pod, or, for a Treebind that runs its
	// agent in the pods of the application, that the pods that have the sync container do not run it yet.
	ReasonSyncPodNotReady = "SyncPodNotReady"
	// ReasonSuspending means that spec.suspend is true and something of the Treebind can still write to the claim: the sync
	// pod, which is not gone yet, or a pod of the application that got the agent when placement.mode was sidecar. The
	// condition is False.
	ReasonSuspending = "Suspending"
	// ReasonSuspended means that spec.suspend is true. Ready is False with it once the sync pod is gone, and nothing of
	// this Treebind uses the claim from then on. VolumeReady, Synced, Conflict and the other conditions that the operator
	// makes from the claim or from the report of the sync agent are Unknown with it from the start of the pause: the agent
	// is not asked, and the claim may be taken away and made again.
	ReasonSuspended = "Suspended"
	// ReasonNoAgentPod means spec.placement.mode is sidecar and no pod of the namespace that has the label of the
	// Treebind is running, so there is no agent to sync. The message names the label.
	ReasonNoAgentPod = "NoAgentPod"
	// ReasonPodsWithoutSidecar means spec.placement.mode is sidecar and a pod that has the label of the Treebind has no
	// sync container, which a pod gets only when it is made: it was made while nothing added it. The message names
	// the pods. Restart them.
	ReasonPodsWithoutSidecar = "PodsWithoutSidecar"
	// ReasonSyncPodOOMKilled means the sync pod is not ready because its container
	// was killed for using more memory than its limit. The message names the limit.
	ReasonSyncPodOOMKilled = "SyncPodOOMKilled"
	// ReasonSyncPodUnschedulable means the sync pod is Pending because the scheduler
	// cannot place it, as for a volume that only a cordoned node can mount. The
	// message gives the scheduler's words.
	ReasonSyncPodUnschedulable = "SyncPodUnschedulable"
	// ReasonSyncPodNodeNotReady means the sync pod is not ready because the node it
	// runs on is not ready. The message names the node and the pod, and the taint
	// that lets the pod be replaced when the node is shut down.
	ReasonSyncPodNodeNotReady = "SyncPodNodeNotReady"
	// ReasonNotSynced means the sync pod is ready but the volume is not in sync
	// with the repository. The message names the reason of the Synced condition.
	ReasonNotSynced = "NotSynced"
	// ReasonReconcileFailed means the operator could not create or update the
	// sync objects. The message carries the error, and the sync pod count says
	// nothing until a reconcile succeeds.
	ReasonReconcileFailed = "ReconcileFailed"
	// ReasonUnsupportedRepositoryScheme means spec.repository.url has the scheme http,
	// which the sync agent refuses at start. The operator creates no sync pod for it and
	// leaves one that exists as it is, and the message says to use ssh:// or https://.
	ReasonUnsupportedRepositoryScheme = "UnsupportedRepositoryScheme"
	// ReasonGitHubAppHostNotAllowed means spec.repository.auth.githubApp is set for a repository whose host is not one that the
	// installation of the operator allows an App to be used with: github.com, the hosts under ghe.com, and the ones that
	// the setting agent.githubAppHosts names. The JWT of an App is not narrowed to a repository, so it does not go to a
	// host that whoever writes a Treebind chooses. The operator creates no sync pod for it and leaves one that exists as it is.
	ReasonGitHubAppHostNotAllowed = "GitHubAppHostNotAllowed"
	// ReasonGitHubAppNetworkNotAllowed means spec.repository.auth.githubApp is set together with both spec.agent.network.httpsProxy and
	// spec.agent.network.caBundleConfigMapRef, and the installation of the operator does not allow every host for an App. A proxy that a
	// Treebind names, with the certificate authorities that it names, can present a certificate for the API of GitHub and read the JWT
	// of the App. The operator creates no sync pod for it and leaves one that exists as it is.
	ReasonGitHubAppNetworkNotAllowed = "GitHubAppNetworkNotAllowed"
	// ReasonUnsupportedAgentUser means spec.agent.runAsUser is 0. The sync pod keeps
	// runAsNonRoot, so the kubelet would refuse to start it as root. The operator creates
	// no sync pod for it and leaves one that exists as it is.
	ReasonUnsupportedAgentUser = "UnsupportedAgentUser"
	// ReasonVolumeNotReady means VolumeReady is False and no sync pod is ready: the
	// operator makes none for a claim that it refuses, or the sync agent refused the
	// volume. The message names the reason of VolumeReady.
	ReasonVolumeNotReady = "VolumeNotReady"

	// ConditionVolumeReady is the type of the condition that says whether the volume can
	// hold a checkout safely (docs/adr/0057). The reconciler writes it from the claim and
	// from Synced. It is True when the claim lets the sync pod write and the sync agent has
	// gone past its checks of the volume, False when the operator refuses the claim or a
	// step of the sync failed for a cause of the volume, with the reason of that step, and
	// Unknown while the operator cannot tell, with a reason that Synced has for the same.
	// While it is False, Ready is False with VolumeNotReady unless a sync pod is ready.
	ConditionVolumeReady = "VolumeReady"

	// ReasonVolumeChecked means the claim lets the sync pod write to it and the sync agent
	// has gone past its checks of the volume. VolumeReady is True.
	ReasonVolumeChecked = "VolumeChecked"
	// ReasonClaimNotFound means the claim of spec.target.claimName is not there. The
	// operator makes no sync pod until it is. VolumeReady is False.
	ReasonClaimNotFound = "ClaimNotFound"
	// ReasonReadOnlyClaim means the claim asks only for the access mode ReadOnlyMany, and
	// the sync agent has to write to the volume. The operator makes no sync pod for it.
	// VolumeReady is False.
	ReasonReadOnlyClaim = "ReadOnlyClaim"
	// ReasonReadWriteOncePodClaim means the claim asks for the access mode
	// ReadWriteOncePod, which lets only one pod use it, so the sync pod and the
	// application cannot both. The operator makes no sync pod for it until a sync pod can
	// run in the application's pod. VolumeReady is False.
	ReasonReadWriteOncePodClaim = "ReadWriteOncePodClaim"
	// ReasonBlockVolume means the claim asks for volumeMode Block, a raw device with no
	// file system, and the sync agent works on the files of a directory. The kubelet
	// does not start a pod that mounts such a claim as a directory, as the sync pod
	// would. The operator makes no sync pod for it. VolumeReady is False.
	ReasonBlockVolume = "BlockVolume"
	// ReasonClaimUnreadable means the operator could not read the claim to look at its
	// access modes and its volume mode, and tries again. VolumeReady is Unknown.
	ReasonClaimUnreadable = "ClaimUnreadable"

	// ConditionSynced is the type of the condition that says whether the volume
	// matches the repository at status.lastSyncedCommit. It is True when no step
	// of the sync has failed, False with the reason of the step that failed, and
	// Unknown while the operator cannot tell, which its reasons say. The reasons of
	// False are the ones the agent reports for its steps, spelled as it spells them,
	// and are API in the sense of docs/adr/0004: users and tooling match on them.
	ConditionSynced = "Synced"

	// ConditionConflict is the type of the condition that says whether the last pull
	// found a conflict between the volume and the repository that it could not
	// resolve, so that local work waits for someone. It is True with the reason of the
	// update that could not be made, False when there is no such conflict, and Unknown
	// as Synced is. A Treebind that only pulls has no conflict to resolve: an update
	// that it cannot take is Synced False. It never changes Ready.
	ConditionConflict = "Conflict"

	// ConditionFilesLeftOut is the type of the condition that says whether changed
	// files are left out of the commits for a reason that the spec does not give. It
	// is True with a reason while some are, False while none is, and Unknown while
	// the operator cannot tell. Its message counts the files and names none: the log
	// of the sync pod does. Files that spec.paths or the default secret names leave
	// out, and files that wait for their quiet period, are not counted. It changes
	// neither Synced nor Ready.
	ConditionFilesLeftOut = "FilesLeftOut"

	// ReasonSecretFound means that a changed file holds what looks like a secret that
	// the version of the file in the repository does not hold, so the agent does not
	// commit it (spec.commit.secretScan). The condition is True. It is the reason when
	// there are several kinds of file left out, as the first that a person has to act
	// on.
	ReasonSecretFound = "SecretFound"
	// ReasonFileTooLarge means that a changed file is larger than the limit of
	// spec.commit.largeFiles, so the agent does not commit it. The condition is True. It
	// is the reason before FileUnreadable, FileBlocked and DatabaseInUse when several
	// kinds of file are left out, and after SecretFound.
	ReasonFileTooLarge = "FileTooLarge"
	// ReasonFileUnreadable means that the agent may not read a changed file. The
	// condition is True.
	ReasonFileUnreadable = "FileUnreadable"
	// ReasonFileBlocked means that a file took the name of a directory in which the
	// repository holds a file that is not synced. The condition is True.
	ReasonFileBlocked = "FileBlocked"
	// ReasonDatabaseInUse means that a SQLite database with changes has been in use
	// for some minutes, so that none of it is committed. The condition is True.
	ReasonDatabaseInUse = "DatabaseInUse"
	// ReasonOtherReason means that the agent, of another release than the operator,
	// leaves files out for a reason that the operator does not know. The condition
	// is True. For GitHostReachable it means that the agent found that the Git host
	// cannot be reached, for a cause that the operator does not know, and the
	// condition is False. For HookFailed it means that the call failed for such a cause,
	// and the condition is True.
	ReasonOtherReason = "OtherReason"
	// ReasonNoFilesLeftOut means that no changed file is left out, which is also so
	// for a Treebind that only pulls and commits none. The condition is False.
	ReasonNoFilesLeftOut = "NoFilesLeftOut"

	// ConditionGitHostReachable is the type of the condition that says whether the Git
	// host of spec.repository.url answers the sync agent. It is True when the last call
	// to the host got an answer, or failed and a probe then opened a connection to the
	// host, False with the cause that the probe found when it could not, and Unknown
	// while the operator cannot tell. Its message names neither the host nor an address:
	// the log of the sync pod does. It changes neither Synced nor Ready.
	ConditionGitHostReachable = "GitHostReachable"

	// ConditionVolumeRoomLow is the type of the condition that says whether the claim is
	// filling up. It is True with the reason RoomLow when less than 10% of the file system
	// of the claim is free, False with RoomEnough when 12% or more is, and keeps what it
	// said between the two; it is Unknown while the sync agent has not said how much room
	// the claim has, and when the file system does not say its size. The sync stops with
	// InsufficientSpace when 4 MiB are left, and an application that writes to the claim
	// fails before that. Its message has no number: the metrics
	// treebind_volume_size_bytes, treebind_volume_free_bytes and
	// treebind_git_directory_bytes have them. It changes neither Synced nor Ready
	// (docs/adr/0074).
	ConditionVolumeRoomLow = "VolumeRoomLow"

	// ConditionPullsDelayed is the type of the condition that says whether the budget of
	// polls for the Git host makes the sync agent leave more than spec.sync.interval
	// between two pulls: True when it does, False when it does not, and Unknown while the
	// operator cannot tell. It changes neither Synced nor Ready (docs/adr/0091).
	ConditionPullsDelayed = "PullsDelayed"

	// ConditionHookFailed is the type of the condition that says whether the call of
	// spec.hooks.postPull after a pull fails: True with the cause while the application has
	// not been told of files that a pull changed, False when it has been, and Unknown while
	// the operator cannot tell. Only a Treebind with spec.hooks.postPull has it. Its message
	// holds nothing that the application answered: the log of the sync pod does. It changes
	// neither Synced nor Ready (docs/adr/0094).
	ConditionHookFailed = "HookFailed"

	// ReasonHookSucceeded means that the last call after a pull was answered with a 2xx
	// status, or that no pull has changed a file that the application is told of. The
	// condition is False.
	ReasonHookSucceeded = "HookSucceeded"
	// ReasonHookUnreachable means that the Service gave no answer in HTTP: its name does not
	// resolve, nothing listens on the port, or the connection was closed. The condition is
	// True, as it is with the reasons that follow.
	ReasonHookUnreachable = "HookUnreachable"
	// ReasonHookTimedOut means that the application did not answer within
	// spec.hooks.postPull.timeout.
	ReasonHookTimedOut = "HookTimedOut"
	// ReasonHookUnauthorized means that the application answered with 401 or 403, or that the
	// call was not made because the Secret of spec.hooks.postPull.auth is not there, has no
	// such key, or holds what cannot be sent.
	ReasonHookUnauthorized = "HookUnauthorized"
	// ReasonHookRefused means that the application answered with any other status that is not
	// 2xx.
	ReasonHookRefused = "HookRefused"
	// ReasonHookNotRun means that the sync agent could not make the call: it could not read
	// or write on the volume what the application is to be told, or could not check that it
	// is still the only writer.
	ReasonHookNotRun = "HookNotRun"

	// ReasonGitHostBudget means that the floor under the pull interval, which the operator
	// gives for the budget of the Git host, is above spec.sync.interval. The condition is
	// True and its message says both times.
	ReasonGitHostBudget = "GitHostBudget"
	// ReasonWithinBudget means that the sync agent pulls at spec.sync.interval. The
	// condition is False.
	ReasonWithinBudget = "WithinBudget"

	// ReasonRoomLow means that less than 10% of the claim is free. The condition is True.
	ReasonRoomLow = "RoomLow"
	// ReasonRoomEnough means that 12% or more of the claim is free, or that it was and
	// has not come below 10%. The condition is False.
	ReasonRoomEnough = "RoomEnough"

	// ReasonReachable means that the Git host answered the last call to it, or that a
	// probe opened a connection to its port after a call that failed, which then failed
	// for another cause. The condition is True.
	ReasonReachable = "Reachable"
	// ReasonHostNotResolved means that the name of the Git host did not resolve: DNS said
	// that there is no such name, answered with an error, or gave no answer in time. The
	// condition is False.
	ReasonHostNotResolved = "HostNotResolved"
	// ReasonConnectionRefused means that a connection to the port of the Git host was
	// refused: nothing listens on it at the address that the name resolved to. The
	// condition is False.
	ReasonConnectionRefused = "ConnectionRefused"
	// ReasonNetworkUnreachable means that the sync pod has no route to the address of the
	// Git host. The condition is False.
	ReasonNetworkUnreachable = "NetworkUnreachable"
	// ReasonConnectionTimedOut means that a connection to the port of the Git host got no
	// answer in time, as when a network policy or a firewall drops it. The condition is
	// False.
	ReasonConnectionTimedOut = "ConnectionTimedOut"
	// ReasonProxyRefused means that the proxy of spec.agent.network.httpsProxy answered the
	// request to open a connection to the Git host with an error and not with success. The
	// condition is False. It is only a reason of a Treebind that has a proxy.
	ReasonProxyRefused = "ProxyRefused"

	// ReasonAwaitingAgentReport means the sync agent has not reported yet, so the
	// condition is Unknown.
	ReasonAwaitingAgentReport = "AwaitingAgentReport"
	// ReasonAgentUnreachable means the operator has not been able to read the report
	// of the agent for the time that AgentUnreachable waits, so it does not know what
	// the sync does. The condition is Unknown.
	ReasonAgentUnreachable = "AgentUnreachable"
	// ReasonSyncPending means the report has no outcome of the sync to give yet: the
	// lock, the checkout or the first pull is still to come, as it is after every start
	// of the sync pod. The condition is Unknown.
	ReasonSyncPending = "SyncPending"
	// ReasonAgentOutdated means the report is of an agent that runs another pod
	// template than the spec gives now, as the sync pod does while it is replaced, so it
	// says nothing of the sync of this spec. The condition is Unknown.
	ReasonAgentOutdated = "AgentOutdated"
	// ReasonInSync means no step of the sync failed and the volume and the repository
	// agree at status.lastSyncedCommit. The condition is True.
	ReasonInSync = "InSync"
	// ReasonSyncFailed means a step of the sync failed with a reason that this release
	// of the operator does not define, as an agent of another release can report, so
	// that the operator writes no reason it did not define. The condition is False, and
	// the log of the sync pod says which step and why. VolumeReady is Unknown with it,
	// since the operator cannot tell whether the volume was the cause.
	ReasonSyncFailed = "SyncFailed"
	// ReasonNoConflict means the last pull found no conflict, or the Treebind only
	// pulls, which has none to resolve. The Conflict condition is False.
	ReasonNoConflict = "NoConflict"
	// ReasonConflictResolved means the last conflict that the agent found since it
	// started was resolved by spec.sync.conflictPolicy, including one by followRemote,
	// which keeps the volume's version of a file in a ref that is never pushed. The
	// Conflict condition is False.
	ReasonConflictResolved = "ConflictResolved"

	// The reasons that follow are the reasons of a step of the sync that failed, spelled
	// as the sync agent spells them in its report, and a test holds them to the agent's
	// (docs/adr/0009). Synced is False with the reason of a step that failed, and Conflict
	// is True with the reason of the pull when it could not resolve a conflict.

	// ReasonMountPathInvalid means the path where the volume is mounted does not exist,
	// cannot be read or is not a directory.
	ReasonMountPathInvalid = "MountPathInvalid"
	// ReasonNotMounted means the path is on the container's own filesystem and not on a
	// mounted volume.
	ReasonNotMounted = "NotMounted"
	// ReasonObjectStoreVolume means the volume is an object store mounted through FUSE,
	// such as s3fs, gcsfuse, blobfuse2 or Mountpoint for Amazon S3, which the agent knows
	// by its mount. It does not rename a file atomically, so the agent writes nothing to
	// it.
	ReasonObjectStoreVolume = "ObjectStoreVolume"
	// ReasonNoExclusiveCreate means the probe of the volume found that a second exclusive
	// create of a name did not fail, or that the volume does not create a file
	// exclusively at all. The writer lock and Git need it, so the agent writes nothing more
	// to the volume.
	ReasonNoExclusiveCreate = "NoExclusiveCreate"
	// ReasonNoAtomicRename means the probe of the volume found that a rename over a file
	// did not replace it, or that the volume does not rename a file over another at all.
	// Git needs a rename that is atomic, so the agent writes nothing more to the volume.
	ReasonNoAtomicRename = "NoAtomicRename"
	// ReasonNotWritable means the user of the sync agent cannot create a file in the
	// directory.
	ReasonNotWritable = "NotWritable"
	// ReasonReadOnlyVolume means the volume refuses writes.
	ReasonReadOnlyVolume = "ReadOnlyVolume"
	// ReasonWriteFailed means writing to the volume failed for another reason, such as an
	// I/O error.
	ReasonWriteFailed = "WriteFailed"
	// ReasonGitDirUnsafe means the Git directory, the state directory or a directory on
	// the way to the synced directory is a link, belongs to another user or is open to
	// others, or the Git directory holds something the agent did not put there, such as a
	// hook or a config key, or the agent cannot look at it to tell. Git is not run against
	// it, and the directory is left as it is.
	ReasonGitDirUnsafe = "GitDirUnsafe"
	// ReasonTimedOut means the volume did not answer in time.
	ReasonTimedOut = "TimedOut"
	// ReasonLockFailed means the lock that keeps one agent writing to the volume could
	// not be taken: the volume refused it, or it is held in a format that a newer release
	// wrote. The agent tries again with a growing wait.
	ReasonLockFailed = "LockFailed"
	// ReasonDirectoryNotEmpty means the directory holds files that are not the branch's,
	// and the agent does not write over data it did not put there. Nothing was touched.
	ReasonDirectoryNotEmpty = "DirectoryNotEmpty"
	// ReasonRepositoryMismatch means the Git directory that is there is of another
	// repository, or follows another branch than the one the Treebind names.
	ReasonRepositoryMismatch = "RepositoryMismatch"
	// ReasonBranchNotFound means the repository has no such branch, or no default branch
	// to follow.
	ReasonBranchNotFound = "BranchNotFound"
	// ReasonReservedPath means the branch has a file where the agent keeps its own state,
	// and a checkout or an update would write it there.
	ReasonReservedPath = "ReservedPath"
	// ReasonCaseCollision means a commit of the branch has two names that differ only in
	// case, and the volume holds one file for both. Nothing of the commit was written.
	ReasonCaseCollision = "CaseCollision"
	// ReasonFetchFailed means a command that asks the repository failed: the host cannot
	// be reached, its host key is not trusted for another cause than the two below, as
	// for one that known_hosts marks as revoked, or the repository does not exist. A host
	// that refused the credentials is ReasonAuthenticationFailed, and a host key that
	// known_hosts does not list is ReasonHostKeyMismatch or ReasonHostKeyUnknown.
	ReasonFetchFailed = "FetchFailed"
	// ReasonAuthenticationFailed means the Git host did not let the sync agent in: it
	// refused the token or the SSH key, as for one that is wrong, expired or revoked, or a
	// push with one that has no write access, or it asked for a credential that the
	// Treebind does not give it. A 403 of a fetch is FetchFailed: it can as well be a
	// rate limit or an allow list. It is the reason of the checkout, the pull and the push, and it
	// clears at the first try that the host lets in, as after the Secret is rotated.
	ReasonAuthenticationFailed = "AuthenticationFailed"
	// ReasonHostKeyMismatch means ssh did not accept the key that the Git host offered:
	// known_hosts lists keys for the host and it is none of them, as after the host
	// changed its key, or when something else answers in its place. Nothing was sent to
	// the host. A person compares the key with what the host publishes and changes the
	// ConfigMap of spec.repository.auth.knownHostsConfigMapRef. It is the reason of the
	// checkout, the pull and the push.
	ReasonHostKeyMismatch = "HostKeyMismatch"
	// ReasonHostKeyUnknown means known_hosts lists no key at all for the Git host, under
	// the name that ssh looks up: the host of the repository url in lower case, and
	// [host]:port for a port other than 22.
	ReasonHostKeyUnknown = "HostKeyUnknown"
	// ReasonCertificateNotTrusted means Git did not talk to the https:// host because its
	// certificate does not verify against the certificate authorities, or does not name the
	// host, or because the CA bundle of spec.agent.network.caBundleConfigMapRef holds no
	// certificate that can be read. A person names the authority that signed the certificate,
	// or puts the certificate right. It is the reason of the checkout, the pull and the push.
	ReasonCertificateNotTrusted = "CertificateNotTrusted"
	// ReasonCheckoutFailed means the agent could not make the checkout on the volume.
	ReasonCheckoutFailed = "CheckoutFailed"
	// ReasonPathNotFound means the branch has no directory at spec.repository.path, or has
	// something there that is not one. Nothing was written.
	ReasonPathNotFound = "PathNotFound"
	// ReasonPathMismatch means the checkout was made for another directory than the one
	// spec.repository.path names now, or for the whole repository, and a checkout is not
	// changed to the other. Nothing was written.
	ReasonPathMismatch = "PathMismatch"
	// ReasonBlocked means the update changes a file that has a local edit, or that an
	// untracked file is in the way of. Nothing was written, and the next pull tries again.
	ReasonBlocked = "Blocked"
	// ReasonDiverged means the volume and the repository each have commits that the other
	// lacks, and the Treebind has no conflict policy to say which wins because it only
	// pulls. Nothing was written.
	ReasonDiverged = "Diverged"
	// ReasonBranchGone means the repository has no such branch any more.
	ReasonBranchGone = "BranchGone"
	// ReasonTooManyDeletions means the update would remove more files from the directory
	// than spec.sync.maxDeletions allows at once, or every file of the branch, or that the
	// directory has lost so many that a commit would do that to the repository. Nothing was
	// written, and the agent asks again at every interval.
	ReasonTooManyDeletions = "TooManyDeletions"
	// ReasonRefused means the agent stopped the update itself, as when it lost the lock
	// while the update ran.
	ReasonRefused = "Refused"
	// ReasonTooManyCommits means a commit is not made because the agent has made as many
	// in the last hour as spec.commit.maxPerHour allows. The files stay on the volume, or
	// the conflict stays unresolved, until one of the commits of the hour is an hour old.
	ReasonTooManyCommits = "TooManyCommits"
	// ReasonPullFailed means the agent could not pull for another reason: Git failed on
	// the volume, or the checkout is not what a pull expects.
	ReasonPullFailed = "PullFailed"
	// ReasonInsufficientSpace means the volume has too little room, in bytes, files or
	// quota: a checkout, a fetch, an update or a commit was not begun, or the volume
	// refused a write for it. It is also a reason of the checks of the volume. The claim
	// has to be made larger or have room freed on it, and the agent then goes on by
	// itself.
	ReasonInsufficientSpace = "InsufficientSpace"
	// ReasonScanFailed means the agent could not look for the files that changed on the
	// volume.
	ReasonScanFailed = "ScanFailed"
	// ReasonCommitFailed means a commit could not be made: Git said no, the lock could not
	// be checked, or the volume refused a write. The files stay on the volume, and the next
	// scan finds them again.
	ReasonCommitFailed = "CommitFailed"
	// ReasonSigningFailed means a commit was not made because it was to be signed, as
	// spec.commit.signing says, and the key cannot be used: it is not there, it is not an
	// SSH private key, or it has a passphrase. Nothing is committed or pushed unsigned in
	// its place. A person puts the key right, and the agent reads it again at the next try.
	ReasonSigningFailed = "SigningFailed"
	// ReasonVerificationFailed means an update was not applied, because the commit that it would make the tip of the
	// directory is not signed by a key that spec.repository.verification lists, or the file of the signers cannot be used.
	// Nothing was written to the volume for it. A person signs the commit or lists the key, and the agent reads the file again
	// at the next try.
	ReasonVerificationFailed = "VerificationFailed"
	// ReasonNonFastForward means the repository has commits on the branch that the volume
	// lacks, so the push is not a fast-forward. The agent does not force it: the next pull
	// brings the commits, or the conflict policy says which side wins.
	ReasonNonFastForward = "NonFastForward"
	// ReasonPushRejected means the repository refused the push: a protected branch, a hook,
	// a rule, a file that is too large, a secret that it found. A person puts it right.
	ReasonPushRejected = "PushRejected"
	// ReasonPushFailed means the push could not be made: the repository did not answer, the
	// volume refused, or the lock could not be checked. The agent tries again with a growing
	// wait. A host that refused the credentials is ReasonAuthenticationFailed.
	ReasonPushFailed = "PushFailed"
	// ReasonPushOutOfScope means the agent did not send the push, because a commit that it
	// would send changes a path that the Treebind does not sync, outside spec.paths, outside
	// spec.repository.path or one that the agent never commits, or because the commits could
	// not all be checked. Nothing was sent. A person takes the commits off the branch of the
	// checkout; the agent tries again after the interval (docs/adr/0053).
	ReasonPushOutOfScope = "PushOutOfScope"
	// ReasonPullRequestOpen is the reason of the PullRequest check of a Treebind that sends its commits to a branch of its own and makes a
	// pull request of it, while the pull request is open: the commits wait for a person to merge it (docs/adr/0082).
	ReasonPullRequestOpen = "PullRequestOpen"
	// ReasonPullRequestClosed means that a person closed the pull request of the agent's branch with no merge. The agent opens no other
	// for the same change, and a person decides: a change of a file makes a new commit, and a new pull request.
	ReasonPullRequestClosed = "PullRequestClosed"

	// ConditionAgentUnreachable is the type of the condition that says whether the
	// operator can read the report of the sync agent. It is False while it can,
	// True once it has not been able to for a few minutes, and Unknown while it
	// cannot tell. It is about the operator's view of the agent and not about the
	// sync: the sync can work while the operator cannot read it, so it never changes
	// Ready.
	ConditionAgentUnreachable = "AgentUnreachable"

	// ReasonReportReceived means the agent answered with a report. The condition
	// is False.
	ReasonReportReceived = "ReportReceived"
	// ReasonConnectionFailed means the connection to the sync pod was refused or
	// nothing answered. The condition is True. A network policy or a service mesh
	// that does not let the operator through looks like this.
	ReasonConnectionFailed = "ConnectionFailed"
	// ReasonTokenRefused means the agent answered 401 to the operator's token. The
	// condition is True.
	ReasonTokenRefused = "TokenRefused"
	// ReasonUnexpectedResponse means the agent answered with a status that is
	// neither a report nor a refusal. The condition is True.
	ReasonUnexpectedResponse = "UnexpectedResponse"
	// ReasonReportUnreadable means the agent answered with something that is not a
	// report the operator can use. The condition is True.
	ReasonReportUnreadable = "ReportUnreadable"
	// ReasonPollFailing means the polls have been failing for less than the time
	// it takes to call it. The condition is Unknown.
	ReasonPollFailing = "PollFailing"
	// ReasonAgentNotRunning means the name of the sync pod does not resolve, which
	// is a pod that does not exist yet. The condition is Unknown, and Ready says
	// more.
	ReasonAgentNotRunning = "AgentNotRunning"
	// ReasonTokenUnavailable means the operator could not get a token for the
	// agent, which is not the agent's fault. The condition is Unknown.
	ReasonTokenUnavailable = "TokenUnavailable"
	// ReasonKeysUnavailable means the operator could not put the cluster's public
	// keys where the agent reads them, so the agent refuses its token. The
	// condition is Unknown.
	ReasonKeysUnavailable = "KeysUnavailable"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Synced",type=string,JSONPath=`.status.conditions[?(@.type=="Synced")].status`
// +kubebuilder:printcolumn:name="Conflict",type=string,JSONPath=`.status.conditions[?(@.type=="Conflict")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].message`
// +kubebuilder:validation:XValidation:rule="!has(self.metadata.name) || self.metadata.name.size() <= 56",message="metadata.name must be at most 56 characters, so the sync pod name, the name plus '-sync-0', fits the 63-character DNS label limit"
// +kubebuilder:validation:XValidation:rule="!has(self.metadata.name) || self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label: lowercase letters, digits and '-' only, no dots, starting with a letter and ending with a letter or digit, because the headless Service of the sync is named after it"

// Treebind is the Schema for the treebinds API
type Treebind struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Treebind
	// +required
	Spec TreebindSpec `json:"spec"`

	// status defines the observed state of Treebind
	// +optional
	Status TreebindStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// TreebindList contains a list of Treebind
type TreebindList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Treebind `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Treebind{}, &TreebindList{})
		return nil
	})
}
