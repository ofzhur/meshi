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
Whether meshi gets an auth.yaml (--auth-config): the chart renders one
when people sign in at a publicURL (meshi.auth), or
api.auth.existingConfigMap names one. "true" or empty.
*/}}
{{- define "meshi.authConfig" -}}
{{- $a := include "meshi.auth" . | fromJson }}
{{- if or $a.publicURL $a.existingConfigMap }}true{{ end }}
{{- end }}

{{/*
Whether meshi can turn sign-in sessions on, now or when the ConfigMap
appears: auth mode token with an auth.yaml. It then needs the Role
<fullname>-auth. "true" or empty.
*/}}
{{- define "meshi.authSessions" -}}
{{- if and (eq .Values.api.auth.mode "token") (include "meshi.authConfig" .) }}true{{ end }}
{{- end }}

{{/* The ConfigMap with auth.yaml: the chart's, or api.auth.existingConfigMap. */}}
{{- define "meshi.authConfigMapName" -}}
{{- default (printf "%s-auth" (include "meshi.fullname" .)) .Values.api.auth.existingConfigMap }}
{{- end }}

{{/*
The hosts of --allowed-hosts: the Service's names in the pod's namespace
(the kubelet expands $(POD_NAMESPACE), also where clusterctl installs the
components into another namespace), the loopback names for a
port-forward, the Ingress hosts, the host of publicURL and
api.allowedHosts. Wildcard Ingress hosts are left out: the check compares
exact names (NOTES says so).
*/}}
{{- define "meshi.allowedHosts" -}}
{{- $fullname := include "meshi.fullname" . }}
{{- $hosts := list $fullname (printf "%s.$(POD_NAMESPACE)" $fullname) (printf "%s.$(POD_NAMESPACE).svc" $fullname) (printf "%s.$(POD_NAMESPACE).svc.cluster.local" $fullname) "localhost" "127.0.0.1" "::1" }}
{{- if .Values.ingress.enabled }}
{{- range .Values.ingress.hosts }}
{{- if and .host (not (contains "*" .host)) }}
{{- $hosts = append $hosts (lower .host) }}
{{- end }}
{{- end }}
{{- end }}
{{- with (include "meshi.auth" . | fromJson).publicURL }}
{{- $hosts = append $hosts (lower (urlParse .).hostname) }}
{{- end }}
{{- range .Values.api.allowedHosts }}
{{- $hosts = append $hosts (lower .) }}
{{- end }}
{{- join "," (uniq $hosts) }}
{{- end }}

{{/*
auth.yaml (kind AuthConfig, docs/authentication.md) from api.auth as the
release has it (meshi.auth): the file the ConfigMap <fullname>-auth holds.
A provider's caConfigMap becomes caFile, the bundle's path in the pod.
--allowed-hosts and --trusted-proxies carry api.allowedHosts and
api.trustedProxies, so the file does not repeat them.
*/}}
{{- define "meshi.authYAML" -}}
{{- $a := include "meshi.auth" . | fromJson -}}
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: {{ $a.publicURL | quote }}
tokens:
  uiSignIn: {{ $a.tokens.uiSignIn }}
sessions:
  {{- toYaml $a.sessions | nindent 2 }}
{{- /* An upgrade with --reuse-values from a release before terminals has none
       of these values: they are off. */}}
{{- with $a.terminal }}
terminal:
  enabled: {{ default false .enabled }}
  {{- with .maxDuration }}
  maxDuration: {{ . }}
  {{- end }}
  {{- with .idleTimeout }}
  idleTimeout: {{ . }}
  {{- end }}
{{- end }}
users:
  {{- toYaml $a.users | nindent 2 }}
throttle:
  {{- toYaml $a.throttle | nindent 2 }}
local:
  enabled: {{ $a.local.enabled }}
  {{- with $a.local.bootstrap.username }}
  bootstrap:
    username: {{ . | quote }}
  {{- end }}
  mfa:
    required: {{ $a.local.mfa.required }}
  password:
    {{- toYaml $a.local.password | nindent 4 }}
  lockout:
    {{- toYaml $a.local.lockout | nindent 4 }}
  hash:
    {{- toYaml $a.local.hash | nindent 4 }}
{{- with $a.identityProviders }}
identityProviders:
  {{- range . }}
  {{- $p := omit . "id" "caConfigMap" }}
  {{- if .caConfigMap }}
  {{- $_ := set $p "caFile" (printf "/etc/meshi/auth-ca/%s/ca.crt" .id) }}
  {{- end }}
  - id: {{ .id | quote }}
    {{- toYaml $p | nindent 4 }}
  {{- end }}
{{- end }}
{{- with $a.roleBindings }}
roleBindings:
  {{- toYaml . | nindent 2 }}
{{- end }}
audit:
  reads: {{ $a.audit.reads }}
{{- end }}

