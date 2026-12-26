#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Checks the Helm chart: its CRDs are those of config/crd/bases, it lints,
# what it renders with each value set in charts/meshi/ci is valid for
# Kubernetes (kubeconform, the custom resources against the CRDs' own
# schemas) and, where it renders auth.yaml, for meshi (hack/authconfig,
# meshi's own loader), NOTES.txt says how to sign in, and values it must
# refuse are refused.
#
#   hack/chart-check.sh            # make chart-check
#
# HELM, KUBECONFORM and K8S_VERSION override the tools and the Kubernetes
# version validated against. hack/kubeconform.sh runs kubeconform.

set -euo pipefail

cd "$(dirname "$0")/.."

HELM=${HELM:-helm}
KUBECONFORM=${KUBECONFORM:-kubeconform}
K8S_VERSION=${K8S_VERSION:-1.34.0}
CHART=charts/meshi
RELEASE=meshi
NAMESPACE=meshi-system
# The cluster serves the CRDs (as on an upgrade): the accounts render.
API_VERSIONS=(--api-versions infrastructure.cluster.x-k8s.io/v1alpha1/MeshiAccount)
# helm template assumes an old Kubernetes (Helm 3: 1.20) unless told.
KUBE_VERSION=(--kube-version "$K8S_VERSION")

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
	echo "chart-check: $*" >&2
	exit 1
}

step() {
	echo "--- $*"
}

step "the chart's CRDs are config/crd/bases (make generate copies them)"
diff -r config/crd/bases "$CHART/files/crds" >/dev/null ||
	fail "$CHART/files/crds differs from config/crd/bases; run make generate (or copy config/crd/bases/*.yaml) and commit"

