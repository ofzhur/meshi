#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Installs the Helm chart into a kind cluster with a locally built image
# and checks the release as an operator would: the rollout, the first
# sign-in with the one-time password and an app code through a port-forward,
# `helm test`, an upgrade that keeps all of it, shared tokens for scripts and
# the API with them (and without one), an OS profile of one's own, an upgrade
# that keeps the tokens and creates accounts from values, an uninstall that
# keeps the CRDs and the people, and another install, over people and over a
# role binding without them. Then an upgrade from the
# chart of the release BEFORE, whose shared tokens stay, and its way to people.
#
#   make kind-test                            # builds the image first
#   IMG=meshi:dev hack/kind-test.sh           # an image already built
#
# KIND_CLUSTER (meshi-test) is created unless it exists, from
# KIND_NODE_IMAGE (Kubernetes 1.34; 1.35 and later need cgroup v2 hosts),
# and deleted at the end unless KEEP_CLUSTER=1. HELM, KIND and KUBECTL override the tools;
# without kubectl the control plane's own is used. The test images (curl)
# are pulled by the host's Docker and loaded into kind, so the cluster's
# nodes need no registry access; the chart of the release BEFORE and its image
# come from its registry. Accounts are paused: no ISP API is called; the
# storage of the published OS profiles is an address where nothing answers.
# python3 makes the codes of the authenticator app.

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
# The last release before api.auth.signIn.
BEFORE=0.1.0-rc.5
BEFORE_CHART=oci://ghcr.io/ofzhur/charts/meshi
BEFORE_IMAGE=ghcr.io/ofzhur/meshi:$BEFORE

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

# beside_kubectl COMMAND...: a command on the machine kubectl runs on, where
# its port-forwards listen.
beside_kubectl() {
	if [[ $KUBECTL == "docker exec -i $CLUSTER-control-plane kubectl" ]]; then
		docker exec -i "$CLUSTER-control-plane" "$@"
	else
		command "$@"
	fi
}

work=$(mktemp -d)
created=
forward=
cleanup() {
	local status=$?
	[[ -z $forward ]] || kill "$forward" 2>/dev/null || true
	rm -rf "$work"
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

step "images into the cluster: $IMG, $CURL_IMAGE, $BEFORE_IMAGE"
for image in "$CURL_IMAGE" "$BEFORE_IMAGE"; do
	docker image inspect "$image" >/dev/null 2>&1 || docker pull "$image"
done
# kind imports every platform of an image index, but Docker's containerd
# image store saves only the platforms it pulled: save the node's platform
# alone (older Docker cannot, and its saves hold one platform anyway).
platform=linux/$(docker version --format '{{.Server.Arch}}')
archive=$(mktemp)
for image in "$IMG" "$CURL_IMAGE" "$BEFORE_IMAGE"; do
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
# Right after an upgrade a connection may go to the old pod, which is gone:
# curl gives it up after 10 seconds and tries again.
curl_pod() {
	local name=api-check-$RANDOM phase=
	kubectl -n "$NS" run "$name" --restart=Never \
		--image="$CURL_IMAGE" --image-pull-policy=Never \
		--overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}}}' \
		--command -- curl -s -m 10 --retry 5 --retry-connrefused "$@" >/dev/null ||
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

# forward_port: a port-forward to the Service on a free port, as NOTES say it
# (there on port 8080), into $port. It ends with the pod it goes to, so each
# release's pods get their own.
forward_port() {
	[[ -z $forward ]] || kill "$forward" 2>/dev/null || true
	# kubectl may take the old pod while it ends.
	for _ in $(seq 60); do
		[[ $(kubectl -n "$NS" get pods -l "app.kubernetes.io/instance=$RELEASE,app.kubernetes.io/component=manager" -o name | wc -l) -gt 1 ]] || break
		sleep 1
	done
	: >"$work/forward"
	# shellcheck disable=SC2086 # the words of KUBECTL
	(exec $KUBECTL -n "$NS" port-forward "svc/$RELEASE" :80) >"$work/forward" 2>&1 &
	forward=$!
	port=
	for _ in $(seq 60); do
		port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$work/forward")
		[[ -z $port ]] || return 0
		sleep 0.5
	done
	fail "kubectl port-forward: $(cat "$work/forward")"
}