{{/*
A Go duration ("15m", "2160h", "1h30m", "0s") in seconds, for the floors
NOTES compares against.
*/}}
{{- define "meshi.seconds" -}}
{{- $units := dict "h" 3600.0 "m" 60.0 "s" 1.0 "ms" 0.001 "us" 0.000001 "µs" 0.000001 "ns" 0.000000001 }}
{{- $total := 0.0 }}
{{- range regexFindAll "[0-9]+(\\.[0-9]+)?(ns|us|µs|ms|s|m|h)" (toString .) -1 }}
{{- $n := regexFind "^[0-9]+(\\.[0-9]+)?" . }}
{{- $total = addf $total (mulf (float64 $n) (get $units (trimPrefix $n .))) }}
{{- end }}
{{- $total }}
{{- end }}

{{/*
The settings of api.auth weaker than their floor (PCI DSS v4.0.1, or
NIST SP 800-63B-4 where it asks for more), one per line, as meshi lists
them in /api/v1/info. meshi accepts them with a WARNING; NOTES shows them.
Local users' policies count only with local.enabled.
*/}}
{{- define "meshi.authBelowFloor" -}}
{{- $a := include "meshi.auth" . | fromJson }}
{{- $day := 86400.0 }}
{{- if $a.local.enabled }}
{{- $l := $a.local }}
{{- $mfa := $l.mfa.required }}
{{- if not $mfa }}
api.auth.local.mfa.required=false, floor true (PCI DSS 8.4.1, 8.4.2)
{{ end }}
{{- $min := ternary 12 15 $mfa }}
{{- if lt (int $l.password.minLength) $min }}
api.auth.local.password.minLength={{ $l.password.minLength }}, floor {{ $min }} ({{ ternary "PCI DSS 8.3.6" "NIST SP 800-63B-4" $mfa }})
{{ end }}
{{- if ne $l.password.composition "letters-and-digits" }}
api.auth.local.password.composition={{ $l.password.composition }}, floor letters-and-digits (PCI DSS 8.3.6)
{{ end }}
{{- if lt (int $l.password.history) 4 }}
api.auth.local.password.history={{ $l.password.history }}, floor 4 (PCI DSS 8.3.7)
{{ end }}
{{- $maxAge := float64 (include "meshi.seconds" $l.password.maxAge) }}
{{- if and (not $mfa) (or (eq $maxAge 0.0) (gt $maxAge (mulf 90 $day))) }}
api.auth.local.password.maxAge={{ $l.password.maxAge }}, floor 2160h (PCI DSS 8.3.9)
{{ end }}
{{- if gt (int $l.lockout.attempts) 10 }}
api.auth.local.lockout.attempts={{ $l.lockout.attempts }}, floor 10 (PCI DSS 8.3.4)
{{ end }}
{{- if lt (float64 (include "meshi.seconds" $l.lockout.duration)) 1800.0 }}
api.auth.local.lockout.duration={{ $l.lockout.duration }}, floor 30m (PCI DSS 8.3.4)
{{ end }}
{{- end }}
{{- $inactive := float64 (include "meshi.seconds" $a.users.inactiveAfter) }}
{{- if or (eq $inactive 0.0) (gt $inactive (mulf 90 $day)) }}
api.auth.users.inactiveAfter={{ $a.users.inactiveAfter }}, floor 2160h (PCI DSS 8.2.6)
{{ end }}
{{- if gt (float64 (include "meshi.seconds" $a.sessions.idleTimeout)) 900.0 }}
api.auth.sessions.idleTimeout={{ $a.sessions.idleTimeout }}, floor 15m (PCI DSS 8.2.8)
{{ end }}
{{- $terminal := default dict $a.terminal }}
{{- $idle := default $a.sessions.idleTimeout $terminal.idleTimeout }}
{{- if and $terminal.enabled (gt (float64 (include "meshi.seconds" $idle)) 900.0) }}
api.auth.terminal.idleTimeout={{ $idle }}, floor 15m (PCI DSS 8.2.8)
{{ end }}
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
The rules meshi needs where accounts, hosts, what is on their disks and
OS profiles are (the markers in internal/controller and internal/apiserver,
see config/rbac):
its custom resources, the Secrets accounts name (read by name, never
listed: meshi does not cache Secrets) and the ones the API manages,
events.
*/}}
{{- define "meshi.managerRules" -}}
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts", "meshihosts", "meshihostdisks", "meshiosprofiles"]
  verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts/status", "meshihosts/status", "meshihostdisks/status", "meshiosprofiles/status"]
  verbs: ["get", "update", "patch"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiaccounts/finalizers", "meshihosts/finalizers"]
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
The namespaces whose clusters may take servers (clusters.namespaces), as JSON:
helm upgrade --reuse-values keeps an older release's values, which have none.
*/}}
{{- define "meshi.clusterNamespaces" -}}
{{- (.Values.clusters | default dict).namespaces | default list | toJson }}
{{- end }}

