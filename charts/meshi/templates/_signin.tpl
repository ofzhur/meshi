{{/*
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0

How people sign in to the release (api.auth.signIn): with a password and
an app code, with a password alone, or with the shared tokens.

An upgrade must not change it by itself, and a new release must have a way
in and stand open to nobody. So the chart asks the cluster (lookup): the
release's Deployment says how it signs in. Helm answers nothing where it
renders without a cluster (helm template, a client's dry run, lint, Argo
CD), and then the shared tokens stay, as they do wherever the chart cannot
know. A lookup that Kubernetes forbids ends the render with an error: so
the chart asks only for what it needs, and with api.auth.signIn set for
nothing but objects of the release.
*/}}

{{/*
The annotation with the choice, on the Deployment and on the ConfigMap
<fullname>-auth: an upgrade with api.auth.signIn empty keeps it. The
Deployment is what runs, so it decides; the ConfigMap, which Helm makes
long before it, is for the upgrade after an install that failed between the
two, and for one after somebody deleted the Deployment. A release from before
api.auth.signIn has none, and none is written for it. When it goes over to
people only the Deployment gets it, and the ConfigMap at the upgrade after
that: the first one may fail before the Deployment, which then goes on as it
was, and with Helm 3 the ConfigMap's annotation would stay behind.
*/}}
{{- define "meshi.signInAnnotation" -}}
auth.meshi.zhurko.de/sign-in
{{- end }}

{{/* That annotation of a looked-up object: two-factor, password, token or empty. */}}
{{- define "meshi.signInMark" -}}
{{- $mark := dig "metadata" "annotations" (include "meshi.signInAnnotation" .) "" (. | default dict) }}
{{- if has $mark (list "two-factor" "password" "token") }}{{ $mark }}{{ end }}
{{- end }}

{{/*
api.auth as the release has it, as JSON: the values, with what
api.auth.signIn makes of them. publicURL, local, tokens.enabled (true or
false) are those that hold, and "release" says

  signIn  two-factor, password or token; empty with api.auth.mode none
  why     why it is token: see meshi.keepsTokens; "set" and "new" otherwise
  mark    the annotation to write, or empty; configMark is that of the ConfigMap
  people  the chart itself sets local users up (two-factor and password)
  secret  the chart makes the tokens Secret

Kept in .Values, so that a render asks the cluster once and says the same
everywhere.
*/}}
{{- define "meshi.auth" -}}
{{- if not (hasKey .Values "authOfThisRender") }}
{{- $a := deepCopy .Values.api.auth }}
{{- $token := eq $a.mode "token" }}
{{- $release := include "meshi.signIn" . | fromJson }}
{{- $person := has $release.signIn (list "two-factor" "password") }}
{{- $people := and $person (not $a.existingConfigMap) }}
{{- if $people }}
{{- $_ := set $a "publicURL" (default (include "meshi.address" .) $a.publicURL) }}
{{- $l := $a.local }}
{{- $_ := set $l "enabled" true }}
{{- $_ := set $l.bootstrap "username" (default "admin" $l.bootstrap.username) }}
{{- if eq $release.signIn "password" }}
{{- $_ := set $l.mfa "required" false }}
{{- end }}
{{- /* A password that is the only factor: 15 characters (its floor), unless
       the values ask for another length than the chart's default. */}}
{{- if and (not $l.mfa.required) (eq (int $l.password.minLength) 12) }}
{{- $_ := set $l.password "minLength" 15 }}
{{- end }}
{{- end }}
{{- /* Empty is the chart's default. null, an "enabled:" with nothing after it,
       has always been false; as a rule Helm takes the key away. */}}
{{- $tokens := default false $a.tokens.enabled }}
{{- if not $token }}
{{- $tokens = false }}
{{- else if kindIs "string" $a.tokens.enabled }}
{{- $tokens = true }}
{{- if $person }}
{{- /* A release of people goes on with the tokens it accepts, for scripts,
       and takes to none by itself. */}}
{{- $tokens = or (ne $a.existingSecret "") $release.tokens }}
{{- end }}
{{- end }}
{{- $_ := set $a.tokens "enabled" $tokens }}
{{- $_ := set $release "people" $people }}
{{- $_ := set $release "secret" (and $token (not $a.existingSecret) (or $tokens (not $person))) }}
{{- $_ := set $a "release" $release }}
{{- $_ := set .Values "authOfThisRender" $a }}
{{- end }}
{{- toJson .Values.authOfThisRender }}
{{- end }}

