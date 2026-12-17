#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Installs the Helm chart into a kind cluster with a locally built image
# and checks the release as an operator would: the rollout, `helm test`,
# the API with the admin token (and without one), an OS profile of one's
# own, an upgrade that keeps the tokens and creates accounts from values,
# and an uninstall that keeps the CRDs.
#
#   make kind-test                            # builds the image first
#   IMG=meshi:dev hack/kind-test.sh           # an image already built
#
# KIND_CLUSTER (meshi-test) is created unless it exists, from
# KIND_NODE_IMAGE (Kubernetes 1.34; 1.35 and later need cgroup v2 hosts),
# and deleted at the end unless KEEP_CLUSTER=1. HELM, KIND and KUBECTL override the tools;
# without kubectl the control plane's own is used. The test images (curl)
# are pulled by the host's Docker and loaded into kind, so the cluster's
# nodes need no registry access. Accounts are paused: no ISP API is called;
# the storage of the published OS profiles is an address where nothing
# answers.

set -euo pipefail

cd "$(dirname "$0")/.."

HELM=${HELM:-helm}
KIND=${KIND:-kind}
CLUSTER=${KIND_CLUSTER:-meshi-test}
KIND_NODE_IMAGE=${KIND_NODE_IMAGE:-kindest/node:v1.34.0}
IMG=${IMG:?IMG names the image to test, e.g. IMG=meshi:dev (make docker-build-dev IMG=meshi:dev builds it)}
NS=meshi-system
RELEASE=meshi
CHART=charts/meshi
CURL_IMAGE=docker.io/curlimages/curl:8.17.0

if [[ -z ${KUBECTL:-} ]]; then
	if command -v kubectl >/dev/null; then
		KUBECTL=kubectl
	else
		KUBECTL="docker exec -i $CLUSTER-control-plane kubectl"
	fi
fi

step() { echo "--- $*"; }
fail() {
	echo "kind-test: $*" >&2
	exit 1
}
# command: with KUBECTL=kubectl, the function must not call itself.
kubectl() { command $KUBECTL "$@"; }

created=
cleanup() {
	local status=$?
	if ((status != 0)); then
		echo "kind-test: failed; the state of $NS:" >&2
		kubectl -n "$NS" get all,secrets,events 2>&1 | tail -40 >&2 || true
		kubectl -n "$NS" logs "deploy/$RELEASE" --tail=50 2>&1 >&2 || true
	fi
	if [[ -n $created && ${KEEP_CLUSTER:-} != 1 ]]; then
		"$KIND" delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
	fi
	exit "$status"
}
trap cleanup EXIT

step "kind cluster $CLUSTER"
if ! "$KIND" get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	created=1
	"$KIND" create cluster --name "$CLUSTER" --image "$KIND_NODE_IMAGE" --wait 180s
fi
"$KIND" export kubeconfig --name "$CLUSTER"

step "images into the cluster: $IMG, $CURL_IMAGE"
docker image inspect "$CURL_IMAGE" >/dev/null 2>&1 || docker pull "$CURL_IMAGE"
# kind imports every platform of an image index, but Docker's containerd
# image store saves only the platforms it pulled: save the node's platform
# alone (older Docker cannot, and its saves hold one platform anyway).
platform=linux/$(docker version --format '{{.Server.Arch}}')
archive=$(mktemp)
for image in "$IMG" "$CURL_IMAGE"; do
	docker save --platform "$platform" -o "$archive" "$image" 2>/dev/null ||
		docker save -o "$archive" "$image"
	"$KIND" load image-archive --name "$CLUSTER" "$archive"
done
rm -f "$archive"

repo=${IMG%:*}
tag=${IMG##*:}
[[ $repo != "$IMG" ]] || tag=latest
install_args=(
	--namespace "$NS"
	--set "image.repository=$repo"
	--set "image.tag=$tag"
	--set image.pullPolicy=Never
	--set tests.image.pullPolicy=Never
	--set ump.storage=http://127.0.0.1:9
	--wait --timeout 5m
)

# curl_pod ARGS...: what curl with ARGS prints, run in a pod inside the
# cluster. The pod runs to its end and its log is read once: kubectl run -i
# falls back to the log when it cannot attach, and then printed it twice.
curl_pod() {
	local name=api-check-$RANDOM phase=
	kubectl -n "$NS" run "$name" --restart=Never \
		--image="$CURL_IMAGE" --image-pull-policy=Never \
		--overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}}}' \
		--command -- curl -s --retry 5 --retry-connrefused "$@" >/dev/null ||
		fail "kubectl run $name failed"
	for _ in $(seq 120); do
		phase=$(kubectl -n "$NS" get pod "$name" -o 'jsonpath={.status.phase}')
		[[ $phase == Succeeded || $phase == Failed ]] && break
		sleep 1
	done
	[[ $phase == Succeeded || $phase == Failed ]] || fail "the pod $name did not finish in 2 minutes (phase ${phase:-unknown})"
	kubectl -n "$NS" logs "$name" || fail "kubectl logs $name failed"
	kubectl -n "$NS" delete pod "$name" --wait=false >/dev/null || true
}

