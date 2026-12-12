#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Checks the Helm chart: its CRDs are those of config/crd/bases, it lints,
# what it renders with each value set in charts/meshi/ci is valid for
# Kubernetes (kubeconform, the custom resources against the CRDs' own
# schemas), and values it must refuse are refused.
#
#   hack/chart-check.sh            # make chart-check
#
# HELM, KUBECONFORM and K8S_VERSION override the tools and the Kubernetes
# version validated against. kubeconform reads the built-in kinds' schemas
# from raw.githubusercontent.com.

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
	"$KUBECONFORM" -strict -ignore-missing-schemas -summary \
		-kubernetes-version "$K8S_VERSION" \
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
	"$HELM" lint --strict "$CHART" -f "$values"
	"$HELM" template "$RELEASE" "$CHART" -n "$NAMESPACE" "${KUBE_VERSION[@]}" -f "$values" "${API_VERSIONS[@]}" >"$work/$name.yaml"
	kubeconform "$work/$name.yaml"
done

# count KIND FILE: the number of objects of a kind in a rendered file.
count() {
	grep -c "^kind: $1\$" "$2" || true
}

step "what each value set must render"
[[ $(count ClusterRole "$work/default.yaml") == 1 ]] || fail "default: want one ClusterRole"
[[ $(count Secret "$work/default.yaml") == 1 ]] || fail "default: want the tokens Secret"
[[ $(count CustomResourceDefinition "$work/default.yaml") == 5 ]] || fail "default: want five CRDs"
grep -q 'helm.sh/resource-policy: keep' "$work/default.yaml" || fail "default: the CRDs must be kept on uninstall"
[[ $(count Secret "$work/auth-none.yaml") == 0 ]] || fail "auth-none: want no tokens Secret"
grep -q -- '--auth-mode=none' "$work/auth-none.yaml" || fail "auth-none: want --auth-mode=none"
if grep -q -- '--tokens-dir' "$work/auth-none.yaml"; then fail "auth-none: want no --tokens-dir"; fi
[[ $(count ClusterRole "$work/watch-namespaces.yaml") == 0 ]] || fail "watch-namespaces: want no ClusterRole"
[[ $(count Role "$work/watch-namespaces.yaml") == 3 ]] || fail "watch-namespaces: want a Role in each of 2 namespaces and the leader election's"
[[ $(count Secret "$work/watch-namespaces.yaml") == 0 ]] || fail "watch-namespaces: want no tokens Secret with existingSecret"
grep -q -- '--watch-namespaces=infra,team-a' "$work/watch-namespaces.yaml" || fail "watch-namespaces: want --watch-namespaces=infra,team-a"
for kind in Ingress ServiceMonitor PodDisruptionBudget NetworkPolicy; do
	[[ $(count "$kind" "$work/full.yaml") == 1 ]] || fail "full: want one $kind"
done
[[ $(count MeshiAccount "$work/full.yaml") == 2 ]] || fail "full: want two MeshiAccounts"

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
refuse "/accounts/0/name" --set 'accounts[0].name=a-very-long-account-name-that-is-too-long-for-hosts,accounts[0].type=hetzner-robot,accounts[0].existingSecret=s'
refuse "replicas" --set replicas=2
refuse "/defaultSyncInterval" --set defaultSyncInterval=often
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none --set networkPolicy.enabled=true
refuse "api.auth.mode none makes every request to meshi's API port an admin's" --set api.auth.mode=none \
	--set 'networkPolicy.apiFrom[0].podSelector.matchLabels.app=oauth2-proxy'
refuse "serviceAccount.create is false and serviceAccount.name is empty" --set serviceAccount.create=false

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

echo "chart-check: ok"