{{/*
signIn, why and the marks of meshi.auth, and tokens: whether the release
accepts shared tokens so far. The flag of the Deployment that runs says it,
and not the Secret, which an upgrade that failed may have left behind; where
somebody deleted the Deployment, only the Secret is there to say it. The flag
is the chart's own: extraArgs may name another directory.

The ConfigMap is looked up only where its annotation counts. A release with
the shared tokens has none, and whoever upgrades it may lack the right to
read one.
*/}}
{{- define "meshi.signIn" -}}
{{- $a := .Values.api.auth }}
{{- $signIn := default "" $a.signIn }}
{{- $mark := $signIn }}
{{- $why := ternary "set" "" (ne $signIn "") }}
{{- $deployment := include "meshi.runningDeployment" . | fromJson }}
{{- $running := include "meshi.signInMark" $deployment }}
{{- $gone := and (not $deployment) .Release.IsUpgrade }}
{{- $tokens := false }}
{{- if $gone }}
{{- $tokens = not (empty (lookup "v1" "Secret" .Release.Namespace (include "meshi.tokensSecretName" .))) }}
{{- end }}
{{- range dig "spec" "template" "spec" "containers" list $deployment }}
{{- if has "--tokens-dir=/etc/meshi/tokens" .args }}
{{- $tokens = true }}
{{- end }}
{{- end }}
{{- if not $signIn }}
{{- $mark = $running }}
{{- if $gone }}
{{- $mark = include "meshi.configMapMark" . }}
{{- end }}
{{- if $mark }}
{{- $signIn = $mark }}
{{- $why = "kept" }}
{{- else }}
{{- $signIn = "token" }}
{{- if include "meshi.valuesSignIn" . }}
{{- $why = "values" }}
{{- else if $deployment }}
{{- $why = "kept" }}
{{- else if .Release.IsUpgrade }}
{{- $why = "unknown" }}
{{- else if eq $a.mode "token" }}
{{- $why = include "meshi.keepsTokens" . }}
{{- if not $why }}
{{- $signIn = "two-factor" }}
{{- $mark = $signIn }}
{{- $why = "new" }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- if ne $a.mode "token" }}
{{- $signIn = "" }}
{{- end }}
{{- /* Another way than the one that runs: a ConfigMap without the annotation
       gets none yet. */}}
{{- $configMark := $mark }}
{{- if and $deployment (ne $mark $running) }}
{{- if or (eq $mark "token") (not (include "meshi.configMapMark" .)) }}
{{- $configMark = "" }}
{{- end }}
{{- end }}
{{- dict "signIn" $signIn "why" $why "mark" $mark "configMark" $configMark "tokens" $tokens | toJson }}
{{- end }}

{{/* The annotation of the ConfigMap <fullname>-auth in the cluster, or empty. */}}
{{- define "meshi.configMapMark" -}}
{{- include "meshi.signInMark" (lookup "v1" "ConfigMap" .Release.Namespace (printf "%s-auth" (include "meshi.fullname" .))) }}
{{- end }}

