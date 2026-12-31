#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Renders the clusterctl provider components of a release from the Helm
# chart, into out/:
#
#   out/infrastructure-components.yaml  the namespace meshi-system, the CRDs,
#                                       RBAC, the Deployment and its Service
#   out/metadata.yaml                   clusterctl's metadata (release series
#                                       and their Cluster API contract)
#   out/kustomization.yaml              the components as a kustomization,
#                                       for clusterctl's local repositories
#                                       (clusterctl-settings.json)
#
#   VERSION=v0.1.0 hack/release-manifests.sh    # make release-manifests
#
# VERSION (default: the chart's version) becomes the chart's version and
# appVersion, and so the image tag. HELM, OUT, IMAGE_REPOSITORY and
# IMAGE_TAG override the helm binary, the output directory and the image
# (hack/kind-test.sh tests a local image this way). Without HELM the script
# takes bin/helm (make tool-helm), else helm on PATH.
#
# The components take one variable of clusterctl, MESHI_CLUSTER_NAMESPACES: the
# namespaces whose clusters may take servers, by default none
# (--cluster-namespaces, docs/cluster-api.md).
#
# How people sign in is not in the components, and takes no variables:
# published components carry no address of an installation, and no
# password or token, which everyone would know. Whoever installs them creates
# the ConfigMap meshi-auth (key auth.yaml: publicURL, local users, identity
# providers and role bindings), or the Secret meshi-api-tokens with shared
# tokens, or both (docs/install.md, docs/cluster-api.md). meshi mounts them
# as optional and refuses every API request until one is there. The Role
# meshi-auth gives meshi its rights in its namespace.

set -euo pipefail

cd "$(dirname "$0")/.."

if [[ -z ${HELM:-} ]]; then
	if [[ -x bin/helm ]]; then
		HELM=bin/helm
	else
		HELM=helm
	fi
fi
OUT=${OUT:-out}
CHART=charts/meshi
NAMESPACE=meshi-system
RELEASE=meshi
# Kubernetes version helm template assumes (Helm 3 assumes 1.20 unless told,
# which the chart's kubeVersion refuses).
KUBE_VERSION=${KUBE_VERSION:-1.34.0}
IMAGE_REPOSITORY=${IMAGE_REPOSITORY:-}
IMAGE_TAG=${IMAGE_TAG:-}

chart_version=$(sed -n 's/^version: *//p' "$CHART/Chart.yaml" | tr -d '"')
version=${VERSION:-$chart_version}
version=${version#v}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
	echo "release-manifests: $*" >&2
	exit 1
}

mkdir -p "$OUT"
# out/ holds build output only; keep it out of git without touching the
# repository's .gitignore.
printf '*\n' >"$OUT/.gitignore"

"$HELM" package "$CHART" --version "$version" --app-version "$version" -d "$work" >/dev/null

# The list of namespaces is a variable. clusterctl puts a value in whole only
# where it is all of a YAML value (inside an argument the quotes of an empty
# default would stay), so it goes through the environment, and the kubelet puts it
# into the flag. The chart renders the names below, and the script then writes the
# variable in their place.
VARIABLE=MESHI_CLUSTER_NAMESPACES
PLACE=value-of-meshi-cluster-namespaces
# shellcheck disable=SC2016 # for clusterctl, not for this script
AS_VALUE='${'$VARIABLE':=""}'

args=(
	--namespace "$NAMESPACE"
	--kube-version "$KUBE_VERSION"
	--skip-tests
	--set createNamespace=true
	--set api.auth.existingSecret=meshi-api-tokens
	--set api.auth.existingConfigMap=meshi-auth
	--set "clusters.namespaces={$PLACE}"
	--set "extraEnv[0].name=$VARIABLE" --set "extraEnv[0].value=$PLACE"
)
if [[ -n $IMAGE_REPOSITORY ]]; then
	args+=(--set "image.repository=$IMAGE_REPOSITORY")
fi
if [[ -n $IMAGE_TAG ]]; then
	args+=(--set "image.tag=$IMAGE_TAG")
fi