# api ARGS...: an HTTP request from inside the cluster, its status code on
# stdout (000 when curl got no answer).
api() {
	local out
	out=$(curl_pod -o /dev/null -w '%{http_code}' "$@") || exit 1
	[[ $out =~ ^[0-9]{3}$ ]] || fail "curl $* printed '$out', not a status code"
	printf '%s' "$out"
}

token() {
	kubectl -n "$NS" get secret "$RELEASE-api-tokens" -o "jsonpath={.data.$1}" | base64 -d
}

step "helm install"
"$HELM" install "$RELEASE" "$CHART" --create-namespace "${install_args[@]}"
kubectl get crd meshiaccounts.infrastructure.cluster.x-k8s.io meshihosts.infrastructure.cluster.x-k8s.io \
	meshihostdisks.infrastructure.cluster.x-k8s.io meshiosprofiles.infrastructure.cluster.x-k8s.io >/dev/null
kubectl -n "$NS" rollout status "deploy/$RELEASE" --timeout 120s

step "helm test"
"$HELM" test "$RELEASE" --namespace "$NS" --logs

step "the API with and without the admin token"
admin=$(token admin)
[[ ${#admin} -ge 32 ]] || fail "the admin token is ${#admin} characters long"
[[ $(token viewer) != "$admin" ]] || fail "the viewer token is the admin token"
url=http://$RELEASE.$NS.svc/api/v1/info
code=$(api -H "Authorization: Bearer $admin" "$url")
[[ $code == 200 ]] || fail "GET /api/v1/info with the admin token: $code, want 200"
code=$(api "$url")
[[ $code == 401 ]] || fail "GET /api/v1/info without a token: $code, want 401"

step "OS profiles: one of one's own is checked without ump's storage, and the list names the storage's error"
kubectl -n default apply -f - <internal/controller/testdata/osprofile-inline.yaml >/dev/null
kubectl -n default wait --for=condition=Valid meshiosprofile/inline --timeout=60s >/dev/null ||
	fail "the OS profile inline is not valid: $(kubectl -n default get meshiosprofile inline -o 'jsonpath={.status.conditions}')"
# answer PATH: the body of a GET of the API with the admin token and, on a
# line of its own, the status code.
answer() { curl_pod -w '\n%{http_code}' -H "Authorization: Bearer $admin" "http://$RELEASE.$NS.svc$1"; }
out=$(answer /api/v1/osprofiles)
[[ ${out##*$'\n'} == 200 && $out == *'"name":"inline"'* && $out == *'"status":"True"'* ]] ||
	fail "GET /api/v1/osprofiles: want 200 and the valid profile inline, got $out"
out=$(answer /api/v1/osprofile-catalogue)
[[ ${out##*$'\n'} == 200 && $out == *'"storage":"http://127.0.0.1:9"'* && $out == *'"error":"'* && $out != *'"error":""'* ]] ||
	fail "GET /api/v1/osprofile-catalogue: want 200 and the storage's error, got $out"

step "helm upgrade with accounts: the tokens stay, a role turned off stays off, the accounts come"
# Turn the viewer role off by removing its key: the upgrade must not
# bring a new viewer token.
kubectl -n "$NS" patch secret "$RELEASE-api-tokens" --type json -p '[{"op":"remove","path":"/data/viewer"}]' >/dev/null
kubectl -n default create secret generic kind-test-credentials \
	--from-literal=login=kind-test --from-literal=password=not-a-real-password \
	--dry-run=client -o yaml | kubectl apply -f - >/dev/null
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" \
	--set 'accounts[0].name=kind-test,accounts[0].type=hetzner-robot,accounts[0].existingSecret=kind-test-credentials,accounts[0].paused=true'
[[ $(token admin) == "$admin" ]] || fail "helm upgrade changed the admin token"
[[ -z $(token viewer) ]] || fail "helm upgrade turned the viewer role back on"
kubectl -n default get meshiaccount kind-test >/dev/null || fail "the account from values was not created"

step "helm uninstall: the CRDs stay"
"$HELM" uninstall "$RELEASE" --namespace "$NS" --wait
kubectl get crd meshiaccounts.infrastructure.cluster.x-k8s.io >/dev/null || fail "uninstall deleted the CRDs"
kubectl -n default get meshiosprofile inline >/dev/null || fail "uninstall deleted the OS profile"
kubectl -n default delete meshiosprofile inline >/dev/null
kubectl -n default delete secret kind-test-credentials >/dev/null

echo "kind-test: ok"