# browser METHOD PATH [BODY]: a request of the browser that is open at
# http://localhost:8080, with its cookies and the value its page keeps
# ($page): the answer's body into $body and its status code into $code.
cookies=/tmp/kind-test-cookies
page=
browser() {
	local method=$1 path=$2 args=() out
	[[ $# -lt 3 ]] || args+=(-H 'Content-Type: application/json' --data-binary "$3")
	[[ -z $page ]] || args+=(-H "X-Meshi-Page: $page")
	out=$(beside_kubectl curl -sS -m 30 -X "$method" --connect-to "localhost:8080:127.0.0.1:$port" -b "$cookies" -c "$cookies" \
		-H 'X-Meshi-CSRF: 1' "${args[@]}" -w '\n%{http_code} %header{x-meshi-page}' "http://localhost:8080$path") ||
		fail "$method $path through the port-forward: no answer"
	read -r code out_page <<<"${out##*$'\n'}"
	[[ -z $out_page ]] || page=$out_page
	body=${out%$'\n'*}
}
# field NAME: a text of the JSON in $body.
field() { python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get(sys.argv[2], ""))' "$body" "$1"; }
# app_code SECRET: what an authenticator app shows for it (RFC 6238).
app_code() {
	python3 - "$1" <<'PY'
import base64, hashlib, hmac, struct, sys, time
secret = sys.argv[1]
key = base64.b32decode(secret + "=" * (-len(secret) % 8))
mac = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
at = mac[-1] & 15
print("%06d" % ((struct.unpack(">I", mac[at:at + 4])[0] & 0x7FFFFFFF) % 10**6))
PY
}
# send_code: the code step of a sign-in. meshi takes each code once, so it
# waits for the app's next one.
send_code() {
	sleep $((31 - $(date +%s) % 30))
	browser POST /api/v1/auth/login/mfa "{\"code\":\"$(app_code "$app")\"}"
}
# sign_in USER PASSWORD: a sign-in in a new browser, step by step as meshi
# asks: a password of one's own ($own_password) and an authenticator app
# (its secret into $app) at the first one, a code of the app later. It ends
# signed in; $steps are what meshi asked.
own_password=
app=
sign_in() {
	local next
	beside_kubectl rm -f "$cookies"
	page=
	steps=
	browser POST /api/v1/auth/login/password "{\"username\":\"$1\",\"password\":\"$2\"}"
	while :; do
		[[ $code == 200 ]] || fail "the sign-in of $1 (after:$steps): $code $body"
		next=$(field next)
		steps+=" $next"
		case $next in
		password-change)
			own_password=Kind-test-$RANDOM-$RANDOM-$RANDOM
			browser POST /api/v1/auth/login/password-change "{\"newPassword\":\"$own_password\"}"
			;;
		mfa-enrollment)
			browser POST /api/v1/auth/login/mfa-enrollment
			app=$(field secret)
			[[ $code == 200 && -n $app ]] || fail "the authenticator app of $1: $code"
			browser POST /api/v1/auth/login/mfa-enrollment/confirm "{\"code\":\"$(app_code "$app")\"}"
			;;
		mfa) send_code ;;
		done) return 0 ;;
		*) fail "the sign-in of $1 asks for $next" ;;
		esac
	done
}
# signed_in USER: this browser has a session of USER, who is an administrator.
signed_in() {
	browser GET /api/v1/session
	[[ $code == 200 && $body == *"\"user\":\"$1\""* && $body == *'"mfa":true'* && $body == *'"role":"user-admin"'* ]] ||
		fail "the session of $1: $code $body"
}
# one_time_password: that of the first administrator, whom meshi makes in the
# seconds after its start.
one_time_password() {
	kubectl -n "$NS" wait --for=create secret/meshi-auth-bootstrap --timeout=60s >/dev/null ||
		fail "no Secret meshi-auth-bootstrap with the one-time password"
	kubectl -n "$NS" get secret meshi-auth-bootstrap -o 'jsonpath={.data.password}' | base64 -d
}
# sign_in_is WANT: how people sign in to the release (api.auth.signIn), or
# empty for one from before it; empty as well without the ConfigMap.
sign_in_is() {
	local got
	got=$(kubectl -n "$NS" get deploy "$RELEASE" -o 'jsonpath={.metadata.annotations.auth\.meshi\.zhurko\.de/sign-in}')
	[[ $got == "$1" ]] || fail "the release says that people sign in with '$got', want '$1'"
}
has_no_tokens() {
	if kubectl -n "$NS" get secret "$RELEASE-api-tokens" >/dev/null 2>&1; then fail "the release has a tokens Secret"; fi
	kubectl -n "$NS" get deploy "$RELEASE" -o 'jsonpath={.spec.template.spec.containers[0].args}' | grep -q '"--tokens-dir="' ||
		fail "the release accepts shared tokens"
}

