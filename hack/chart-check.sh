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
[[ $(count CustomResourceDefinition "$work/default.yaml") == 10 ]] || fail "default: want ten CRDs"
grep -q 'helm.sh/resource-policy: keep' "$work/default.yaml" || fail "default: the CRDs must be kept on uninstall"
for crd in meshihostdisks meshiosprofiles meshiclusters meshimachines meshimachinetemplates; do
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
# For clusters: the flag, and the rights in the ClusterRole or in a Role of each
# listed namespace; nothing of it without a list. internal/clusters compares the
# rules with config/rbac, and runs with those.
# cluster_rules FILE [NAMESPACE]: they, in the ClusterRole or in the Role there.
cluster_rules() {
	if [[ -z ${2:-} ]]; then
		awk '$0 == "  # For clusters (clusters.namespaces)." { r = 1; next } r && $0 == "" { exit } r' "$1"
	else
		awk -v ns="  namespace: $2" '/^---/ { k = n = r = 0 } $0 == "kind: Role" { k = 1 } $0 == "  name: meshi-clusters" { n = k }
			$0 == ns { r = n } $0 == "" { p = 0 } p; $0 == "rules:" { p = r }' "$1"
	fi
}
cat >"$work/want-rules" <<'EOF'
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
EOF
for name in default watch-namespaces full; do
	if grep -qE -- 'cluster-namespaces|"cluster\.x-k8s\.io"|"meshimachines' "$work/$name.yaml"; then fail "$name: want nothing for clusters, which nobody listed"; fi
done
[[ $(count ClusterRole "$work/clusters.yaml") == 0 ]] || fail "clusters: want no ClusterRole"
[[ $(count Role "$work/clusters.yaml") == 4 ]] || fail "clusters: want a Role in the inventory's namespace, in each of the 2 listed ones, and the leader election's"
[[ $(count RoleBinding "$work/clusters.yaml") == 4 ]] || fail "clusters: want a RoleBinding for each Role"
has '--cluster-namespaces=team-a-clusters,team-b-clusters' <(args "$work/clusters.yaml") || fail "clusters: want --cluster-namespaces with clusters.namespaces"
for ns in team-a-clusters team-b-clusters; do
	cluster_rules "$work/clusters.yaml" "$ns" | diff "$work/want-rules" - || fail "clusters: want these rules in $ns, and no others (diff above)"
done
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" --set 'clusters.namespaces={clusters}' >"$work/clusters-everywhere.yaml"
[[ $(count ClusterRole "$work/clusters-everywhere.yaml") == 1 ]] || fail "clusters, watching all namespaces: want one ClusterRole"
[[ $(count Role "$work/clusters-everywhere.yaml") == 1 ]] || fail "clusters, watching all namespaces: want the leader election's Role only"
has '--cluster-namespaces=clusters' <(args "$work/clusters-everywhere.yaml") || fail "clusters, watching all namespaces: want --cluster-namespaces"
cluster_rules "$work/clusters-everywhere.yaml" | diff "$work/want-rules" - || fail "clusters, watching all namespaces: want these rules in the ClusterRole, and no others (diff above)"
# helm upgrade --reuse-values after a release without the values.
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" --is-upgrade --set clusters=null >"$work/out.yaml"
if grep -q -- '--cluster-namespaces' <(args "$work/out.yaml"); then fail "the values of a release before clusters: want no --cluster-namespaces"; fi
[[ $(count Secret "$work/watch-namespaces.yaml") == 0 ]] || fail "watch-namespaces: want no tokens Secret with existingSecret"
grep -q -- '--watch-namespaces=infra,team-a' "$work/watch-namespaces.yaml" || fail "watch-namespaces: want --watch-namespaces=infra,team-a"
# Talos's port, once, to where SSH may go; without egress there is no rule.
[[ $(grep -c '^        - port: 50000$' "$work/full.yaml") == 1 ]] || fail "full: want one egress rule with Talos's port 50000"
if grep -q 'port: 50000' "$work/default.yaml"; then fail "default: want no rule with port 50000"; fi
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
# Terminals on hosts: off wherever nobody turned them on, and meshi knows its
# node where they are on.
for name in auth-oidc two-factor password; do
	grep -A1 -x '    terminal:' "$work/$name.yaml" | has '      enabled: false' - || fail "$name: want terminals off"
	if grep -q 'NODE_IP' "$work/$name.yaml"; then fail "$name: want no address of the node without terminals"; fi
