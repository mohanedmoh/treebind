{{/*
Expand the name of the chart.
*/}}
{{- define "treebind.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "treebind.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Namespace for generated references.
Always uses the Helm release namespace.
*/}}
{{- define "treebind.namespaceName" -}}
{{- .Release.Namespace }}
{{- end }}

{{/*
Resource name with proper truncation for Kubernetes 63-character limit.
Takes a dict with:
  - .suffix: Resource name suffix (e.g., "metrics", "webhook")
  - .context: Template context (root context with .Values, .Release, etc.)
Dynamically calculates safe truncation to ensure total name length <= 63 chars.
*/}}
{{- define "treebind.resourceName" -}}
{{- $fullname := include "treebind.fullname" .context }}
{{- $suffix := .suffix }}
{{- $maxLen := sub 62 (len $suffix) | int }}
{{- if gt (len $fullname) $maxLen }}
{{- printf "%s-%s" (trunc $maxLen $fullname | trimSuffix "-") $suffix | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" $fullname $suffix | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{/*
ServiceAccount name to use.
When enabled, use the chart's ServiceAccount name.
When disabled, serviceAccount.name must be set; use "default" to pick the namespace default ServiceAccount.
*/}}
{{- define "treebind.serviceAccountName" -}}
{{- if .Values.serviceAccount.enabled }}
{{- include "treebind.resourceName" (dict "suffix" "controller-manager" "context" .) }}
{{- else }}
{{- required "serviceAccount.name is required when serviceAccount.enabled=false (set name: default explicitly to use the namespace default ServiceAccount)" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Fails the install for rbac.helpers.aggregate where it would do nothing: without the helper roles there
is nothing to label, and Kubernetes aggregates ClusterRoles only, which rbac.namespaced does not make.
*/}}
{{- define "treebind.checkAggregate" -}}
{{- if .Values.rbac.helpers.aggregate }}
{{- if not .Values.rbac.helpers.enabled }}
{{- fail "rbac.helpers.aggregate needs rbac.helpers.enabled: true. It labels the helper roles, and without them there is nothing to label." }}
{{- end }}
{{- if .Values.rbac.namespaced }}
{{- fail "rbac.helpers.aggregate cannot be used with rbac.namespaced: Kubernetes aggregates ClusterRoles only, and the helper roles are then Roles." }}
{{- end }}
{{- end }}
{{- end }}

{{/*
The namespaces that the operator serves, separated by commas. None when the roles are
cluster-wide (rbac.namespaced is false), the release namespace when rbac.namespaced is
set and rbac.namespaces is empty, and rbac.namespaces otherwise. The roles of the chart
and the --watch-namespaces argument of the operator both come from this, so that the
operator cannot watch a namespace that it has no Role in.

Every template that reads the namespaces reads them through this, and this is the only
place that checks them. It fails the install for a list without rbac.namespaced, because
a list that was ignored would leave a ClusterRole where Roles were asked for, and for an
entry that is not the name of a namespace (what the operator accepts: a DNS label of at
most 63 characters, with no blank around it) and for a namespace that comes twice, and
the message names the entry.
*/}}
{{- define "treebind.watchNamespaces" -}}
{{- if and .Values.rbac.namespaces (not .Values.rbac.namespaced) }}
{{- fail "rbac.namespaces needs rbac.namespaced: true. Without it the operator gets a ClusterRole for every namespace, which is not what a list of namespaces asks for." }}
{{- end }}
{{- if .Values.rbac.namespaced }}
{{- $namespaces := .Values.rbac.namespaces | default (list .Release.Namespace) }}
{{- $seen := dict }}
{{- range $namespaces }}
{{- $name := toString . }}
{{- if eq $name "" }}
{{- fail "rbac.namespaces has an empty entry. Each entry is the name of a namespace." }}
{{- end }}
{{- if or (gt (len $name) 63) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $name)) }}
{{- fail (printf "rbac.namespaces has %q, which is not the name of a namespace: lowercase letters, digits and dashes, starting and ending with a letter or a digit, at most 63 characters, and no blanks." $name) }}
{{- end }}
{{- if hasKey $seen $name }}
{{- fail (printf "rbac.namespaces lists %q twice." $name) }}
{{- end }}
{{- $_ := set $seen $name true }}
{{- end }}
{{- join "," $namespaces }}
{{- end }}
{{- end }}

{{/*
The argument that tells the operator which namespaces to serve, and nothing when the
roles are cluster-wide, so that a --watch-namespaces of the user in manager.args is
used as it was. The Deployment puts it after manager.args: a flag that comes twice takes
the last value, and the namespaces of the Roles have to win.
*/}}
{{- define "treebind.watchNamespacesArg" -}}
{{- with (include "treebind.watchNamespaces" .) }}--watch-namespaces={{ . }}{{- end }}
{{- end }}

{{/*
The reference of an image. Takes a dict with:
  - .repository: the repository, which may end in @sha256:... to pin a digest
  - .tag: the tag, or nothing for "v" plus the appVersion of the chart (the tag that the release gives both images)
  - .context: the root context
A repository with a digest gets no tag.
*/}}
{{- define "treebind.image" -}}
{{- if contains "@" .repository }}
{{- .repository }}
{{- else }}
{{- printf "%s:%s" .repository (.tag | default (printf "v%s" .context.Chart.AppVersion)) }}
{{- end }}
{{- end }}

{{/*
Says whether the operator serves the webhook that puts the agent into the pods of an application: the text "true" when
webhook.enabled is set, and nothing otherwise. webhook may be null in the values, which the schema allows.
*/}}
{{- define "treebind.webhookEnabled" -}}
{{- if (.Values.webhook | default dict).enabled }}true{{- end }}
{{- end }}

{{/*
The port that the webhook server listens on.
*/}}
{{- define "treebind.webhookPort" -}}
{{- (.Values.webhook | default dict).port | default 9443 | int }}
{{- end }}

{{/*
Says whether the operator serves the receiver of the webhook of the Git host: the text "true" when receiver.enabled is set,
and nothing otherwise. receiver may be null in the values, which the schema allows.
*/}}
{{- define "treebind.receiverEnabled" -}}
{{- if (.Values.receiver | default dict).enabled }}true{{- end }}
{{- end }}

{{/*
The port that the receiver listens on.
*/}}
{{- define "treebind.receiverPort" -}}
{{- (.Values.receiver | default dict).port | default 8082 | int }}
{{- end }}

{{/*
The budget of polls a minute of each Git host, as the operator reads it. Nothing set, as for a release whose values have no
gitHostBudget, is the operator's default, and 0 is no budget.
*/}}
{{- define "treebind.gitHostPollsPerMinute" -}}
{{- $polls := (.Values.gitHostBudget | default dict).pollsPerMinute }}
{{- if and (ne $polls nil) (ne (toString $polls) "") }}{{ int $polls }}{{- else }}600{{- end }}
{{- end }}

{{/*
The Git hosts with a budget of their own, as the operator reads them: host=polls joined by commas, in the order of the
names.
*/}}
{{- define "treebind.gitHostPollsByHost" -}}
{{- $comma := "" }}
{{- range $host, $polls := (.Values.gitHostBudget | default dict).hosts }}
{{- printf "%s%s=%d" $comma $host (int $polls) }}
{{- $comma = "," }}
{{- end }}
{{- end }}