step "helm install: a new release asks people for a password and an app code"
"$HELM" install "$RELEASE" "$CHART" --create-namespace "${install_args[@]}" | tee "$work/notes"
kubectl get crd meshiaccounts.infrastructure.cluster.x-k8s.io meshihosts.infrastructure.cluster.x-k8s.io \
	meshihostdisks.infrastructure.cluster.x-k8s.io meshiosprofiles.infrastructure.cluster.x-k8s.io >/dev/null
kubectl -n "$NS" rollout status "deploy/$RELEASE" --timeout 120s
sign_in_is two-factor
has_no_tokens
grep -qF "kubectl -n $NS get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo" "$work/notes" ||
	fail "NOTES do not say how to read the one-time password"
password=$(one_time_password)
[[ -n $password ]] || fail "no one-time password in the Secret meshi-auth-bootstrap"
if grep -qF -- "$password" "$work/notes"; then fail "NOTES hold the one-time password"; fi

step "the first sign-in through a port-forward: the one-time password, a password of one's own, an authenticator app"
url=http://$RELEASE.$NS.svc/api/v1/info
code=$(api "$url")
[[ $code == 401 ]] || fail "GET /api/v1/info without signing in: $code, want 401"
forward_port
sign_in admin "$password"
[[ $steps == *password-change* && $steps == *mfa-enrollment* ]] || fail "the first sign-in asked only for:$steps"
signed_in admin
# The one-time password is over. meshi says so to nobody: it asks for the code
# as after every password, and then lets nobody in.
sleep 2 # one attempt a second for a user name
browser POST /api/v1/auth/login/password "{\"username\":\"admin\",\"password\":\"$password\"}"
[[ $code == 200 && $(field next) == mfa ]] || fail "the one-time password a second time: $code $body, want the question for a code"
send_code
[[ $code == 401 ]] || fail "the one-time password a second time, with a code: $code, want 401"

step "helm test"
"$HELM" test "$RELEASE" --namespace "$NS" --logs

step "helm upgrade: people sign in as before, and no token comes"
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --set 'podAnnotations.kind-test=upgrade' >/dev/null
sign_in_is two-factor
has_no_tokens
forward_port
sign_in admin "$own_password"
[[ $steps == " mfa done" ]] || fail "a later sign-in asked for:$steps"
signed_in admin