done
grep -A3 -x '    terminal:' "$work/auth-local.yaml" >"$work/terminal"
for line in '      enabled: true' '      maxDuration: 2h' '      idleTimeout: 30m'; do
	has "$line" "$work/terminal" || fail "auth-local: want \"$line\" of terminals"
done
# node_address WHAT FILE: meshi in the rendered FILE is told its node's address.
node_address() {
	# shellcheck disable=SC2016 # $(NODE_IP) is for the kubelet
	has '--node-addresses=$(NODE_IP)' <(args "$2") || fail "$1: want --node-addresses with terminals"
	grep -A3 -x '            - name: NODE_IP' "$2" | has '                  fieldPath: status.hostIP' - || fail "$1: want NODE_IP from the pod's status"
}
node_address auth-local "$work/auth-local.yaml"

step "meshi takes the auth.yaml the chart renders (hack/authconfig)"
go run ./hack/authconfig "$work/auth-oidc.yaml" "$work/auth-local.yaml" "$work/two-factor.yaml" "$work/password.yaml"

step "api.auth.signIn: people, with an app code or without, and the token wherever the chart cannot know"
# What asks the cluster is in hack/authconfig/signin_test.go, with a
# kube-apiserver, and in hack/kind-test.sh.
#
# sign_in WHAT FILE SIGN_IN ADDRESS TOKENS: people sign in to the rendered
# FILE at ADDRESS as api.auth.signIn SIGN_IN has it, and shared tokens are
# accepted when TOKENS is tokens; tokens-only: with the shared tokens alone.
sign_in() {
	local what=$1 file=$2 sign_in=$3 address=${4:-} tokens=${5:-}
	args "$file" >"$work/args"
	if [[ $sign_in == tokens-only ]]; then
		has '--tokens-dir=/etc/meshi/tokens' "$work/args" || fail "$what: want the shared tokens"
		if grep -q -- '--auth-config' "$work/args"; then fail "$what: want no --auth-config"; fi
		if grep -q 'auth.meshi.zhurko.de/sign-in: \(two-factor\|password\)' "$file"; then fail "$what: want no mark of people"; fi
		if grep -q '^    publicURL: ' "$file"; then fail "$what: want no auth.yaml"; fi
		return
	fi
	has '--auth-config=/etc/meshi/auth/auth.yaml' "$work/args" || fail "$what: want --auth-config"
	# On the Deployment and on the ConfigMap.
	[[ $(grep -cxF -- "    auth.meshi.zhurko.de/sign-in: $sign_in" "$file") == 2 ]] || fail "$what: want the mark $sign_in on the Deployment and the ConfigMap"
	has "    publicURL: \"$address\"" "$file" || fail "$what: want publicURL $address"
	grep -A1 -x '    local:' "$file" | has '      enabled: true' - || fail "$what: want local users"
	grep -A1 -x '      mfa:' "$file" | has "        required: $([[ $sign_in == two-factor ]] && echo true || echo false)" - ||
		fail "$what: want an app code for two-factor and none for password"
	if [[ $tokens == tokens ]]; then
		has '--tokens-dir=/etc/meshi/tokens' "$work/args" || fail "$what: want the shared tokens"
	else
		has '--tokens-dir=' "$work/args" || fail "$what: want no shared tokens"
		if grep -q 'mountPath: /etc/meshi/tokens' "$file"; then fail "$what: want no tokens volume"; fi
		[[ $(count Secret "$file") == 0 ]] || fail "$what: want no tokens Secret"
	fi
}
# signs_in WHAT SIGN_IN ADDRESS TOKENS ARGS...: sign_in of what ARGS render.
signs_in() {
	local what=$1 sign_in=$2 address=$3 tokens=$4
	shift 4
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "$@" >"$work/out.yaml" 2>"$work/err" ||
		fail "$what: $(cat "$work/err")"
	sign_in "$what" "$work/out.yaml" "$sign_in" "$address" "$tokens"
}
two_factor=(--set api.auth.signIn=two-factor)
tls=(--set ingress.enabled=true --set 'ingress.tls[0].secretName=tls')
local_address=http://localhost:8080
sign_in two-factor "$work/two-factor.yaml" two-factor "$local_address"
has "$want_hosts" <(args "$work/two-factor.yaml") || fail "two-factor: want --allowed-hosts as without people"
has '        username: "admin"' "$work/two-factor.yaml" || fail "two-factor: want the first administrator admin"
sign_in password "$work/password.yaml" password https://meshi.example.com tokens
[[ $(count Secret "$work/password.yaml") == 1 ]] || fail "password: want the tokens Secret for api.auth.tokens.enabled"
has '        username: "alice"' "$work/password.yaml" || fail "password: want the first administrator of the values"
has '        minLength: 15' "$work/password.yaml" || fail "password: want passwords of 15 characters, the only factor"
signs_in "password, longer" password "$local_address" "" --set api.auth.signIn=password --set api.auth.local.password.minLength=20
has '        minLength: 20' "$work/out.yaml" || fail "password: want the length of the values"
# The address: the Ingress' first host with TLS, by its name or a wildcard;
# else the port-forward; and what the values say, before both.
signs_in "an Ingress with TLS" two-factor https://meshi.example.com "" "${two_factor[@]}" "${tls[@]}" --set 'ingress.tls[0].hosts[0]=Meshi.example.com'
signs_in "an Ingress with a wildcard certificate" two-factor https://meshi.example.com "" "${two_factor[@]}" "${tls[@]}" --set 'ingress.tls[0].hosts={a.example.org,*.example.com}'
signs_in "a certificate of the parent domain" two-factor "$local_address" "" "${two_factor[@]}" "${tls[@]}" --set 'ingress.tls[0].hosts[0]=example.com'
signs_in "TLS for no host" two-factor "$local_address" "" "${two_factor[@]}" "${tls[@]}"
signs_in "an Ingress without TLS" two-factor "$local_address" "" "${two_factor[@]}" --set ingress.enabled=true
signs_in "a wildcard host" two-factor "$local_address" "" "${two_factor[@]}" "${tls[@]}" --set 'ingress.hosts[0].host=*.example.com' --set 'ingress.tls[0].hosts[0]=*.example.com'
signs_in "no Ingress host" two-factor "$local_address" "" "${two_factor[@]}" --set ingress.enabled=true --set-json 'ingress.hosts=[]'
signs_in "an address of one's own" two-factor https://meshi.internal.example.com "" "${two_factor[@]}" "${tls[@]}" --set 'ingress.tls[0].hosts[0]=meshi.example.com' \
	--set api.auth.publicURL=https://meshi.internal.example.com