{{/*
The release's Deployment in the cluster, as JSON, or {}. On an upgrade that
gives it another name (fullnameOverride) it is found by its labels.
*/}}
{{- define "meshi.runningDeployment" -}}
{{- $ns := .Release.Namespace }}
{{- $deployment := lookup "apps/v1" "Deployment" $ns (include "meshi.fullname" .) }}
{{- if and (not $deployment) .Release.IsUpgrade }}
{{- range (lookup "apps/v1" "Deployment" $ns "").items }}
{{- $labels := default dict .metadata.labels }}
{{- if and (eq (get $labels "app.kubernetes.io/instance") $.Release.Name) (eq (get $labels "cluster.x-k8s.io/provider") "infrastructure-meshi") }}
{{- $deployment = . }}
{{- end }}
{{- end }}
{{- end }}
{{- default dict $deployment | toJson }}
{{- end }}

{{/*
Whether the values themselves say how people sign in, as before
api.auth.signIn: an auth.yaml of one's own, providers, local users or role
bindings. "true" or empty.
*/}}
{{- define "meshi.valuesSignIn" -}}
{{- $a := .Values.api.auth }}
{{- if or $a.existingConfigMap $a.identityProviders $a.local.enabled $a.roleBindings }}true{{ end }}
{{- end }}

{{/*
Why a release that is being installed keeps to the shared tokens; empty for
a new one, whose people get passwords and app codes. The values come first
(meshi.hindersSignIn), as they need nothing of the cluster; then

  cluster  Helm renders without the cluster
  earlier  something of an earlier release is there
  users    people of an earlier release are there: helm uninstall keeps them
           (those of this namespace, the ones that meshi reads)
  bindings nobody is there, but a role binding that says who manages the
           users: meshi makes no first administrator beside it
*/}}
{{- define "meshi.keepsTokens" -}}
{{- $ns := .Release.Namespace }}
{{- $hinders := include "meshi.hindersSignIn" . }}
{{- if $hinders }}{{ $hinders }}
{{- else if not (include "meshi.asksCluster" .) }}cluster
{{- else if lookup "v1" "Secret" $ns (include "meshi.tokensSecretName" .) }}earlier
{{- else if lookup "v1" "ConfigMap" $ns (printf "%s-auth" (include "meshi.fullname" .)) }}earlier
{{- else if (include "meshi.signInObjects" (list . "MeshiUser") | fromJson).items }}users
{{- else if include "meshi.hasUserAdmins" . }}bindings
{{- end }}
{{- end }}

{{/*
What of the values stands in the way of people with passwords, or is not
known to go with them; empty when nothing does:

  flags      extraArgs say how people sign in, or at which names
  secret     api.auth.existingSecret names tokens of one's own
  ingress    the Ingress has no TLS for its first host
  service    the Service is not ClusterIP: plain http from the network
  hosts      api.allowedHosts: people open an address the chart does not know
  namespace  accounts would be beside the users and their Secrets
  rbac       the chart grants meshi no rights, so not those of sign-in
  scope      the chart is to make nothing outside its namespaces, and sign-in
             brings ClusterRoles for people
  crds       the cluster has no MeshiUser, and the release brings none

With api.auth.publicURL the address is known, whatever stands before meshi.
*/}}
{{- define "meshi.hindersSignIn" -}}
{{- $a := .Values.api.auth }}
{{- $flags := false }}
{{- range .Values.extraArgs }}
{{- if regexMatch "^--?(auth-mode|auth-config|tokens-dir|system-namespace|allowed-hosts)(=|$)" (toString .) }}
{{- $flags = true }}
{{- end }}
{{- end }}
{{- if $flags }}flags
{{- else if $a.existingSecret }}secret
{{- else if and (not $a.publicURL) .Values.ingress.enabled (not (include "meshi.ingressURL" .)) }}ingress
{{- else if and (not $a.publicURL) (ne .Values.service.type "ClusterIP") }}service
{{- else if and (not $a.publicURL) .Values.api.allowedHosts }}hosts
{{- else if include "meshi.accountsInOwnNamespace" . }}namespace
{{- else if not .Values.rbac.create }}rbac
{{- else if and (not .Values.crds.install) (eq (include "meshi.rbacScope" .) "namespaced") }}scope
{{- else if and (not .Values.crds.install) (not (.Capabilities.APIVersions.Has "auth.meshi.zhurko.de/v1alpha1/MeshiUser")) }}crds
{{- end }}
{{- end }}

