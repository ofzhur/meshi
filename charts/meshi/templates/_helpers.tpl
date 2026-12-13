{{/*
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
*/}}

{{/* The chart's name. */}}
{{- define "meshi.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
The full name of the objects: the release name, with the chart's name
appended unless the release name holds it ("meshi" stays "meshi").
*/}}
{{- define "meshi.fullname" -}}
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

{{/* Chart name and version, for the helm.sh/chart label. */}}
{{- define "meshi.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* The labels of the release's objects that select them. */}}
{{- define "meshi.selectorLabels" -}}
app.kubernetes.io/name: {{ include "meshi.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/* The labels that select meshi's pods (and not the helm test's). */}}
{{- define "meshi.managerSelectorLabels" -}}
{{ include "meshi.selectorLabels" . }}
app.kubernetes.io/component: manager
{{- end }}

{{/*
Labels of every object: the recommended app.kubernetes.io ones and the
one clusterctl knows its provider's objects by.
*/}}
{{- define "meshi.labels" -}}
helm.sh/chart: {{ include "meshi.chart" . }}
{{ include "meshi.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: meshi
cluster.x-k8s.io/provider: infrastructure-meshi
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/* The ServiceAccount's name. */}}
{{- define "meshi.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "meshi.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* The image reference: repository, then the digest or the tag. */}}
{{- define "meshi.image" -}}
{{- $tag := default .Chart.AppVersion .Values.image.tag }}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository $tag }}
{{- end }}
{{- end }}

{{/* The Secret holding the API tokens. */}}
{{- define "meshi.tokensSecretName" -}}
{{- default (printf "%s-api-tokens" (include "meshi.fullname" .)) .Values.api.auth.existingSecret }}
{{- end }}

{{/*
The namespace of accounts that name none: defaultNamespace, else the
first watched namespace, else "default".
*/}}
{{- define "meshi.defaultNamespace" -}}
{{- if .Values.defaultNamespace }}
{{- .Values.defaultNamespace }}
{{- else if .Values.watchNamespaces }}
{{- first .Values.watchNamespaces }}
{{- else }}
{{- "default" }}
{{- end }}
{{- end }}

{{/*
The scope of meshi's rights: "namespaced" (a Role per watched namespace)
or "cluster" (a ClusterRole).
*/}}
{{- define "meshi.rbacScope" -}}
{{- $scope := .Values.rbac.scope }}
{{- if eq $scope "auto" }}
{{- if .Values.watchNamespaces }}namespaced{{ else }}cluster{{ end }}
{{- else if eq $scope "namespaced" }}
{{- if not .Values.watchNamespaces }}
{{- fail "rbac.scope namespaced needs watchNamespaces: the namespaces to grant meshi's rights in" }}
{{- end }}
{{- "namespaced" }}
{{- else }}
{{- "cluster" }}
{{- end }}
{{- end }}

{{/*
The rules meshi needs where accounts and hosts are (the markers in
internal/controller and internal/apiserver, see config/rbac): its custom
resources, the Secrets accounts name (read by name, never listed: meshi
does not cache Secrets) and the ones the API manages, events.
*/}}
{{- define "meshi.managerRules" -}}
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts", "meshihosts"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts/status", "meshihosts/status"]
  verbs: ["get", "update", "patch"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts/finalizers"]
  verbs: ["update"]
- apiGroups: [""]
  resources: ["secrets"]
  verbs: ["get", "create", "update", "patch", "delete"]
- apiGroups: [""]
  resources: ["events"]
  verbs: ["create", "patch"]
- apiGroups: ["events.k8s.io"]
  resources: ["events"]
  verbs: ["create", "patch"]
{{- with .Values.rbac.extraRules }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/*
Checks of values that the schema cannot express. Included by the
Deployment, so they run once per render.
*/}}
{{- define "meshi.validate" -}}
{{- if and (eq .Values.api.auth.mode "none") (not .Values.api.auth.allowUnrestrictedNone) (not (and .Values.networkPolicy.enabled .Values.networkPolicy.apiFrom)) }}
{{- fail "api.auth.mode none makes every request to meshi's API port an admin's: set networkPolicy.enabled and networkPolicy.apiFrom so that only your authenticating proxy reaches it (or api.auth.allowUnrestrictedNone when something else limits who does)" }}
{{- end }}
{{- if and .Values.rbac.create (not .Values.serviceAccount.create) (not .Values.serviceAccount.name) }}
{{- fail "serviceAccount.create is false and serviceAccount.name is empty: name the ServiceAccount meshi runs as; the chart does not grant meshi's rights (Secrets included) to the namespace's default ServiceAccount" }}
{{- end }}
{{- $ns := include "meshi.defaultNamespace" . }}
{{- if and .Values.watchNamespaces (not (has $ns .Values.watchNamespaces)) }}
{{- fail (printf "defaultNamespace %q is not one of watchNamespaces %v: meshi would not see the accounts added there" $ns .Values.watchNamespaces) }}
{{- end }}
{{- range .Values.accounts }}
{{- $acctNs := default $ns .namespace }}
{{- if and $.Values.watchNamespaces (not (has $acctNs $.Values.watchNamespaces)) }}
{{- fail (printf "accounts: %s is in namespace %q, which is not one of watchNamespaces %v" .name $acctNs $.Values.watchNamespaces) }}
{{- end }}
{{- end }}
{{- end }}