# Tokens for scripts: when asked for, and those of a Secret of one's own.
signs_in "tokens for scripts" two-factor "$local_address" tokens "${two_factor[@]}" --set api.auth.tokens.enabled=true
[[ $(count Secret "$work/out.yaml") == 1 ]] || fail "tokens for scripts: want the tokens Secret"
signs_in "tokens of one's own" two-factor "$local_address" tokens "${two_factor[@]}" --set api.auth.existingSecret=mine
volume api-tokens "$work/out.yaml" | has '            secretName: mine' - || fail "tokens of one's own: want the Secret mine"
[[ $(count Secret "$work/out.yaml") == 0 ]] || fail "tokens of one's own: want no Secret of the chart"
signs_in "a Secret of one's own, tokens off" two-factor "$local_address" "" "${two_factor[@]}" --set api.auth.existingSecret=mine --set api.auth.tokens.enabled=false
# Empty is the shared tokens where nobody asks the cluster, on an install and
# on an upgrade, also when Helm is told the cluster's APIs (Argo CD).
for args in "" --is-upgrade "--api-versions auth.meshi.zhurko.de/v1alpha1/MeshiUser --api-versions rbac.authorization.k8s.io/v1/ClusterRole"; do
	# shellcheck disable=SC2086 # the words of $args
	signs_in "nothing said ($args)" tokens-only "" "" $args
	if grep -q 'auth.meshi.zhurko.de/sign-in:' "$work/out.yaml"; then fail "nothing said ($args): want no mark: the chart did not choose"; fi