step "api.auth.tokens.enabled: shared tokens for scripts, and the API with and without one"
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --reuse-values --set api.auth.tokens.enabled=true >"$work/notes"
sign_in_is two-factor
admin=$(token admin)
[[ ${#admin} -ge 32 ]] || fail "the admin token is ${#admin} characters long"
[[ $(token viewer) != "$admin" ]] || fail "the viewer token is the admin token"
if grep -qF -- "$admin" "$work/notes"; then fail "NOTES hold the admin token"; fi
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
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --reuse-values \
	--set 'accounts[0].name=kind-test,accounts[0].type=hetzner-robot,accounts[0].existingSecret=kind-test-credentials,accounts[0].paused=true'
[[ $(token admin) == "$admin" ]] || fail "helm upgrade changed the admin token"
[[ -z $(token viewer) ]] || fail "helm upgrade turned the viewer role back on"
kubectl -n default get meshiaccount kind-test >/dev/null || fail "the account from values was not created"

step "helm uninstall: the CRDs and the people stay"
"$HELM" uninstall "$RELEASE" --namespace "$NS" --wait
kubectl get crd meshiaccounts.infrastructure.cluster.x-k8s.io >/dev/null || fail "uninstall deleted the CRDs"
kubectl -n default get meshiosprofile inline >/dev/null || fail "uninstall deleted the OS profile"
kubectl -n "$NS" get meshiuser admin >/dev/null || fail "uninstall deleted the user admin"

step "helm install over people: the shared tokens, and what to set; then people sign in as before"
"$HELM" install "$RELEASE" "$CHART" "${install_args[@]}" >"$work/notes"
sign_in_is ""
for words in 'No second factor' 'api.auth.signIn: two-factor'; do
	grep -qF "$words" "$work/notes" || fail "NOTES do not say '$words': $(cat "$work/notes")"
done
code=$(api -H "Authorization: Bearer $(token admin)" "$url")
[[ $code == 200 ]] || fail "GET /api/v1/info with the new admin token: $code, want 200"
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --set api.auth.signIn=two-factor,api.auth.tokens.enabled=false >/dev/null
sign_in_is two-factor
has_no_tokens
forward_port
sign_in admin "$own_password"
[[ $steps == " mfa done" ]] || fail "the sign-in of a user from before asked for:$steps"
signed_in admin

step "no user, and a role binding that says who manages them: the shared tokens; without the binding a new admin"
kubectl apply -f - >/dev/null <<EOF
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiRoleBinding
metadata: {name: second-administrator, namespace: $NS}
spec: {role: user-admin, namespaces: ["*"], subjects: [{kind: User, name: second}]}
EOF
# While meshi runs: it takes the user's finalizer away.
kubectl -n "$NS" delete meshiusers --all --timeout=60s >/dev/null || fail "meshi does not let go of the users"
"$HELM" uninstall "$RELEASE" --namespace "$NS" --wait
"$HELM" install "$RELEASE" "$CHART" "${install_args[@]}" >"$work/notes"
sign_in_is ""
grep -qF "A role binding in $NS gives user-admin" "$work/notes" || fail "NOTES do not say that a role binding is there: $(cat "$work/notes")"
code=$(api -H "Authorization: Bearer $(token admin)" "$url")
[[ $code == 200 ]] || fail "GET /api/v1/info with the admin token beside a role binding: $code, want 200"
kubectl -n "$NS" delete meshirolebinding second-administrator >/dev/null
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --set api.auth.signIn=two-factor >/dev/null
forward_port
sign_in admin "$(one_time_password)"
signed_in admin

step "everything removed (docs/install.md, \"Uninstall\"), then the release $BEFORE: upgrades keep its shared tokens, and api.auth.signIn brings people"
kubectl -n "$NS" delete meshiusers,meshirolebindings --all --timeout=60s >/dev/null || fail "meshi does not let go of the users"
"$HELM" uninstall "$RELEASE" --namespace "$NS" --wait
for crd in $(kubectl get crd -o name | grep -F -e .infrastructure.cluster.x-k8s.io -e .auth.meshi.zhurko.de); do
	kubectl delete "$crd" --timeout=120s >/dev/null
done
kubectl delete namespace "$NS" --timeout=120s >/dev/null
"$HELM" install "$RELEASE" "$BEFORE_CHART" --version "$BEFORE" --namespace "$NS" --create-namespace --wait --timeout 5m >/dev/null
admin=$(token admin)
tokens=$(kubectl -n "$NS" get secret "$RELEASE-api-tokens" -o 'jsonpath={.data}')
for how in --reset-values --reuse-values --reset-values; do
	"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" "$how" >"$work/notes"
	sign_in_is ""
	[[ $(kubectl -n "$NS" get secret "$RELEASE-api-tokens" -o 'jsonpath={.data}') == "$tokens" ]] || fail "an upgrade from $BEFORE ($how) changed the tokens"
	if kubectl -n "$NS" get configmap "$RELEASE-auth" >/dev/null 2>&1; then fail "an upgrade from $BEFORE ($how) made an auth.yaml"; fi
	if kubectl -n "$NS" get secret meshi-auth-bootstrap >/dev/null 2>&1; then fail "an upgrade from $BEFORE ($how) made a first administrator"; fi
	code=$(api -H "Authorization: Bearer $admin" "$url")
	[[ $code == 200 ]] || fail "GET /api/v1/info with the admin token after an upgrade from $BEFORE ($how): $code, want 200"
done
grep -q 'api.auth.signIn: two-factor' "$work/notes" || fail "NOTES of an upgrade from $BEFORE do not say what to set"
"$HELM" upgrade "$RELEASE" "$CHART" "${install_args[@]}" --reuse-values --set api.auth.signIn=two-factor >/dev/null
sign_in_is two-factor
forward_port
sign_in admin "$(one_time_password)"
signed_in admin
code=$(api -H "Authorization: Bearer $admin" "$url")
[[ $code == 200 ]] || fail "GET /api/v1/info with the admin token beside people: $code, want 200"
"$HELM" uninstall "$RELEASE" --namespace "$NS" --wait
kubectl -n default delete secret kind-test-credentials >/dev/null

echo "kind-test: ok"