components=$OUT/infrastructure-components.yaml
{
	echo "# CAPSHI, the Cluster API infrastructure provider meshi, $version:"
	echo "# clusterctl init --infrastructure meshi. Rendered by hack/release-manifests.sh"
	echo "# from the Helm chart charts/meshi; the chart is the other way to install it."
	"$HELM" template "$RELEASE" "$work/meshi-$version.tgz" "${args[@]}" |
		sed -e "s/^\( *- --cluster-namespaces=\)$PLACE\$/\1\$($VARIABLE)/" -e "s/^\( *value: \)$PLACE\$/\1$AS_VALUE/"
} >"$components"

# clusterctl replaces ${VAR} and ${VAR:=default} with variables; the
# components take the one, so nothing else may look like one.
# shellcheck disable=SC2016 # a literal ${, not an expansion
if grep '\${' "$components" | grep -vxF "              value: $AS_VALUE"; then
	fail "$components holds \${...}, which clusterctl would take for a variable"
fi
grep -A1 -xF "            - name: $VARIABLE" "$components" | grep -qxF "              value: $AS_VALUE" ||
	fail "$components does not take the variable $VARIABLE"
[[ $(grep -c "$VARIABLE" "$components") == 3 ]] || fail "$components: want $VARIABLE in its flag, and in its environment"
grep -qxF -- "            - --cluster-namespaces=\$($VARIABLE)" "$components" || fail "$components lacks --cluster-namespaces=\$($VARIABLE)"
if grep -q "$PLACE" "$components"; then fail "$components still has $PLACE"; fi
# The list may be given, so the ClusterRole has the rights for clusters.
grep -qxF '    resources: ["meshiclusters", "meshimachines", "meshimachinetemplates"]' "$components" || fail "$components lacks the rights for clusters"
# clusterctl installs a provider into one namespace.
if grep -E '^  namespace: ' "$components" | grep -v "^  namespace: $NAMESPACE\$"; then
	fail "$components has objects outside the namespace $NAMESPACE"
fi
grep -q '^kind: Namespace$' "$components" || fail "$components has no Namespace"
[[ $(grep -c '^kind: CustomResourceDefinition$' "$components") == 10 ]] || fail "$components: want ten CRDs"
if grep -q '^kind: Secret$' "$components"; then
	fail "$components holds a Secret; published components must not carry tokens"
fi
# Sign-in: the ConfigMap meshi-auth, mounted as optional (people create it,
# also after meshi started), and nothing rendered from values.
awk '$0 == "        - name: auth-config" { v = 1; print; next } v && /^        - / { exit } v' "$components" >"$work/volume"
grep -qxF '            name: meshi-auth' "$work/volume" || fail "$components does not mount the ConfigMap meshi-auth"
grep -qxF '            optional: true' "$work/volume" || fail "$components mounts the ConfigMap meshi-auth, but not as optional"
if grep -q '^kind: ConfigMap$' "$components"; then
	fail "$components holds a ConfigMap; meshi-auth is the installer's"
fi
if grep -q 'auth.meshi.zhurko.de/sign-in' "$components"; then
	fail "$components says how people sign in (api.auth.signIn), which is the installer's to say"
fi
grep -qxF -- '            - --auth-config=/etc/meshi/auth/auth.yaml' "$components" || fail "$components lacks --auth-config"
# shellcheck disable=SC2016 # $(POD_NAMESPACE) is for the kubelet
grep -qxF -- '            - --system-namespace=$(POD_NAMESPACE)' "$components" || fail "$components lacks --system-namespace=\$(POD_NAMESPACE)"
# shellcheck disable=SC2016
grep -q -- '^            - --allowed-hosts=meshi,meshi\.$(POD_NAMESPACE),' "$components" ||
	fail "$components lacks --allowed-hosts with the Service's names in \$(POD_NAMESPACE)"
grep -qxF '  name: meshi-auth' "$components" || fail "$components lacks the Role meshi-auth"

cp metadata.yaml "$OUT/metadata.yaml"
cat >"$OUT/kustomization.yaml" <<'EOF'
# Generated by hack/release-manifests.sh: the components as a kustomization,
# for clusterctl's local repositories (clusterctl-settings.json).
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - infrastructure-components.yaml
EOF

echo "release-manifests: $components ($version), $OUT/metadata.yaml"