done
signs_in "token" tokens-only "" "" --set api.auth.signIn=token
[[ $(grep -cxF -- '    auth.meshi.zhurko.de/sign-in: token' "$work/out.yaml") == 1 ]] || fail "token: want the mark on the Deployment"
# helm upgrade --reuse-values after a release without the values.
signs_in "the values of a release before api.auth.signIn" tokens-only "" "" --set api.auth.signIn=null --set api.auth.tokens.enabled=true
# An identity provider alone (docs/authentication.md, "A provider alone").
"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" -f "$CHART/ci/auth-oidc-values.yaml" --set api.auth.signIn=token \
	--set api.auth.local.enabled=false --set api.auth.local.bootstrap.username= --set api.auth.tokens.enabled=false >"$work/out.yaml"
has '--tokens-dir=' <(args "$work/out.yaml") || fail "a provider alone: want no shared tokens"
grep -A1 -x '    local:' "$work/out.yaml" | has '      enabled: false' - || fail "a provider alone: want no local users"
# An "enabled:" with nothing after it has always turned the tokens off.
own_way=(--set api.auth.publicURL=https://meshi.example.com --set api.auth.local.enabled=true --set api.auth.local.bootstrap.username=admin)
for off in null false; do
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" "${own_way[@]}" --set "api.auth.tokens.enabled=$off" >"$work/out.yaml"
	has '--tokens-dir=' <(args "$work/out.yaml") || fail "api.auth.tokens.enabled $off: want no shared tokens"
	signs_in "two-factor, api.auth.tokens.enabled $off" two-factor "$local_address" "" "${two_factor[@]}" --set "api.auth.tokens.enabled=$off"
done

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
# That file may turn terminals on.
node_address existingConfigMap "$work/existing.yaml"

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
for crd in 'MeshiHostDisks (mdisks)' 'MeshiOSProfile (mosp)' 'MeshiMachine (mmachine)'; do
	grep -qF "$crd" "$work/notes" || fail "NOTES default: want $crd among the CRDs"
done
if grep -q 'Clusters (Cluster API)' "$work/notes"; then fail "NOTES default: want nothing of clusters, which nobody listed"; fi
notes clusters -f "$CHART/ci/clusters-values.yaml"
has 'team-a-clusters, team-b-clusters, once the kinds of Cluster API are there. Whoever may' "$work/notes" || fail "NOTES clusters: want the listed namespaces"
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
if grep -q 'terminals on hosts' "$work/notes"; then fail "NOTES auth-oidc: want nothing of terminals, which are off"; fi
notes "auth-oidc with terminals" -f "$CHART/ci/auth-oidc-values.yaml" --set api.auth.terminal.enabled=true
tr -s ' \n' ' ' <"$work/notes" >"$work/flat"
grep -qF 'NOTE: terminals on hosts are on (api.auth.terminal.enabled)' "$work/flat" || fail "NOTES auth-oidc with terminals: want what they change"
grep -qF 'So it is with the people of google, github, keycloak, ldap:' "$work/flat" || fail "NOTES auth-oidc with terminals: want the providers that meshi cannot ask again"
notes auth-local -f "$CHART/ci/auth-local-values.yaml"
grep -q "get secret meshi-auth-bootstrap -o jsonpath='{.data.password}'" "$work/notes" || fail "NOTES auth-local: want the bootstrap command"
has '     On a fresh installation meshi makes the first administrator admin.' "$work/notes" || fail "NOTES auth-local: want that only a fresh installation makes the first administrator"
grep -q 'port-forward svc/meshi 8080:80$' "$work/notes" || fail "NOTES auth-local: want the port-forward to publicURL's port"
grep -q '^  api.auth.local.password.composition=none, floor letters-and-digits' "$work/notes" || fail "NOTES auth-local: want the settings below their floor"
has '  api.auth.terminal.idleTimeout=30m, floor 15m (PCI DSS 8.2.8)' "$work/notes" || fail "NOTES auth-local: want the terminals' idleTimeout below its floor"
if grep -q 'So it is with the people of' "$work/notes"; then fail "NOTES auth-local: want no provider named, as there is none"; fi
if grep -q 'meshi-api-tokens' "$work/notes"; then fail "NOTES auth-local: want no token command (tokens are off)"; fi
notes full -f "$CHART/ci/full-values.yaml"
grep -q '^WARNING: the Ingress is on and api.trustedProxies is empty' "$work/notes" || fail "NOTES full: want the trustedProxies warning"
has '  kubectl get macct,mhost -A' "$work/notes" || fail "NOTES full: want kubectl get -A"
notes "an account in another namespace" --set 'accounts[0].name=a,accounts[0].type=hetzner-cloud,accounts[0].existingSecret=s,accounts[0].namespace=infra'
has '  kubectl get macct,mhost -A' "$work/notes" || fail "NOTES with an account in infra: want kubectl get -A"
notes "a wildcard Ingress host" --set ingress.enabled=true --set 'ingress.hosts[0].host=*.example.com'
grep -q '^NOTE: the Ingress host \*.example.com is a wildcard' "$work/notes" || fail "NOTES: want the wildcard Ingress host note"

# says WHAT TEXT...: NOTES say each TEXT, wherever their lines break.
says() {
	local what=$1 text
	shift
	tr -s ' \n' ' ' <"$work/notes" >"$work/flat"
	for text in "$@"; do
		grep -qF -- "$text" "$work/flat" || fail "NOTES of $what: want \"$text\""
	done
}
# no_secret WHAT: NOTES hold no value of the Secrets rendered with them.
no_secret() {
	local value
	while read -r value; do
		value=$(base64 -d <<<"$value")
		if [[ -n $value ]] && grep -qF -- "$value" "$work/notes"; then fail "NOTES of $1: want no token"; fi
	done < <(awk '/^kind: Secret$/ { s = 1 } /^---/ { s = 0 } s && /^  (admin|viewer): / { gsub(/"/, "", $2); print $2 }' "$work/install")
}
password_command="kubectl -n $NAMESPACE get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo"
token_command="kubectl -n $NAMESPACE get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo"
port_forward="kubectl -n $NAMESPACE port-forward svc/meshi 8080:80"
notes two-factor "${two_factor[@]}"
says two-factor "makes the first administrator admin." "$password_command" "Open $local_address/ through a port-forward" "$port_forward" \
	"No shared token is accepted. api.auth.tokens.enabled: true makes one for scripts."
if grep -q 'meshi-api-tokens\|no second factor\|No second factor' "$work/notes"; then fail "NOTES of two-factor: want nothing of a token, and a second factor"; fi
notes password -f "$CHART/ci/password-values.yaml"
says password "no second factor" "makes the first administrator alice." "$password_command" "Open https://meshi.example.com/" "$token_command" \
	"It has no name and no second factor. api.auth.tokens.enabled: false turns the shared tokens off."
no_secret password
notes "two-factor with an Ingress without TLS" "${two_factor[@]}" --set ingress.enabled=true
says "two-factor with an Ingress without TLS" "Open $local_address/ through a port-forward" "People sign in at this address only." "The Ingress has no TLS for meshi.example.com"
# meshi makes no first administrator beside a binding that gives user-admin.
admins='api.auth.roleBindings=[{"name":"admins","role":"user-admin","namespaces":["*"],"subjects":[{"kind":"User","name":"alice"}]}]'
notes "two-factor with a binding of the values" "${two_factor[@]}" --set-json "$admins"
says "two-factor with a binding of the values" "meshi makes no first administrator: the role binding admins of the values says who manages the users." \
	"take the binding out until the first administrator has made them"
if grep -q 'meshi-auth-bootstrap' "$work/notes"; then fail "NOTES of two-factor with a binding of the values: want no one-time password, which never comes"; fi
notes "two-factor with a binding that manages nobody" "${two_factor[@]}" --set-json "${admins/user-admin/viewer}"
says "two-factor with a binding that manages nobody" "makes the first administrator admin." "$password_command"
notes "two-factor with flags of one's own" "${two_factor[@]}" --set 'extraArgs={--tokens-dir=/run/tokens}' --set api.auth.existingSecret=mine
says "two-factor with flags of one's own" "what is said here of the address and of shared tokens may not hold"
notes "two-factor with a directory of tokens of one's own" "${two_factor[@]}" --set 'extraArgs={--tokens-dir=/run/tokens}'
says "two-factor with a directory of tokens of one's own" "what is said here of the address and of shared tokens may not hold"
if grep -q 'No shared token is accepted' "$work/notes"; then fail "NOTES of two-factor with a directory of tokens of one's own: want nothing that extraArgs may change"; fi
# keeps WHAT WHY ARGS...: a release with ARGS keeps to the shared tokens, and
# NOTES say that it has no second factor, WHY, and what to set.
keeps() {
	local what=$1 why=$2
	shift 2
	signs_in "$what" tokens-only "" "" "$@"
	notes "$what" "$@"
	says "$what" "No second factor: whoever has the token is admin" "$why" "sign in with a password and a code from an authenticator app when you set: api.auth.signIn: two-factor"
	no_secret "$what"
}
without_cluster="Helm did not look into the cluster"
keeps "a render without the cluster" "$without_cluster"
says "a render without the cluster" "$token_command" "$port_forward"
keeps "the token by its name" "api.auth.signIn is token." --set api.auth.signIn=token
keeps "an Ingress without TLS" "name the host in ingress.tls, or set api.auth.publicURL to the https:// address" --set ingress.enabled=true
keeps "a wildcard host with TLS" "The Ingress' first host is *.example.com, which is no address to sign in at" "${tls[@]}" --set 'ingress.hosts[0].host=*.example.com' --set 'ingress.tls[0].hosts[0]=*.example.com'
keeps "names of one's own" "api.allowedHosts says that people open meshi at an address that the chart does not know: set api.auth.publicURL to it" --set 'api.allowedHosts={meshi.example.com}'
keeps "a load balancer" "The Service is of the type LoadBalancer, where the network reaches meshi over plain http" --set service.type=LoadBalancer
keeps "accounts in the release's namespace" "Accounts go to the namespace $NAMESPACE, which would hold the users and their Secrets too" --set "defaultNamespace=$NAMESPACE"
keeps "tokens of one's own" "api.auth.existingSecret names tokens of yours. They go on working for scripts." --set api.auth.existingSecret=mine
keeps "flags of one's own" "extraArgs say how people sign in, or at which names" --set 'extraArgs={--allowed-hosts=meshi.example.com}'
keeps "no rights from the chart" "rbac.create is false: give meshi's ServiceAccount the rights of sign-in yourself" --set rbac.create=false
keeps "nothing cluster-wide" "Sign-in brings ClusterRoles for people" --set 'watchNamespaces={infra}' --set crds.install=false
keeps "a cluster without the CRDs" "the cluster does not know MeshiUser: apply the CRDs of this version first" --set crds.install=false
keeps "an Ingress with TLS, without the cluster" "$without_cluster" "${tls[@]}" --set 'ingress.tls[0].hosts[0]=meshi.example.com'
# Whoever set an address or providers says it themselves.
notes "an address of one's own" --set api.auth.publicURL=https://meshi.example.com
grep -q 'Sign in at https://meshi.example.com/ with:' "$work/notes" || fail "NOTES of an address of one's own: want it"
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
refuse "clusters.namespaces: infra is a namespace of the inventory" --set 'watchNamespaces={infra}' --set 'clusters.namespaces={clusters,infra}'
refuse "clusters.namespaces: default is a namespace of the inventory" --set 'clusters.namespaces={default}'
refuse "/clusters/namespaces/0" --set 'clusters.namespaces={Clusters}'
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
refuse "api.auth.existingConfigMap my-auth comes with api.auth.terminal.enabled" --set api.auth.existingConfigMap=my-auth \
	--set api.auth.terminal.enabled=true
refuse "api.auth.terminal.enabled needs people who sign in" --set api.auth.terminal.enabled=true
refuse "api.auth.terminal.enabled needs people who sign in" --set api.auth.terminal.enabled=true --set api.auth.mode=none \
	--set api.auth.allowUnrestrictedNone=true
refuse "/api/auth/terminal/enabled" "${url[@]}" --set api.auth.terminal.enabled=maybe
refuse "/api/auth/terminal/maxDuration" "${url[@]}" --set api.auth.terminal.maxDuration=60
refuse "/api/auth/terminal/idleTimeout" "${url[@]}" --set api.auth.terminal.idleTimeout=off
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
# api.auth.signIn: what contradicts it, and nothing that would need the
# cluster to know.
refuse "/api/auth/signIn" --set api.auth.signIn=sso
refuse "api.auth.mode none comes with api.auth.signIn two-factor" "${two_factor[@]}" --set api.auth.mode=none --set api.auth.allowUnrestrictedNone=true
refuse "api.auth.existingConfigMap my-auth comes with api.auth.signIn password" --set api.auth.signIn=password --set api.auth.existingConfigMap=my-auth
refuse "api.auth.signIn two-factor comes with api.auth.local.mfa.required false: set signIn password" "${two_factor[@]}" --set api.auth.local.mfa.required=false
refuse 'api.auth.publicURL "http://meshi.example.com" is not https://' "${two_factor[@]}" --set api.auth.publicURL=http://meshi.example.com
refuse "people sign in to meshi itself (api.auth.signIn) while accounts added without a namespace go to the release's namespace \"$NAMESPACE\"" "${two_factor[@]}" --set "defaultNamespace=$NAMESPACE"
refuse "accounts: robot is in the release's namespace \"$NAMESPACE\" while people sign in to meshi itself (api.auth.signIn)" "${two_factor[@]}" \
	--set "accounts[0].name=robot,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s,accounts[0].namespace=$NAMESPACE"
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
render "the values of a release before terminals" "${two_factor[@]}" --set api.auth.terminal=null
if grep -q '^    terminal:\|NODE_IP' "$work/out.yaml"; then fail "the values of a release before terminals: want nothing of them"; fi
# An idleTimeout of the values is said once: empty is the session's.
render "terminals as they come" "${two_factor[@]}" --set api.auth.terminal.enabled=true
if grep -A3 -x '    terminal:' "$work/out.yaml" | grep -q 'idleTimeout'; then fail "terminals as they come: want no idleTimeout, which is the session's"; fi
# What helm upgrade --reuse-values renders after a release without ump.
render "values of a release before OS profiles" --set ump=null
if grep -q -- '--ump-storage\|--ump-rescue-version' <(args "$work/out.yaml"); then fail "ump=null: want no --ump-storage, no --ump-rescue-version"; fi

echo "chart-check: ok"