{{/*
The rules meshi needs where clusters are (the markers in internal/clusters, the
ClusterRole meshi-clusters in config/rbac): it reads Cluster API's objects,
watches and changes its own three kinds, and reads Secrets by name, never
listed, and the namespace itself. It makes and deletes nothing there.
*/}}
{{- define "meshi.clusterRules" -}}
- apiGroups: ["cluster.x-k8s.io"]
  resources: ["clusters", "machines"]
  verbs: ["get", "list", "watch"]
- apiGroups: ["cluster.x-k8s.io"]
  resources: ["machinedeployments", "machinesets"]
  verbs: ["get"]
- apiGroups: ["controlplane.cluster.x-k8s.io"]
  resources: ["taloscontrolplanes"]
  verbs: ["get"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiclusters", "meshimachines", "meshimachinetemplates"]
  verbs: ["get", "list", "watch", "update", "patch"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiclusters/status", "meshimachines/status"]
  verbs: ["get", "update", "patch"]
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["meshiclusters/finalizers", "meshimachines/finalizers", "meshimachinetemplates/finalizers"]
  verbs: ["update"]
- apiGroups: [""]
  resources: ["namespaces", "secrets"]
  verbs: ["get"]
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
{{- range include "meshi.clusterNamespaces" . | fromJsonArray }}
{{- if or (eq . $ns) (has . $.Values.watchNamespaces) }}
{{- fail (printf "clusters.namespaces: %s is a namespace of the inventory (defaultNamespace, watchNamespaces), with the credentials of its accounts: who works with a cluster may read the Secrets beside it. Give clusters a namespace of their own" .) }}
{{- end }}
{{- end }}
{{- include "meshi.validateAuth" . }}
{{- end }}

{{/*
The checks of api.auth and api.trustedProxies that the schema cannot
express (docs/authentication.md): settings that need publicURL, the
modes that exclude each other, and each identity provider's restriction
(the schema has it too; this message names the provider).
*/}}
{{- define "meshi.validateAuth" -}}
{{- with .Values.api.auth }}
{{- if has .signIn (list "two-factor" "password") }}
{{- if ne .mode "token" }}
{{- fail (printf "api.auth.mode none comes with api.auth.signIn %s: sign-in sessions need mode token; in mode none the proxy alone authenticates and every request is admin's" .signIn) }}
{{- end }}
{{- if .existingConfigMap }}
{{- fail (printf "api.auth.existingConfigMap %s comes with api.auth.signIn %s: the ConfigMap's auth.yaml holds the sign-in settings then; set local.enabled and local.mfa.required there, or leave existingConfigMap empty to have the chart render auth.yaml from the values" .existingConfigMap .signIn) }}
{{- end }}
{{- end }}
{{- end }}
{{- $a := include "meshi.auth" . | fromJson }}
{{- $token := eq $a.mode "token" }}
{{- $people := $a.release.people }}
{{- if and $people (eq $a.release.signIn "two-factor") (not $a.local.mfa.required) }}
{{- $who := get (dict "new" ", which a new release has," "kept" ", which this release has,") $a.release.why }}
{{- fail (printf "api.auth.signIn two-factor%s comes with api.auth.local.mfa.required false: set signIn password to ask for no app code, or leave local.mfa.required as it is" $who) }}
{{- end }}
{{- with $cm := $a.existingConfigMap }}
{{- range $key := list "publicURL" "identityProviders" "roleBindings" }}
{{- if index $a $key }}
{{- fail (printf "api.auth.existingConfigMap %s comes with api.auth.%s: the ConfigMap's auth.yaml holds the sign-in settings then; put %s there, or leave existingConfigMap empty to have the chart render auth.yaml from the values" $cm $key $key) }}
{{- end }}
{{- end }}
{{- if $a.local.enabled }}
{{- fail (printf "api.auth.existingConfigMap %s comes with api.auth.local.enabled: the ConfigMap's auth.yaml holds the sign-in settings then; set local.enabled there, or leave existingConfigMap empty to have the chart render auth.yaml from the values" $cm) }}
{{- end }}
{{- if (default dict $a.terminal).enabled }}
{{- fail (printf "api.auth.existingConfigMap %s comes with api.auth.terminal.enabled: the ConfigMap's auth.yaml holds the sign-in settings then; set terminal.enabled there, or leave existingConfigMap empty to have the chart render auth.yaml from the values" $cm) }}
{{- end }}
{{- end }}
{{- with $a.publicURL }}
{{- if not $token }}
{{- fail "api.auth.mode none comes with api.auth.publicURL: sign-in sessions need mode token; in mode none the proxy alone authenticates and every request is admin's" }}
{{- end }}
{{- $u := urlParse . }}
{{- $host := lower $u.hostname }}
{{- if not (or (eq $u.scheme "https") (and (eq $u.scheme "http") (has $host (list "localhost" "127.0.0.1" "::1")))) }}
{{- fail (printf "api.auth.publicURL %q is not https://: browsers send meshi's cookies over https only; plain http is for localhost, 127.0.0.1 or [::1] (a port-forward)" .) }}
{{- end }}
{{- if or (not $host) $u.userinfo $u.query $u.fragment (contains "?" .) (contains "#" .) (and $u.path (ne $u.path "/")) }}
{{- fail (printf "api.auth.publicURL %q is not a scheme and a host (https://meshi.example.com): meshi is served at the root of its host, without a user name, path, query or fragment" .) }}
{{- end }}
{{- $ns := include "meshi.defaultNamespace" $ }}
{{- $set := ternary "people sign in to meshi itself (api.auth.signIn)" "api.auth.publicURL is set" (and $people (not $.Values.api.auth.publicURL)) }}
{{- if eq $ns $.Release.Namespace }}
{{- fail (printf "%s while accounts added without a namespace go to the release's namespace %q, which holds meshi's users, sessions and sign-in Secrets: set defaultNamespace (or watchNamespaces) to another namespace" $set $ns) }}
{{- end }}
{{- range $.Values.accounts }}
{{- if eq (default $ns .namespace) $.Release.Namespace }}
{{- fail (printf "accounts: %s is in the release's namespace %q while %s; that namespace holds meshi's users, sessions and sign-in Secrets: put the account in another namespace" .name $.Release.Namespace $set) }}
{{- end }}
{{- end }}
{{- else }}
{{- if $a.identityProviders }}
{{- fail "api.auth.identityProviders need api.auth.publicURL: the providers send people back to <publicURL>/auth/callback/<id>, and the session cookie belongs to that address" }}
{{- end }}
{{- if $a.local.enabled }}
{{- fail "api.auth.local.enabled needs api.auth.publicURL: local users sign in to a session, whose cookie belongs to that address" }}
{{- end }}
{{- if $a.roleBindings }}
{{- fail "api.auth.roleBindings need api.auth.publicURL: bindings give roles to people who sign in, which needs sign-in sessions" }}
{{- end }}
{{- if (default dict $a.terminal).enabled }}
{{- fail "api.auth.terminal.enabled needs people who sign in, as a shared token opens no terminal: set api.auth.signIn to two-factor, or api.auth.publicURL and a way to sign in (identityProviders or local.enabled)" }}
{{- end }}
{{- end }}
{{- if and $a.local.bootstrap.username (not $a.local.enabled) }}
{{- fail (printf "api.auth.local.bootstrap.username %s is a local user: set api.auth.local.enabled too" $a.local.bootstrap.username) }}
{{- end }}
{{- if and $token (not $a.tokens.enabled) (not $a.existingConfigMap) }}
{{- if not $a.publicURL }}
{{- fail "api.auth.tokens.enabled is false without api.auth.publicURL: with no shared tokens and no sign-in sessions nobody could use meshi; set api.auth.signIn to two-factor, or publicURL and a way to sign in (identityProviders or local.enabled)" }}
{{- end }}
{{- if not (or $a.identityProviders $a.local.enabled) }}
{{- fail "api.auth.tokens.enabled is false without api.auth.identityProviders or api.auth.local.enabled: nobody could sign in; add a provider or local users first" }}
{{- end }}
{{- end }}
{{- with $a.proxyUserHeader }}
{{- if $token }}
{{- fail (printf "api.auth.proxyUserHeader %s needs api.auth.mode none: in mode token the token or the session names the person" .) }}
{{- end }}
{{- if $a.allowUnrestrictedNone }}
{{- fail (printf "api.auth.proxyUserHeader %s comes with api.auth.allowUnrestrictedNone: without a NetworkPolicy that lets only the proxy in, anyone could name themselves in that header" .) }}
{{- end }}
{{- if not $.Values.api.trustedProxies }}
{{- fail (printf "api.auth.proxyUserHeader %s needs api.trustedProxies: meshi reads the header only from the proxy's addresses" .) }}
{{- end }}
{{- end }}
{{- $ids := dict }}
{{- range $i, $p := $a.identityProviders }}
{{- $where := printf "api.auth.identityProviders[%d] (%s)" $i (toString $p.id) }}
{{- if hasKey $ids (toString $p.id) }}
{{- fail (printf "%s: a second provider with the ID %s" $where $p.id) }}
{{- end }}
{{- $_ := set $ids (toString $p.id) true }}
{{- $presets := list }}
{{- range $preset := list "google" "github" "entra" "gitlab" "okta" "keycloak" "oidc" }}
{{- if hasKey $p $preset }}
{{- $presets = append $presets $preset }}
{{- end }}
{{- end }}
{{- if ne (len $presets) 1 }}
{{- fail (printf "%s: set exactly one of google, github, entra, gitlab, okta, keycloak and oidc (found %d)" $where (len $presets)) }}
{{- end }}
{{- $preset := first $presets }}
{{- $c := index $p $preset | default dict }}
{{- $anyone := printf "%s: anyone with an account at the provider could sign in" $where }}
{{- if and (eq $preset "google") (not $c.domains) }}
{{- fail (printf "%s: set google.domains, the Workspace domains whose people may sign in" $anyone) }}
{{- else if and (eq $preset "github") (not $c.organizations) }}
{{- fail (printf "%s: set github.organizations, the organizations whose members may sign in" $anyone) }}
{{- else if and (eq $preset "entra") (has (lower (toString $c.tenantID)) (list "" "common" "organizations" "consumers" "9188040d-6c4f-4c6b-b112-36a304b66dad")) }}
{{- fail (printf "%s: entra.tenantID %q is not one organization's tenant; give your Directory (tenant) ID" $anyone (toString $c.tenantID)) }}
{{- else if and (eq $preset "gitlab") (not $c.groups) (has (trimSuffix "/" (lower (default "https://gitlab.com" $c.url))) (list "https://gitlab.com" "http://gitlab.com")) }}
{{- fail (printf "%s: on gitlab.com, set gitlab.groups, the groups whose members may sign in" $anyone) }}
{{- else if and (has $preset (list "okta" "keycloak")) (not $c.allowedGroups) (not $c.restrictedByProvider) }}
{{- fail (printf "%s: set %s.allowedGroups, or %s.restrictedByProvider: true when the provider lets only people meant for meshi sign in" $anyone $preset $preset) }}
{{- else if and (eq $preset "oidc") (not $c.allowedGroups) (not $c.allowedEmailDomains) (not $c.restrictedByProvider) }}
{{- fail (printf "%s: set oidc.allowedGroups or oidc.allowedEmailDomains, or oidc.restrictedByProvider: true when the provider lets only people meant for meshi sign in" $anyone) }}
{{- end }}
{{- end }}
{{- range $i, $b := $a.roleBindings }}
{{- range $s := $b.subjects }}
{{- if and $s.provider (not (hasKey $ids (toString $s.provider))) }}
{{- fail (printf "api.auth.roleBindings[%d] (%s): the subject %s %q names the provider %s, which is not in api.auth.identityProviders" $i $b.name $s.kind $s.name $s.provider) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