step "JSON schemas of the CRDs for kubeconform"
go run ./hack/crdschema -out "$work/schemas" config/crd/bases/*.yaml

kubeconform() {
	KUBECONFORM=$KUBECONFORM K8S_VERSION=$K8S_VERSION KUBECONFORM_CACHE=$work/cache hack/kubeconform.sh \
		-schema-location default \
		-schema-location "$work/schemas/{{ .ResourceKind }}_{{ .ResourceAPIVersion }}.json" \
		-schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{ .Group }}/{{ .ResourceKind }}_{{ .ResourceAPIVersion }}.json' \
		"$@"
}

step "helm lint (defaults)"
"$HELM" lint --strict "$CHART"

for values in "$CHART"/ci/*-values.yaml; do
	name=$(basename "$values" -values.yaml)
	step "helm lint, helm template | kubeconform: $name"
	"$HELM" lint --strict "$CHART" -n "$NAMESPACE" -f "$values"
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" -f "$values" "${API_VERSIONS[@]}" >"$work/$name.yaml"
	kubeconform "$work/$name.yaml"
done

# count KIND FILE: the number of objects of a kind in a rendered file.
count() {
	grep -c "^kind: $1\$" "$2" || true
}

# args FILE: the flags of meshi's container in a rendered file, one per
# line (comments left out).
args() {
	awk '/^kind: Deployment$/ { d = 1 } d && /^          args:$/ { a = 1; next } a && !/^            [-#]/ { exit } a && /^            - / { sub(/^            - /, ""); print }' "$1"
}

# volume NAME FILE: the pod's volume NAME in a rendered file.
volume() {
	awk -v name="$1" '$0 == "        - name: " name { v = 1; print; next } v && /^        - / { exit } v' "$2"
}

# has LINE FILE...: a FILE has the line LINE, exactly.
has() {
	local line=$1
	shift
	grep -qxF -- "$line" "$@"
}

# account NAME FILE: the MeshiAccount NAME in a rendered file.
account() {
	awk -v name="  name: $1" '
		/^---/ { if (k && n) printf "%s", doc; doc = ""; k = 0; n = 0; next }
		{ doc = doc $0 "\n" }
		$0 == "kind: MeshiAccount" { k = 1 }
		$0 == name { n = 1 }
		END { if (k && n) printf "%s", doc }' "$2"
}

step "what each value set must render"
[[ $(count ClusterRole "$work/default.yaml") == 1 ]] || fail "default: want one ClusterRole"
[[ $(count Secret "$work/default.yaml") == 1 ]] || fail "default: want the tokens Secret"
[[ $(count CustomResourceDefinition "$work/default.yaml") == 7 ]] || fail "default: want seven CRDs"
grep -q 'helm.sh/resource-policy: keep' "$work/default.yaml" || fail "default: the CRDs must be kept on uninstall"
for crd in meshihostdisks meshiosprofiles; do
	has "  name: $crd.infrastructure.cluster.x-k8s.io" "$work/default.yaml" || fail "default: want the CRD $crd.infrastructure.cluster.x-k8s.io"
done
for crd in meshiusers meshirolebindings meshisessions; do
	has "  name: $crd.auth.meshi.zhurko.de" "$work/default.yaml" || fail "default: want the CRD $crd.auth.meshi.zhurko.de"
done
# The quick start: today's flags and --allowed-hosts; no auth.yaml, no
# ConfigMap, no Role or ClusterRole of sign-in.
# shellcheck disable=SC2016 # $(POD_NAMESPACE) is for the kubelet
want_hosts='--allowed-hosts=meshi,meshi.$(POD_NAMESPACE),meshi.$(POD_NAMESPACE).svc,meshi.$(POD_NAMESPACE).svc.cluster.local,localhost,127.0.0.1,::1'
# shellcheck disable=SC2016
printf '%s\n' --api-bind-address=:8080 --health-probe-bind-address=:8081 --metrics-bind-address=:8082 \
	--leader-elect '--leader-election-namespace=$(POD_NAMESPACE)' --default-namespace=default \
	--default-sync-interval=15m --max-concurrent-operations=4 \
	--max-automatic-operations-per-account=2 --acquisition-for-new-accounts=true --auth-mode=token \
	--tokens-dir=/etc/meshi/tokens "$want_hosts" >"$work/want-args"
args "$work/default.yaml" >"$work/args"
diff "$work/want-args" "$work/args" || fail "default: want the quick start's flags and --allowed-hosts only (diff above)"
[[ $(count ConfigMap "$work/default.yaml") == 0 ]] || fail "default: want no ConfigMap"
[[ $(count Role "$work/default.yaml") == 1 ]] || fail "default: want the leader election's Role only"
if grep -qE 'checksum/auth|/etc/meshi/auth|^  name: meshi-auth' "$work/default.yaml"; then
	fail "default: want nothing of sign-in sessions"
fi
# The helm test pod asks for <fullname>.<namespace>.svc, which the check
# allows once the kubelet expands $(POD_NAMESPACE).
test_host=$(grep -o "http://[^/:]*\.$NAMESPACE\.svc[:/]" "$work/default.yaml" | head -1)
test_host=${test_host#http://}
test_host=${test_host%?}
[[ -n $test_host ]] || fail "default: the helm test pod's URL not found"
[[ ",${want_hosts#--allowed-hosts=}," == *",${test_host%."$NAMESPACE".svc}.\$(POD_NAMESPACE).svc,"* ]] ||
	fail "default: the helm test pod's host $test_host is not in $want_hosts"
[[ $(count Secret "$work/auth-none.yaml") == 0 ]] || fail "auth-none: want no tokens Secret"
grep -q -- '--auth-mode=none' "$work/auth-none.yaml" || fail "auth-none: want --auth-mode=none"
if grep -q -- '--tokens-dir' "$work/auth-none.yaml"; then fail "auth-none: want no --tokens-dir"; fi
[[ $(count ClusterRole "$work/watch-namespaces.yaml") == 0 ]] || fail "watch-namespaces: want no ClusterRole"
[[ $(count Role "$work/watch-namespaces.yaml") == 3 ]] || fail "watch-namespaces: want a Role in each of 2 namespaces and the leader election's"
# meshi's rules, in the ClusterRole and in the Role of each namespace.
for rules in 'default 1' 'watch-namespaces 2'; do
	read -r name want <<<"$rules"
	for resources in '"meshiaccounts", "meshihosts", "meshihostdisks", "meshiosprofiles"' \
		'"meshiaccounts/status", "meshihosts/status", "meshihostdisks/status", "meshiosprofiles/status"' \
		'"meshiaccounts/finalizers", "meshihosts/finalizers"'; do
		got=$(grep -cxF -- "    resources: [$resources]" "$work/$name.yaml" || true)
		[[ $got == "$want" ]] || fail "$name: the rule for [$resources] is there $got times, want $want"
	done
done
[[ $(count Secret "$work/watch-namespaces.yaml") == 0 ]] || fail "watch-namespaces: want no tokens Secret with existingSecret"
grep -q -- '--watch-namespaces=infra,team-a' "$work/watch-namespaces.yaml" || fail "watch-namespaces: want --watch-namespaces=infra,team-a"
for kind in Ingress ServiceMonitor PodDisruptionBudget NetworkPolicy; do
	[[ $(count "$kind" "$work/full.yaml") == 1 ]] || fail "full: want one $kind"
done
[[ $(count MeshiAccount "$work/full.yaml") == 2 ]] || fail "full: want two MeshiAccounts"
# robot-main logs in with a key and a password, cloud-main with a password
# that may go to a new host key.
account robot-main "$work/full.yaml" >"$work/robot-main.yaml"
account cloud-main "$work/full.yaml" >"$work/cloud-main.yaml"
grep -A1 -x '    sshKeyRef:' "$work/robot-main.yaml" | has '      name: robot-main-ssh' - ||
	fail "full: want robot-main's sshKeyRef"
grep -A1 -x '    passwordRef:' "$work/robot-main.yaml" | has '      name: robot-main-root-password' - ||
	fail "full: want robot-main's passwordRef"
if grep -q 'passwordToNewHostKey' "$work/robot-main.yaml"; then fail "full: want no passwordToNewHostKey on robot-main"; fi
grep -A1 -x '    passwordRef:' "$work/cloud-main.yaml" | has '      name: cloud-main-root-password' - ||
	fail "full: want cloud-main's passwordRef"
has '    passwordToNewHostKey: true' "$work/cloud-main.yaml" || fail "full: want cloud-main's passwordToNewHostKey"
has '  paused: true' "$work/cloud-main.yaml" || fail "full: want cloud-main paused"
if grep -q 'paused' "$work/robot-main.yaml"; then fail "full: want no paused on robot-main, which does not say"; fi
if grep -q 'sshKeyRef' "$work/cloud-main.yaml"; then fail "full: want no sshKeyRef on cloud-main, which has a password only"; fi
# robot-main has its key kept at the ISP; for cloud-main, which does not say,
# the chart writes nothing.
has '    registerKey: true' "$work/robot-main.yaml" || fail "full: want robot-main's registerKey"
if grep -q 'registerKey' "$work/cloud-main.yaml"; then fail "full: want no registerKey on cloud-main"; fi
# A false is written: helm leaves alone what the chart does not name, so the
# values could not turn off what the UI turned on. Not that of paused: an
# upgrade must not resume an account that somebody paused in the UI.
off='accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].paused=false'
off+=',accounts[0].inspection.existingSecret=k,accounts[0].inspection.passwordToNewHostKey=false,accounts[0].inspection.registerKey=false'
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "${API_VERSIONS[@]}" \
	--set "$off" >"$work/off.yaml"
for line in '    passwordToNewHostKey: false' '    registerKey: false'; do
	has "$line" "$work/off.yaml" || fail "a value that is false: want \"$line\" in the account"
done
if grep -qx '  paused: .*' "$work/off.yaml"; then fail "paused=false: want no paused in the account"; fi
# Whether meshi restarts new servers by itself is what the values say. Where they
# say nothing the chart leaves it alone, and required=false turns it off, as the
# CRD takes no newServers without it.
has '      newServers: true' "$work/robot-main.yaml" || fail "full: want robot-main's newServers"
if grep -q 'newServers' "$work/cloud-main.yaml"; then fail "full: want no newServers on cloud-main"; fi
for required in true false; do
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "${API_VERSIONS[@]}" \
		--set "$off,accounts[0].acquisition.enabled=true,accounts[0].acquisition.rescue.required=$required" >"$work/rescue-$required.yaml"
done
if grep -q '      newServers: ' "$work/rescue-true.yaml"; then fail "required=true: want no newServers where the values have none"; fi
has '      newServers: false' "$work/rescue-false.yaml" || fail "required=false: want newServers: false"
# robot-main has its hosts acquired; cloud-main does not say, so the chart
# writes nothing, whatever the default for new accounts is.
grep -A1 -x '  acquisition:' "$work/robot-main.yaml" | has '    enabled: true' - ||
	fail "full: want robot-main's acquisition enabled"
args "$work/full.yaml" >"$work/args"
has '--ump-storage=https://storage.example.com/ump/dl' "$work/args" || fail "full: want --ump-storage with ump.storage"
has '--ump-rescue-version=2026.12.16' "$work/args" || fail "full: want --ump-rescue-version with ump.rescueVersion"
has "$want_hosts,meshi.example.com" "$work/args" || fail "full: want the Ingress host in --allowed-hosts"
has '--multi-namespace' "$work/args" || fail "full: want --multi-namespace (multiNamespace)"
has '--max-automatic-operations-per-account=3' "$work/args" || fail "full: want --max-automatic-operations-per-account=3"
has '--acquisition-for-new-accounts=false' "$work/args" || fail "full: want --acquisition-for-new-accounts=false"

for name in auth-oidc auth-local; do
	args "$work/$name.yaml" >"$work/args"
	[[ $(count ConfigMap "$work/$name.yaml") == 1 ]] || fail "$name: want the ConfigMap with auth.yaml"
	grep -q '^        checksum/auth: [0-9a-f]\{64\}$' "$work/$name.yaml" || fail "$name: want checksum/auth"
	has '--auth-config=/etc/meshi/auth/auth.yaml' "$work/args" || fail "$name: want --auth-config"
	# shellcheck disable=SC2016
	has '--system-namespace=$(POD_NAMESPACE)' "$work/args" || fail "$name: want --system-namespace=\$(POD_NAMESPACE)"
	has '  name: meshi-auth' "$work/$name.yaml" || fail "$name: want the ConfigMap and the Role meshi-auth"
	for role in admin viewer binding-editor; do
		has "  name: meshi-auth-$role" "$work/$name.yaml" || fail "$name: want the ClusterRole meshi-auth-$role"
	done
	if volume auth-config "$work/$name.yaml" | grep -q 'optional: true'; then
		fail "$name: the chart's own ConfigMap is mounted as optional"
	fi
done
args "$work/auth-oidc.yaml" >"$work/args"
has "$want_hosts,meshi.example.com,meshi.internal.example.com" "$work/args" ||
	fail "auth-oidc: want the Ingress host and api.allowedHosts in --allowed-hosts"
has '--trusted-proxies=10.244.0.0/16' "$work/args" || fail "auth-oidc: want --trusted-proxies"
has '--tokens-dir=/etc/meshi/tokens' "$work/args" || fail "auth-oidc: want the shared tokens"
has '              mountPath: /etc/meshi/auth-ca/keycloak' "$work/auth-oidc.yaml" || fail "auth-oidc: want the CA bundle of keycloak"
has '        caFile: /etc/meshi/auth-ca/keycloak/ca.crt' "$work/auth-oidc.yaml" || fail "auth-oidc: want caFile in auth.yaml"
args "$work/auth-local.yaml" >"$work/args"
has '--tokens-dir=' "$work/args" || fail "auth-local: want --tokens-dir= (no shared tokens)"
if grep -q 'mountPath: /etc/meshi/tokens' "$work/auth-local.yaml"; then fail "auth-local: want no tokens volume"; fi

step "meshi takes the auth.yaml the chart renders (hack/authconfig)"
go run ./hack/authconfig "$work/auth-oidc.yaml" "$work/auth-local.yaml"

step "api.auth.existingConfigMap: mounted as optional, the Role, nothing rendered"
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" --set api.auth.existingConfigMap=my-auth >"$work/existing.yaml"
volume auth-config "$work/existing.yaml" >"$work/volume"
has '            name: my-auth' "$work/volume" || fail "existingConfigMap: want the volume of my-auth"
has '            optional: true' "$work/volume" || fail "existingConfigMap: want the volume optional"
args "$work/existing.yaml" >"$work/args"
has '--auth-config=/etc/meshi/auth/auth.yaml' "$work/args" || fail "existingConfigMap: want --auth-config"
# shellcheck disable=SC2016
has '--system-namespace=$(POD_NAMESPACE)' "$work/args" || fail "existingConfigMap: want --system-namespace"
has '  name: meshi-auth' "$work/existing.yaml" || fail "existingConfigMap: want the Role meshi-auth"
[[ $(count ConfigMap "$work/existing.yaml") == 0 ]] || fail "existingConfigMap: want no ConfigMap rendered"
if grep -q 'checksum/auth' "$work/existing.yaml"; then fail "existingConfigMap: want no checksum/auth"; fi

step "NOTES.txt says how to sign in"
# Only Helm 4 renders NOTES.txt without a cluster: Helm 3's install
# --dry-run=client still asks the cluster for its version. CI checks
# NOTES.txt with Helm 4.
if [[ $("$HELM" version --template '{{.Version}}') == v3.* ]]; then
	echo "skipped: Helm 3 renders NOTES.txt only against a cluster"
else
# notes WHAT ARGS...: NOTES.txt of an install with ARGS, into $work/notes.
notes() {
	local what=$1
	shift
	"$HELM" install "$RELEASE" "$CHART" -n "$NAMESPACE" --dry-run=client "$@" >"$work/install" 2>"$work/err" ||
		fail "NOTES of $what: $(cat "$work/err")"
	sed -n '/^NOTES:$/,$p' "$work/install" >"$work/notes"
	[[ -s $work/notes ]] || fail "NOTES of $what: none rendered"
}
notes default
grep -q "get secret meshi-api-tokens -o jsonpath='{.data.admin}'" "$work/notes" || fail "NOTES default: want the token command"
if grep -q 'WARNING' "$work/notes"; then fail "NOTES default: want no WARNING"; fi
# One namespace: the inventory's; several: all.
has '  kubectl get macct,mhost -n default' "$work/notes" || fail "NOTES default: want kubectl get in the namespace default"
for crd in 'MeshiHostDisks (mdisks)' 'MeshiOSProfile (mosp)'; do
	grep -qF "$crd" "$work/notes" || fail "NOTES default: want $crd among the CRDs"
done
notes "CRDs of one's own" --set crds.install=false
grep -q 'without the CRD of MeshiHostDisks (mdisks) or MeshiOSProfile (mosp) meshi stops' "$work/notes" || fail "NOTES crds.install=false: want what a missing CRD does"
grep -qF 'spec.inspection.registerKey' "$work/notes" || fail "NOTES crds.install=false: want that older CRDs refuse a new account's registerKey"
notes "one watched namespace" --set 'watchNamespaces={infra}'
has '  kubectl get macct,mhost -n infra' "$work/notes" || fail "NOTES one watched namespace: want kubectl get in infra"
notes multiNamespace --set multiNamespace=true
has '  kubectl get macct,mhost -A' "$work/notes" || fail "NOTES multiNamespace: want kubectl get -A"
notes auth-oidc -f "$CHART/ci/auth-oidc-values.yaml"
has '       https://meshi.example.com/auth/callback/corp (Example Corp)' "$work/notes" || fail "NOTES auth-oidc: want the redirect URIs"
grep -q "create secret generic meshi-idp-keycloak --from-literal=client-secret=" "$work/notes" || fail "NOTES auth-oidc: want the client secrets' commands"
grep -q '^NOTE: no maxAuthAge for the provider(s) keycloak:' "$work/notes" || fail "NOTES auth-oidc: want the providers without maxAuthAge (keycloak only)"
grep -q '^NOTE: networkPolicy.egress is on' "$work/notes" || fail "NOTES auth-oidc: want the egress note"
notes auth-local -f "$CHART/ci/auth-local-values.yaml"
grep -q "get secret meshi-auth-bootstrap -o jsonpath='{.data.password}'" "$work/notes" || fail "NOTES auth-local: want the bootstrap command"
has '     On a fresh installation meshi makes the first administrator admin.' "$work/notes" || fail "NOTES auth-local: want that only a fresh installation makes the first administrator"
grep -q 'port-forward svc/meshi 8080:80$' "$work/notes" || fail "NOTES auth-local: want the port-forward to publicURL's port"
grep -q '^  api.auth.local.password.composition=none, floor letters-and-digits' "$work/notes" || fail "NOTES auth-local: want the settings below their floor"
if grep -q 'meshi-api-tokens' "$work/notes"; then fail "NOTES auth-local: want no token command (tokens are off)"; fi
notes full -f "$CHART/ci/full-values.yaml"
grep -q '^WARNING: the Ingress is on and api.trustedProxies is empty' "$work/notes" || fail "NOTES full: want the trustedProxies warning"
has '  kubectl get macct,mhost -A' "$work/notes" || fail "NOTES full: want kubectl get -A"
notes "an account in another namespace" --set 'accounts[0].name=a,accounts[0].type=hetzner-cloud,accounts[0].existingSecret=s,accounts[0].namespace=infra'
has '  kubectl get macct,mhost -A' "$work/notes" || fail "NOTES with an account in infra: want kubectl get -A"
notes "a wildcard Ingress host" --set ingress.enabled=true --set 'ingress.hosts[0].host=*.example.com'
grep -q '^NOTE: the Ingress host \*.example.com is a wildcard' "$work/notes" || fail "NOTES: want the wildcard Ingress host note"
fi

step "accounts wait for a cluster that serves the CRDs"
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" -f "$CHART/ci/full-values.yaml" >"$work/first-install.yaml"
[[ $(count MeshiAccount "$work/first-install.yaml") == 0 ]] || fail "full: accounts rendered although the cluster does not serve MeshiAccount"

step "values the chart refuses"
# refuse WANT ARGS...: helm template with ARGS fails with an error that
# says WANT.
refuse() {
	local want=$1
	shift
	if "$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "$@" >/dev/null 2>"$work/err"; then
		fail "rendered, want an error saying \"$want\": $*"
	fi
	grep -qF -- "$want" "$work/err" ||
		fail "want an error saying \"$want\", got: $(cat "$work/err")"
	echo "refused: $want"
}
refuse "rbac.scope namespaced needs watchNamespaces" --set rbac.scope=namespaced
refuse 'defaultNamespace "default" is not one of watchNamespaces' --set 'watchNamespaces={infra}' --set defaultNamespace=default
refuse 'in namespace "other", which is not one of watchNamespaces' --set 'watchNamespaces={infra}' \
	--set 'accounts[0].name=a,accounts[0].type=hetzner-cloud,accounts[0].existingSecret=s,accounts[0].namespace=other'
refuse "/api/auth/mode" --set api.auth.mode=basic
refuse "/accounts/0/type" --set 'accounts[0].name=a,accounts[0].type=ovh,accounts[0].existingSecret=s'
refuse "existingSecret" --set 'accounts[0].name=a,accounts[0].type=hetzner-robot'
refuse "/accounts/0/inspection" --set 'accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].inspection.user=root'
refuse "/accounts/0/inspection/registerKey" --set 'accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].inspection.existingSecret=k,accounts[0].inspection.registerKey=maybe'
refuse "/accounts/0/name" --set 'accounts[0].name=a-very-long-account-name-that-is-too-long-for-hosts,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s'
refuse "replicas" --set replicas=2
refuse "/defaultSyncInterval" --set defaultSyncInterval=often
refuse "/multiNamespace" --set multiNamespace=maybe
refuse "/maxAutomaticOperationsPerAccount" --set maxAutomaticOperationsPerAccount=0
refuse "/acquisition/enabledForNewAccounts" --set acquisition.enabledForNewAccounts=maybe
refuse "/accounts/0/acquisition" --set 'accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s' --set-json 'accounts[0].acquisition={}'
refuse "/accounts/0/acquisition/rescue/newServers" --set 'accounts[0].name=a,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].acquisition.enabled=true,accounts[0].acquisition.rescue.required=true,accounts[0].acquisition.rescue.newServers=maybe'
refuse "/ump/storage" --set ump.storage=ftp://storage.example.com
refuse "/ump/storage" --set ump.storage=https://ops@storage.example.com/dl
refuse "/ump/storage" --set 'ump.storage=https://ops:12345/x@storage.example.com/dl'
refuse "/ump/storage" --set 'ump.storage=https://storage.example.com/dl?a=b'
refuse "/ump/rescueVersion" --set 'ump.rescueVersion=2026/12/16'
refuse "/ump/rescueVersion" --set 'ump.rescueVersion=..'
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none --set networkPolicy.enabled=true
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none \
	--set 'networkPolicy.apiFrom[0].podSelector.matchLabels.app=oauth2-proxy'
refuse "serviceAccount.create is false and serviceAccount.name is empty" --set serviceAccount.create=false

# Sign-in (docs/authentication.md).
url=(--set api.auth.publicURL=https://meshi.example.com)
# provider ID PRESET: a provider of that preset for --set-json.
provider() {
	printf '{"id":"%s",%s,"clientID":"c","clientSecretRef":{"name":"s","key":"k"}}' "$1" "$2"
}
okta=$(provider okta '"okta":{"domain":"example.okta.com","restrictedByProvider":true}')
binding='{"name":"admins","role":"admin","namespaces":["*"],"subjects":[{"kind":"Group","provider":"okta","name":"admins"}]}'
refuse 'api.auth.publicURL "http://meshi.example.com" is not https://' --set api.auth.publicURL=http://meshi.example.com
refuse "at '/api/auth/publicURL'" --set api.auth.publicURL=ftp://meshi.example.com
refuse 'api.auth.publicURL "https://meshi.example.com/meshi" is not a scheme and a host' --set api.auth.publicURL=https://meshi.example.com/meshi
refuse 'is not a scheme and a host' --set 'api.auth.publicURL=https://meshi.example.com/?a=b'
refuse "api.auth.identityProviders need api.auth.publicURL" --set-json "api.auth.identityProviders=[$okta]"
refuse "api.auth.local.enabled needs api.auth.publicURL" --set api.auth.local.enabled=true
refuse "api.auth.roleBindings need api.auth.publicURL" --set-json "api.auth.roleBindings=[$binding]"
refuse "api.auth.local.bootstrap.username admin is a local user" "${url[@]}" --set api.auth.local.bootstrap.username=admin
refuse "api.auth.mode none comes with api.auth.publicURL" "${url[@]}" --set api.auth.mode=none --set api.auth.allowUnrestrictedNone=true
refuse "api.auth.tokens.enabled is false without api.auth.publicURL" --set api.auth.tokens.enabled=false
refuse "api.auth.tokens.enabled is false without api.auth.identityProviders or api.auth.local.enabled" "${url[@]}" \
	--set api.auth.tokens.enabled=false
refuse "api.auth.proxyUserHeader X-Auth-Request-Email needs api.auth.mode none" --set api.auth.proxyUserHeader=X-Auth-Request-Email \
	--set 'api.trustedProxies={10.0.0.0/8}'
refuse "api.auth.proxyUserHeader X-Auth-Request-Email comes with api.auth.allowUnrestrictedNone" --set api.auth.mode=none \
	--set api.auth.allowUnrestrictedNone=true --set api.auth.proxyUserHeader=X-Auth-Request-Email --set 'api.trustedProxies={10.0.0.0/8}'
refuse "api.auth.proxyUserHeader X-Auth-Request-Email needs api.trustedProxies" -f "$CHART/ci/auth-none-values.yaml" \
	--set api.auth.proxyUserHeader=X-Auth-Request-Email
refuse "/api/auth/proxyUserHeader" --set 'api.auth.proxyUserHeader=X Auth'
refuse "api.auth.existingConfigMap my-auth comes with api.auth.publicURL" --set api.auth.existingConfigMap=my-auth "${url[@]}"
refuse "api.auth.existingConfigMap my-auth comes with api.auth.identityProviders" --set api.auth.existingConfigMap=my-auth \
	--set-json "api.auth.identityProviders=[$okta]"
refuse "api.auth.existingConfigMap my-auth comes with api.auth.roleBindings" --set api.auth.existingConfigMap=my-auth \
	--set-json "api.auth.roleBindings=[$binding]"
refuse "api.auth.existingConfigMap my-auth comes with api.auth.local.enabled" --set api.auth.existingConfigMap=my-auth \
	--set api.auth.local.enabled=true
refuse "while accounts added without a namespace go to the release's namespace \"$NAMESPACE\"" "${url[@]}" --set "defaultNamespace=$NAMESPACE"
refuse "accounts: robot is in the release's namespace \"$NAMESPACE\" while api.auth.publicURL is set" "${url[@]}" \
	--set "accounts[0].name=robot,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].namespace=$NAMESPACE"
# A provider without its restriction: the schema refuses it, and so does
# meshi.validate, naming the provider, when the schema is skipped.
refuse "at '/api/auth/identityProviders/0/okta': 'anyOf' failed" "${url[@]}" \
	--set-json "api.auth.identityProviders=[$(provider okta '"okta":{"domain":"example.okta.com"}')]"
skip=(--skip-schema-validation "${url[@]}")
refuse "api.auth.identityProviders[0] (okta): anyone with an account at the provider could sign in: set okta.allowedGroups" "${skip[@]}" \
	--set-json "api.auth.identityProviders=[$(provider okta '"okta":{"domain":"example.okta.com"}')]"
refuse "api.auth.identityProviders[0] (sso): anyone with an account at the provider could sign in: set keycloak.allowedGroups" "${skip[@]}" \
	--set-json "api.auth.identityProviders=[$(provider sso '"keycloak":{"url":"https://sso.example.com","realm":"r"}')]"
refuse "api.auth.identityProviders[0] (dex): anyone with an account at the provider could sign in: set oidc.allowedGroups or oidc.allowedEmailDomains" "${skip[@]}" \
	--set-json "api.auth.identityProviders=[$(provider dex '"oidc":{"issuer":"https://dex.example.com"}')]"
refuse "set google.domains" "${skip[@]}" --set-json "api.auth.identityProviders=[$(provider google '"google":{"domains":[]}')]"
refuse "set github.organizations" "${skip[@]}" --set-json "api.auth.identityProviders=[$(provider github '"github":{}')]"
refuse 'entra.tenantID "common" is not one organization' "${skip[@]}" \
	--set-json "api.auth.identityProviders=[$(provider corp '"entra":{"tenantID":"common"}')]"
refuse "/api/auth/identityProviders/0/entra/tenantID" "${url[@]}" \
	--set-json "api.auth.identityProviders=[$(provider corp '"entra":{"tenantID":"9188040d-6c4f-4c6b-b112-36a304b66dad"}')]"
refuse "on gitlab.com, set gitlab.groups" "${skip[@]}" --set-json "api.auth.identityProviders=[$(provider gitlab '"gitlab":{}')]"
refuse "/api/auth/identityProviders/0/gitlab" "${url[@]}" \
	--set-json "api.auth.identityProviders=[$(provider gitlab '"gitlab":{"url":"https://gitlab.com"}')]"
refuse "set exactly one of google, github, entra, gitlab, okta, keycloak and oidc (found 2)" "${skip[@]}" \
	--set-json "api.auth.identityProviders=[$(provider two '"google":{"domains":["example.com"]},"github":{"organizations":["example"]}')]"
refuse "'oneOf' failed" "${url[@]}" --set-json 'api.auth.identityProviders=[{"id":"none","clientID":"c","clientSecretRef":{"name":"s","key":"k"}}]'
refuse "a second provider with the ID okta" "${url[@]}" --set-json "api.auth.identityProviders=[$okta,$okta]"
refuse "the subject Group \"admins\" names the provider okta, which is not in api.auth.identityProviders" "${url[@]}" \
	--set-json "api.auth.roleBindings=[$binding]"
refuse "/api/auth/roleBindings/0/namespaces" "${url[@]}" --set-json "api.auth.identityProviders=[$okta]" \
	--set-json 'api.auth.roleBindings=[{"name":"access","role":"user-admin","namespaces":["team-a"],"subjects":[{"kind":"Group","provider":"okta","name":"admins"}]}]'
refuse "/api/auth/roleBindings/0/name" "${url[@]}" \
	--set-json 'api.auth.roleBindings=[{"name":"bootstrap","role":"admin","namespaces":["*"],"subjects":[{"kind":"User","name":"alice"}]}]'
refuse "/api/auth/roleBindings/0/subjects/0" "${url[@]}" \
	--set-json 'api.auth.roleBindings=[{"name":"admins","role":"admin","namespaces":["*"],"subjects":[{"kind":"Group","name":"admins"}]}]'
refuse "/api/auth/sessions/maxPerUser" "${url[@]}" --set api.auth.sessions.maxPerUser=0
refuse "/api/auth/sessions/codeValidFor" "${url[@]}" --set api.auth.sessions.codeValidFor=15
refuse "/api/auth/local/password/maxAge" "${url[@]}" --set api.auth.local.password.maxAge=90d
refuse "/api/allowedHosts/0" --set 'api.allowedHosts={https://meshi.example.com}'
refuse "/api/trustedProxies/0" --set 'api.trustedProxies={proxy.example.com}'

step "what those checks let through"
# render WHAT ARGS...: helm template with ARGS renders (into $work/out.yaml).
render() {
	local what=$1
	shift
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "$@" >"$work/out.yaml" 2>"$work/err" ||
		fail "$what: $(cat "$work/err")"
}
render "auth mode none, acknowledged without a NetworkPolicy" --set api.auth.mode=none --set api.auth.allowUnrestrictedNone=true
render "an own ServiceAccount" --set serviceAccount.create=false --set serviceAccount.name=meshi-own
grep -q 'name: meshi-own' "$work/out.yaml" || fail "an own ServiceAccount: meshi's rights are not bound to it"
if grep -q 'name: default$' "$work/out.yaml"; then fail "an own ServiceAccount: something is bound to default"; fi
render "no ServiceAccount, no RBAC" --set serviceAccount.create=false --set rbac.create=false
if grep -q '^kind: \(Cluster\)\?Role' "$work/out.yaml"; then fail "no RBAC: want no Role or ClusterRole"; fi
render "no RBAC with sign-in" --set rbac.create=false "${url[@]}"
if grep -q '^kind: \(Cluster\)\?Role' "$work/out.yaml"; then fail "no RBAC with sign-in: want no Role or ClusterRole"; fi
render "auth mode none with the proxy user header" -f "$CHART/ci/auth-none-values.yaml" \
	--set api.auth.proxyUserHeader=X-Auth-Request-Email --set 'api.trustedProxies={10.0.0.0/8}'
args "$work/out.yaml" >"$work/args"
has '--proxy-user-header=X-Auth-Request-Email' "$work/args" || fail "auth mode none: want --proxy-user-header"
has '--trusted-proxies=10.0.0.0/8' "$work/args" || fail "auth mode none: want --trusted-proxies"
if grep -q -- '--auth-config' "$work/args"; then fail "auth mode none: want no --auth-config"; fi
render "publicURL on the IPv6 loopback" --set 'api.auth.publicURL=http://[::1]:8080' --set api.auth.local.enabled=true
has "$want_hosts" <(args "$work/out.yaml") || fail "publicURL on [::1]: want ::1 once in --allowed-hosts"
render "tokens off with an existing ConfigMap" --set api.auth.existingConfigMap=my-auth --set api.auth.tokens.enabled=false
has '--tokens-dir=' <(args "$work/out.yaml") || fail "tokens off: want --tokens-dir="
render "a wildcard Ingress host" --set ingress.enabled=true --set 'ingress.hosts[0].host=*.example.com'
has "$want_hosts" <(args "$work/out.yaml") || fail "a wildcard Ingress host: want it left out of --allowed-hosts"
render "namespaces in the UI" --set multiNamespace=true
has '--multi-namespace' <(args "$work/out.yaml") || fail "multiNamespace: want --multi-namespace"
# helm upgrade --reuse-values leaves out the values a release before them
# did not have; null does the same.
render "the values of a release before acquisition" --set acquisition=null --set maxAutomaticOperationsPerAccount=null
if args "$work/out.yaml" | grep -q -- '--acquisition-for-new-accounts\|--max-automatic-operations-per-account'; then
	fail "the values of a release before acquisition: want neither of its flags"
fi
# What helm upgrade --reuse-values renders after a release without ump.
render "values of a release before OS profiles" --set ump=null
if grep -q -- '--ump-storage\|--ump-rescue-version' <(args "$work/out.yaml"); then fail "ump=null: want no --ump-storage, no --ump-rescue-version"; fi

echo "chart-check: ok"