{{/*
Whether lookup reaches a cluster: "true" or empty. Where it does not it
answers nothing, as for an object that is not there, so the chart asks for
one that every cluster has. (.Capabilities do not tell: Argo CD renders
without the cluster and passes the cluster's APIs.) kube-system is for a
cluster without RBAC, which has no such ClusterRole and forbids nothing.
*/}}
{{- define "meshi.asksCluster" -}}
{{- if lookup "rbac.authorization.k8s.io/v1" "ClusterRole" "" "cluster-admin" }}true
{{- else if lookup "v1" "Namespace" "" "kube-system" }}true
{{- end }}
{{- end }}

{{/*
The objects of a kind of sign-in in the release's namespace, as JSON with the
list "items". Helm ends with an error where the cluster does not know the
kind, and it comes with this release. helm template --dry-run=server knows
the cluster's objects, but not its APIs: there the CRD tells.
*/}}
{{- define "meshi.signInObjects" -}}
{{- $root := index . 0 }}
{{- $kind := index . 1 }}
{{- $known := $root.Capabilities.APIVersions.Has (printf "auth.meshi.zhurko.de/v1alpha1/%s" $kind) }}
{{- if and (not $known) $root.Values.crds.install }}
{{- $known = lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" (printf "%ss.auth.meshi.zhurko.de" (lower $kind)) }}
{{- end }}
{{- $items := list }}
{{- if $known }}
{{- $items = (lookup "auth.meshi.zhurko.de/v1alpha1" $kind $root.Release.Namespace "").items }}
{{- end }}
{{- dict "items" (default list $items) | toJson }}
{{- end }}

{{/*
Whether a role binding in the release's namespace, where no user is, gives
user-admin: "true" or empty. meshi makes no first administrator then
(freshInstallation in internal/auth/local). As there, one that meshi made
for a first administrator who is gone does not count.
*/}}
{{- define "meshi.hasUserAdmins" -}}
{{- $found := false }}
{{- range (include "meshi.signInObjects" (list . "MeshiRoleBinding") | fromJson).items }}
{{- $others := not (dig "metadata" "annotations" "auth.meshi.zhurko.de/first-administrator" "" .) }}
{{- range .spec.subjects }}
{{- if ne .kind "User" }}
{{- $others = true }}
{{- end }}
{{- end }}
{{- if and $others (eq .spec.role "user-admin") }}
{{- $found = true }}
{{- end }}
{{- end }}
{{- if $found }}true{{ end }}
{{- end }}

{{/*
Whether accounts go to the release's namespace, which holds the users, their
sessions and their Secrets: "true" or empty.
*/}}
{{- define "meshi.accountsInOwnNamespace" -}}
{{- $ns := .Release.Namespace }}
{{- $default := include "meshi.defaultNamespace" . }}
{{- $own := eq $default $ns }}
{{- range .Values.accounts }}
{{- if eq (default $default .namespace) $ns }}
{{- $own = true }}
{{- end }}
{{- end }}
{{- if $own }}true{{ end }}
{{- end }}

{{/*
meshi's address where api.auth.publicURL names none: that of the Ingress,
else that of a port-forward.
*/}}
{{- define "meshi.address" -}}
{{- default "http://localhost:8080" (include "meshi.ingressURL" .) }}
{{- end }}

{{/* The Ingress' first host, or empty: no Ingress, or one without a host. */}}
{{- define "meshi.ingressHost" -}}
{{- if .Values.ingress.enabled }}
{{- with first .Values.ingress.hosts }}{{ lower (default "" .host) }}{{ end }}
{{- end }}
{{- end }}

{{/*
https:// and the Ingress' first host, when ingress.tls names it (or
*.example.com for meshi.example.com); else empty. A wildcard is no address.
*/}}
{{- define "meshi.ingressURL" -}}
{{- $host := include "meshi.ingressHost" . }}
{{- $tls := false }}
{{- if and $host (not (contains "*" $host)) }}
{{- range .Values.ingress.tls }}
{{- range .hosts }}
{{- $name := lower (toString .) }}
{{- if or (eq $name $host) (eq $name (printf "*%s" (regexFind "\\..*$" $host))) }}
{{- $tls = true }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- if $tls }}https://{{ $host }}{{ end }}
{{- end }}

{{/*
What NOTES.txt says of a reason why people do not sign in with passwords and
app codes (meshi.keepsTokens and "why" of meshi.auth), and what helps.
*/}}
{{- define "meshi.signInReason" -}}
{{- $root := index . 0 }}
{{- $why := index . 1 }}
{{- $ns := $root.Release.Namespace }}
{{- if eq $why "set" }}api.auth.signIn is token.
{{- else if eq $why "kept" }}This release has the shared tokens, and an upgrade does not change by itself how people sign in.
{{- else if eq $why "unknown" }}The chart found nothing of this release in the cluster, or did not look, and cannot know how people signed in before.
{{- else if eq $why "cluster" }}Helm did not look into the cluster (helm template, a dry run of the client, Argo CD), and so the chart cannot know whether the release is new.
{{- else if eq $why "earlier" }}The Secret {{ include "meshi.tokensSecretName" $root }} or the ConfigMap {{ include "meshi.fullname" $root }}-auth was there before this release.
{{- else if eq $why "users" }}Users of an earlier release are in {{ $ns }} (kubectl -n {{ $ns }} get muser), and the chart cannot know whether they can still sign in. When they can, they do so as before; nobody gets a new one-time password.
{{- else if eq $why "bindings" }}A role binding in {{ $ns }} gives user-admin (kubectl -n {{ $ns }} get mrb), and no user is there. meshi makes no first administrator beside such a binding: delete it first, unless the people it names come through an identity provider.
{{- else if eq $why "secret" }}api.auth.existingSecret names tokens of yours. They go on working for scripts.
{{- else if eq $why "flags" }}extraArgs say how people sign in, or at which names: take those flags out.
{{- else if eq $why "ingress" }}
{{- $host := include "meshi.ingressHost" $root }}
{{- if or (not $host) (contains "*" $host) }}The Ingress' first host is {{ default "empty" $host }}, which is no address to sign in at: set api.auth.publicURL to the https:// address that people open.
{{- else }}The Ingress has no TLS for {{ $host }}, and passwords go over https only: name the host in ingress.tls, or set api.auth.publicURL to the https:// address when TLS ends in front of the Ingress.
{{- end }}
{{- else if eq $why "service" }}The Service is of the type {{ $root.Values.service.type }}, where the network reaches meshi over plain http: put HTTPS in front and set api.auth.publicURL to that address, or set service.type to ClusterIP.
{{- else if eq $why "hosts" }}api.allowedHosts says that people open meshi at an address that the chart does not know: set api.auth.publicURL to it (https://).
{{- else if eq $why "namespace" }}Accounts go to the namespace {{ $ns }}, which would hold the users and their Secrets too: set defaultNamespace, or the namespace of the accounts, to another one.
{{- else if eq $why "rbac" }}rbac.create is false: give meshi's ServiceAccount the rights of sign-in yourself (docs/helm.md, "Rights").
{{- else if eq $why "scope" }}With watchNamespaces and without the CRDs the chart makes nothing outside its namespaces. Sign-in brings ClusterRoles for people: whoever installs the chart must be allowed to make them.
{{- else if eq $why "crds" }}crds.install is false and the cluster does not know MeshiUser: apply the CRDs of this version first (charts/meshi/files/crds).
{{- end }}
{{- end }}
