#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Goes through "A first Talos cluster" (docs/cluster-api.md) with the real
# Cluster API and Talos's two providers, up to the point where a server would
# have to start Kubernetes. The commands and the files come out of the document:
# what somebody changes there is what runs here.
#
#   make cluster-test                          # builds the image first
#   IMG=meshi:dev hack/cluster-test.sh         # an image already built
#
# It makes two management clusters with kind, as meshi can be installed in two
# ways:
#
#   chart       meshi by its chart, before Cluster API is there; servers of a
#               Hetzner Robot account
#   components  the last release by clusterctl, and then the components of this
#               tree over it; servers of a Hetzner Cloud project
#
# The ISPs, the servers, ump's storage and the clusters that come up on the
# servers are a program of its own, hack/clustertest, in a container beside them:
# what it plays, and what it does not, stands at its beginning. Nothing talks to
# a real ISP.
#
# KIND, HELM and CLUSTERCTL name the tools, KIND_NODE_IMAGE the nodes' image, and
# KUBERNETES_BIN the directory with kube-apiserver and etcd (make envtest). The
# logs, the events and the objects go to out/cluster-test, without the Secrets.
# WAYS=chart goes one way only. KEEP_CLUSTER=1 leaves everything for a look
# around. It needs docker, kubectl, curl and jq, and Linux, since it gives a
# container addresses that the nodes reach.

set -euo pipefail

cd "$(dirname "$0")/.."

HELM=${HELM:-helm}
KIND=${KIND:-kind}
CLUSTERCTL=${CLUSTERCTL:-clusterctl}
KIND_NODE_IMAGE=${KIND_NODE_IMAGE:-kindest/node:v1.34.0}
KUBERNETES_BIN=${KUBERNETES_BIN:-bin/k8s/1.34.1}
IMG=${IMG:?IMG names the image to test, e.g. IMG=meshi:dev (make docker-build-dev IMG=meshi:dev builds it)}
ROOT=$PWD
OUT=$ROOT/out/cluster-test
GUIDE=docs/cluster-api.md
NS=meshi-system

# The providers that the run installs, in the words of the guide, which says that
# it was these; clusterctl brings its own cert-manager.
VERSIONS='--core cluster-api:v1.15.1 --bootstrap talos:v0.7.0 --control-plane talos:v0.6.0'
# The release that the components of this tree are installed over, and the sums
# of its two files.
BEFORE=v0.1.0-rc.7
BEFORE_COMPONENTS=426332a93fa7489b61ad9df9d925cbc1fc4c74b9121917b79ae5b0b091e9ffe5
BEFORE_METADATA=f63514b4227617b28c5cafd55b55630ff21ac0689f82f6b866a983fbf52bc389

# The program that plays the rest of the world, and its network.
PLAY=meshi-cluster-test-play
SERVERS=203.0.113.0/24

CONTROLLERS="meshi-system capi-system cabpt-system cacppt-system"
# Everything of a cluster, from the top down.
KINDS=clusters.cluster.x-k8s.io,meshiclusters,taloscontrolplanes,machinedeployments,machinesets,machines.cluster.x-k8s.io,meshimachines,talosconfigs
TEMPLATES=meshimachinetemplates,talosconfigtemplates

way=
T0=$SECONDS
step() { echo "--- [$((SECONDS - T0)) s] $*"; }
fail() {
	echo "cluster-test: $*" >&2
	exit 1
}

# until_ SECONDS WHAT COMMAND...: waits until the command succeeds.
until_() {
	local end=$((SECONDS + $1)) what=$2
	shift 2
	until "$@" >/dev/null 2>&1; do
		((SECONDS < end)) || fail "waited in vain until $what"
		sleep 2
	done
}

# stays_ SECONDS WHAT COMMAND...: the command succeeds all that time.
stays_() {
	local end=$((SECONDS + $1)) what=$2
	shift 2
	while ((SECONDS < end)); do
		"$@" >/dev/null || fail "for a while $what, and then no more"
		sleep 2
	done
}

##### The commands and the files of the document #####

# the_guide writes what the guide has people type, a command on each line, and
# the files that it shows. A block that it does not know may have a command that
# nobody types here, so that is a failure: commands are in console blocks, each
# after "$ ".
the_guide() {
	awk -v out="$OUT" '
		function wrong(what) { print FILENAME ":" FNR ": " what | "cat >&2"; status = 1 }
		/^## /{ part = $0; guide = part == "## A first Talos cluster" }
		/^### /{ chapter = $0 }
		guide && /^ *> *(```|~~~)|^ *~~~/{ wrong("a block in a quotation or between ~~~, which hack/cluster-test.sh does not read") }
		/^ *```/{
			if (inside) {
				if (guide && kind == "console" && !typed) wrong("a console block without a command")
				inside = 0; next
			}
			inside = 1; typed = 0; kind = $0; sub(/^ *```/, "", kind); indent = index($0, "`") - 1
			file = ""
			if (kind == "yaml" && part == "## 7. Clusters on your servers" && chapter == "### The files") file = "first.yaml"
			if (kind == "yaml" && guide && chapter == "### Prepare the management cluster") file = "clusterctl.yaml"
			if (kind == "yaml" && guide && chapter == "### The network plug-in") file = "no-flannel.yaml"
			if (kind == "text" && guide && chapter == "### Prepare the management cluster") file = "versions"
			if (file ? files[file]++ : guide && kind != "console") wrong("a block that hack/cluster-test.sh does not know")
			next
		}
		!inside { next }
		{ line = substr($0, indent + 1) }
		file { print line > (out "/" file); next }
		!guide || kind != "console" { next }
		more { sub(/^ */, "", line) }
		!more && line !~ /^\$ / { next }
		!more { sub(/^\$ /, "", line); command = ""; typed = 1 }
		{ more = sub(/\\$/, "", line); command = command line }
		!more { print command > (out "/commands") }
		END { exit status }
	' "$GUIDE" || fail "$GUIDE has something that this script does not read"
	: >"$OUT/typed"
	[[ $(<"$OUT/versions") == "$VERSIONS" ]] || fail "$GUIDE names other versions than those of this run, $VERSIONS: $(<"$OUT/versions")"
}

# typed PATTERN [SED...]: types the one command of the guide that PATTERN finds,
# after the changes that somebody would make who has another server, or wants
# another version. A wait that is in vain ends sooner here, and kubectl delete,
# which waits without an end, ends as well.
typed() {
	local found line change
	found=$(grep -nE -- "$1" "$OUT/commands") || fail "the guide has no command like $1"
	[[ $found != *$'\n'* ]] || fail "the guide has several commands like $1: $found"
	line=${found#*:}
	echo "${found%%:*}" >>"$OUT/typed"
	shift
	for change in "$@" 's/--timeout=[0-9]+[mh]/--timeout=12m/'; do
		line=$(sed -E "$change" <<<"$line")
	done
	[[ $line != *'kubectl '*'delete '* || $line == *--wait=false* ]] || line+=' --timeout=12m'
	echo "\$ $line"
	eval "$line" 2> >(quiet >&2) || fail "$way: in vain: $line"
}

# quiet leaves out what clusterctl and helm warn of in the kinds of others.
quiet() { grep -vE 'unrecognized format|v1 Endpoints is deprecated' || true; }

# all_typed: every command of the guide ran in one of the two ways, but for those
# that this run cannot do.
all_typed() {
	local n=0 line missed=
	while IFS= read -r line; do
		n=$((n + 1))
		case $line in
		talosctl*) continue ;; # no Talos answers here
		esac
		grep -qx "$n" "$OUT/typed" || missed+=$'\n'"  $line"
	done <"$OUT/commands"
	[[ -z $missed ]] || fail "the guide has commands that no way typed: $missed"
}

# mends PATTERN: the one line of docs/troubleshooting.md that PATTERN finds.
mends() {
	local found
	found=$(grep -E -- "$1" "$ROOT/docs/troubleshooting.md") || fail "docs/troubleshooting.md has no command like $1"
	[[ $found != *$'\n'* ]] || fail "docs/troubleshooting.md has several commands like $1: $found"
	sed -E 's/^ *(\$ )?//' <<<"$found"
}

##### One management cluster #####

# manage NAME ISP PORT: this shell works on that management cluster from here on,
# with the servers of that ISP. Its files are in a directory of its own, as a
# person's would be, and meshi's API is at that port.
manage() {
	way=$1 isp=$2 port=$3
	dir=$OUT/$way
	node=meshi-cluster-test-$way-control-plane
	mkdir -p "$dir/logs"
	cp "$OUT/first.yaml" "$dir/"
	cd "$dir"
	touch clusterctl.yaml
	export KUBECONFIG=$dir/kubeconfig
	trap leave EXIT
}

# command: the functions must not call themselves. A kubeconfig of a new cluster
# leads to a server that only the nodes reach, so kubectl runs on a node then.
kubectl() {
	if [[ ${1:-} == --kubeconfig ]]; then
		docker cp -q "$2" "$node:/$2"
		docker exec -i -w / "$node" kubectl "$@"
	else
		command kubectl "$@"
	fi
}
clusterctl() { command "$CLUSTERCTL" --config "$dir/clusterctl.yaml" "$@"; }

# leave ends a way: where it failed, with what there was to see. The Secrets stay
# out of it.
leave() {
	local status=$? log
	trap - EXIT
	set +e
	if ((status != 0)); then
		echo "cluster-test: $way failed after $((SECONDS - T0)) s. What there is:"
		kubectl get mhost -o wide
		kubectl -n clusters get "$KINDS" -o wide
		echo "conditions that say no:"
		kubectl get "macct,mhost,$KINDS,$TEMPLATES" -A -o json | jq -r '.items[] | "\(.kind) \(.metadata.name)" as $of
			| .status.conditions[]? | select(.status != "True" or .type == "Paused" or .type == "Deleting") | "  \($of): \(.type)=\(.status) \(.reason): \(.message)"' | cut -c1-600
		echo "give-backs:"
		kubectl get mhost -A -o json | jq -c '.items[] | select(.status.giveBack) | [.metadata.name, .status.giveBack]'
		echo "the last events:"
		kubectl get events -A --sort-by=.metadata.creationTimestamp | tail -40
		for log in move.txt logs/*; do
			[[ -e $log ]] || continue
			echo "the end of $log:"
			tail -15 "$log" | cut -c1-900
		done
		kubectl get pods -A
		kubectl -n "$NS" describe pods | tail -40
	fi
	kubectl get events -A --sort-by=.metadata.creationTimestamp >events.txt 2>&1
	kubectl get "mhost,$KINDS,$TEMPLATES" -A -o yaml >objects.yaml 2>&1
	# shellcheck disable=SC2046 # one word for each
	kill $(jobs -p) 2>/dev/null
	[[ ${KEEP_CLUSTER:-} == 1 ]] || rm -f kubeconfig first.kubeconfig backup.json
	exit "$status"
}

# follow keeps the log of every pod of the controllers, also of one that goes. A
# container that was started again has a log of its own, with a number behind the
# name of the pod.
follow() {
	local pod name restarts log
	while sleep 2; do
		for name in $CONTROLLERS; do
			while read -r pod restarts; do
				log=logs/$pod
				((restarts == 0)) || log+=.$restarts
				[[ ! -e $log ]] || continue
				command kubectl -n "$name" logs -f "$pod" >"$log" 2>&1 &
			done < <(command kubectl -n "$name" get pods -o json 2>/dev/null | jq -r '.items[] | .metadata.name as $pod | .status.containerStatuses[0]?
				| select(.state.running or .state.terminated or .lastState.terminated) | "\($pod) \(.restartCount)"')
		done
	done
}
# no_restarts: meshi has ended nowhere by itself.
no_restarts() {
	local log
	for log in logs/meshi-*.*; do
		[[ -e $log ]] || continue
		tail -5 "${log%.*}" | cut -c1-900
		fail "$way: meshi was started again: $log"
	done
}
# logged WORDS: meshi has written that.
logged() { grep -hF -- "$1" logs/meshi-* >/dev/null; }

# is FILTER KINDS [ARGS...]: jq's filter holds for the list of these objects.
is() {
	local filter=$1 kinds=$2
	shift 2
	kubectl get "$kinds" "$@" -o json | jq -e "$filter" >/dev/null
}
# in_cluster: the same in the namespace of the clusters.
in_cluster() {
	local filter=$1 kinds=$2
	shift 2
	is "$filter" "$kinds" -n clusters "$@"
}

# play PATH [ARGS...]: asks the program that plays the rest.
play() {
	local path=$1
	shift
	curl -sS --fail-with-body -m 30 "$@" "http://$PLAY_IP:8084$path"
}
# played FILTER: jq's filter holds for the servers of this way's account.
played() { play /servers | jq -e "[.[] | select(.account == \"$isp\")] | $1" >/dev/null; }

# api METHOD PATH BODY: meshi's API, as the page in the browser uses it. A
# port-forward ends with its pod, so there is a new one then.
api() {
	curl -sS --fail-with-body -m 30 -X "$1" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
		--data-binary "$3" "http://127.0.0.1:$port/api/v1$2"
}
forward() {
	while :; do
		command kubectl -n "$NS" port-forward svc/meshi "$port:80" >/dev/null 2>&1 || true
		sleep 1
	done
}
# The API answers, and the token is one of the secrets that no log may have.
open_api() {
	until_ 60 "the Secret with the tokens is there" command kubectl -n "$NS" get secret meshi-api-tokens
	token=$(kubectl -n "$NS" get secret meshi-api-tokens -o 'jsonpath={.data.admin}' | base64 -d)
	play "/secrets?name=the+API+token" --data-binary "$token"
	! play /find --data-binary "a log with $token" >/dev/null 2>&1 || fail "nothing finds a secret"
	forward &
	until_ 60 "the API answers" curl -sf -m 5 -H "Authorization: Bearer $token" "http://127.0.0.1:$port/api/v1/accounts"
}

##### The steps of the guide #####

# account TYPE NAME SECRET KEY=VALUE...: as somebody does who adds an account in
# the UI. Its Secret is there before, as only kubectl can name another URL of an
# ISP.
account() {
	local type=$1 name=$2 rescue=$3
	shift 3
	kubectl create secret generic "$name-credentials" "${@/#/--from-literal=}"
	api POST /accounts "$(jq -nc --arg type "$type" --arg name "$name" --argjson rescue "$rescue" '{name: $name, type: $type, existingSecret: ($name + "-credentials"),
		syncInterval: "30m", inspection: {}, acquisition: {enabled: true, rescue: $rescue}}')" | jq -c '{name, type}'
	until_ 120 "the servers are in the inventory" in_inventory
	typed '^kubectl get mhost$'
}

in_inventory() { is ".items | length == $(play /servers | jq "[.[] | select(.account == \"$isp\")] | length")" mhost; }

# make_ready HOST...: what somebody does in the UI, in both dialogs.
make_ready() {
	local host
	for host; do
		api POST "/hosts/default/$host/actions" "$(jq -nc --arg host "$host" '{action: "acquire-rescue", params: {then: "wait"}, confirm: $host}')" >/dev/null
	done
	until_ 600 "the servers wait in the rescue system" waits_for_disks "$@"
	for host; do
		# the host changes at times between the question and the answer
		until_ 60 "the disks of $host are free" free_disks "$host"
	done
}
waits_for_disks() {
	kubectl get mhost "$@" -o json | jq -e 'all(.items // [.] | .[]; .status.waiting.state == "Ready" and
		any(.status.conditions[]; .type == "DisksFree" and .reason == "Undecided"))' >/dev/null
}
free_disks() {
	local plan
	plan=$(api POST "/hosts/default/$1/disks/plan" '{"way":"erase","free":true}') &&
		api PUT "/hosts/default/$1/disks/decision" "$(jq -c --arg host "$1" '{way: "erase", hash, resourceVersion, free: true, confirm: $host}' <<<"$plan")"
}

# running N: so many machines run, and none goes.
running() { in_cluster "(.items | length == $1) and all(.items[]; .status.phase == \"Running\" and any(.status.conditions[]; .type == \"Ready\" and .status == \"True\"))" machines.cluster.x-k8s.io; }

# without_flannel: the change in the files that leaves Talos's network plug-in
# out. What the guide shows stands at the same place there.
without_flannel() {
	local place='    controlplane:'
	grep -qxF "$place" "$OUT/no-flannel.yaml" || fail "the guide shows another place for strategicPatches"
	sed -i "/^$place\$/r "<(sed "1,/^$place\$/d" "$OUT/no-flannel.yaml") first.yaml
	grep -q 'KubeFlannelCNIConfig' first.yaml || fail "the patch against Flannel is not in the files"
}

# make_cluster ADDRESS
make_cluster() {
	step "$way: the files of the guide"
	typed '^sed ' "s/203\.0\.113\.11/$1/"
	# the webhooks of Cluster API and of Talos's providers take a moment
	local name
	for name in $CONTROLLERS; do
		command kubectl -n "$name" rollout status deploy --timeout=5m
	done
	typed '^kubectl apply -f first\.yaml$'
	until_ 60 "there are two machines" in_cluster '.items | length == 2' machines.cluster.x-k8s.io
	typed '^kubectl -n clusters get machines,mmachine$'
	typed '^kubectl -n clusters wait cluster first '
	typed '^kubectl -n clusters wait machines --all '
	typed '^kubectl -n clusters get machines,mmachine$'
	typed '^clusterctl -n clusters describe cluster first$'
	[[ $(command kubectl -n clusters get cluster-api -o name | sed 's#/.*##' | sort -u | wc -l) == 10 ]] || fail "the guide's list of what is left does not have every kind of a cluster"
	typed '^clusterctl -n clusters get kubeconfig first '
	typed '^kubectl --kubeconfig first\.kubeconfig get nodes$'
	typed '^kubectl -n clusters get secret first-talosconfig '
	grep -q '^context: first' first.talosconfig || fail "first.talosconfig is not one"
	rm first.talosconfig
	# the guide says that whoever reads these is an administrator
	command kubectl -n clusters get secrets first-{kubeconfig,talosconfig,ca,talos} -o name
	# (the keys of the machine configurations are known to the program that reads them)
	local key keys
	keys=$(kubectl -n clusters get secrets first-kubeconfig first-talosconfig -o json | jq -r '.items[].data[] | @base64d' | awk '$1 ~ /^(client-key-data|key):$/ { print $2 }')
	[[ $(wc -w <<<"$keys") == 2 ]] || fail "the two files of an administrator do not have a key each"
	for key in $keys; do
		play "/secrets?name=a+key+of+an+administrator" --data-binary "$key"
	done
	in_cluster 'all(.items[]; .spec.providerID and .status.nodeRef.name and (.status.addresses | length > 0))' machines.cluster.x-k8s.io ||
		fail "a machine has no provider ID, no node or no address"
	kubectl --kubeconfig first.kubeconfig get nodes -o json >nodes.json
	jq -e --argjson machines "$(kubectl -n clusters get machines -o json)" '([.items[] | [.metadata.name, .spec.providerID]] | sort)
		== ([$machines.items[] | [.status.nodeRef.name, .spec.providerID]] | sort)' nodes.json >/dev/null || fail "the nodes and the machines do not belong together"
	in_their_location || fail "a machine or its MeshiMachine does not say where its server stands: $(kubectl -n clusters get machines,mmachine)"
}
# in_their_location: the failure domain of each machine is the location of its server.
in_their_location() {
	jq -ne --argjson hosts "$(kubectl get mhost -o json)" --argjson all "$(kubectl -n clusters get meshimachines,machines.cluster.x-k8s.io -o json)" '
		($hosts.items | map({key: .metadata.name, value: .metadata.labels["meshi.zhurko.de/location"]}) | from_entries) as $at
		| [$all.items[] | select(.kind == "MeshiMachine") | {key: .metadata.name, value: $at[.status.hostRef.name]}] | from_entries as $want
		| ($want | length > 0) and all($want[]; . != null)
			and all($all.items[]; .status.failureDomain == $want[.spec.infrastructureRef.name // .metadata.name])' >/dev/null
}
# worker: the name of a worker that is not going.
worker() {
	kubectl -n clusters get machines -l '!cluster.x-k8s.io/control-plane' -o json |
		jq -er '[.items[] | select(.metadata.deletionTimestamp | not)] | sort_by(.metadata.creationTimestamp) | .[0].metadata.name'
}
# host_of MACHINE
host_of() { kubectl -n clusters get mmachine "$1" -o 'jsonpath={.status.hostRef.name}'; }
gone() {
	local found
	found=$(command kubectl -n clusters get "$1" "$2" --ignore-not-found -o name 2>/dev/null) && [[ -z $found ]]
}
# ordered MACHINE: Cluster API has deleted the MeshiMachine, which has to wait for
# what meshi does with the server.
ordered() {
	until_ 120 "Cluster API deletes the MeshiMachine $1" in_cluster "all(.items[] | select(.metadata.name == \"$1\"); .metadata.deletionTimestamp)" meshimachines
	! gone mmachine "$1" || fail "the MeshiMachine $1 went, and waited for nothing"
}
# went MACHINE HOST: the machine goes, and not before its server has stopped. Who
# looks once the server is erased does not see that any more.
went() {
	until_ 600 "the MeshiMachine $1 is gone" gone mmachine "$1"
	has_stopped "$1" "$2" || fail "the MeshiMachine $1 went, and the system of its server $2 may still run: $(play /servers | jq -c ".[] | select(.id == \"${2##*-}\")")"
	until_ 300 "the machine is gone" gone machine "$1"
}
has_stopped() {
	played "any(.[]; .id == \"${2##*-}\" and .node == \"\")" &&
		is ".items[] | select(.metadata.name == \"$2\") | .status.giveBack | .consumer.name == \"$1\" and .stoppedAt" mhost
}
# came_back MACHINE HOST: the server of this machine was given back, and that has
# ended. The host still says so where the next machine has it by then.
came_back() { is ".items[] | select(.metadata.name == \"$2\") | .status.giveBack | .consumer.name == \"$1\" and .state == \"Ended\"" mhost; }

# free HOST...: erased, without a claim, and ready for the next machine.
free() {
	kubectl get mhost "$@" -o json | jq -e 'all(.items // [.] | .[]; .status.phase == "Available" and .status.waiting.state == "Ready"
		and .spec.consumerRef == null and .spec.giveBack == null and .spec.hold == null and .status.giveBack.state == "Ended"
		and (.metadata.finalizers | index("meshi.zhurko.de/claimed") | not))' >/dev/null
}
# conditions KIND NAME TYPE REASON
says() {
	in_cluster "any(.items[]; .metadata.name == \"$2\" and any(.status.conditions[]?; .type == \"$3\" and .reason == \"$4\"))" "$1"
}

# no_secrets: what the accounts, the API and the clusters keep secret is in no
# log, no event and no condition.
no_secrets() {
	local file
	kubectl get events -A -o json >seen-events
	kubectl get meshiaccounts,meshihosts,meshihostdisks -A -o json >seen-inventory
	kubectl get "$KINDS,$TEMPLATES" -A -o json | jq '[.items[].status.conditions]' >seen-conditions
	kubectl get meshiclusters,meshimachines,meshimachinetemplates -A -o json >seen-machines
	for file in seen-* logs/*; do
		play /find --data-binary "@$file" >found || fail "$way: $file has $(<found)"
	done
	echo "the logs, the events and the conditions: $(cat seen-* logs/* | play /find --data-binary @-)"
	rm seen-* found
}
# no_refusals: meshi and the providers have every right that they ask for. As a
# namespace is taken off the list, the chart takes its Role away while the meshi
# of before still runs, for a few seconds. It says so, and that is right.
no_refusals() {
	local found
	found=$(grep -i forbidden logs/* | grep -vF 'meshi does not look after the clusters of a listed namespace') || return 0
	cut -c1-600 <<<"$found" | sort -u | head -5
	fail "$way: a right is missing"
}

# all_well: what holds at every moment.
all_well() {
	no_restarts
	no_refusals
	no_secrets
}

# delete_cluster: the end of the guide. SECRETS are those that the namespace of
# the inventory had before.
delete_cluster() {
	local hosts
	step "$way: the cluster is deleted"
	hosts=$(kubectl get mhost -o json | jq -r '.items[] | select(.spec.consumerRef) | .metadata.name')
	typed '^kubectl -n clusters delete cluster first$'
	played 'all(.[]; .node == "")' || fail "the cluster is gone, and its system still runs on a server: $(done_to_servers)"
	# shellcheck disable=SC2016 # the guide's own quotes
	typed '^kubectl wait mhost .*--timeout=24h$'
	# shellcheck disable=SC2086 # one word for each host
	until_ 300 "the servers are free" free $hosts
	kubectl get mhost
	typed '^kubectl -n clusters get cluster-api,secrets$' 's/$/ 2>\&1/' | tee left.txt
	grep -qx 'No resources found' left.txt || fail "something of the cluster is left"
	in_cluster '.items | length == 0' "$KINDS,$TEMPLATES,secrets" || {
		kubectl -n clusters get "$KINDS,$TEMPLATES,secrets"
		fail "something of the cluster is left"
	}
	[[ $(secrets) == "$1" ]] || fail "the inventory has other Secrets than before the cluster: $(secrets), before $1"
	played 'all(.[]; .installs == 0 or (.erasedLast and .blank and .system == "rescue"))' || fail "a server was not erased, or does not wait in the rescue system"
}
secrets() { kubectl get secrets -o json | jq -c '[.items[].metadata.name] | sort'; }

# refuse_move [stop]: clusterctl move ends before it has moved anything. The
# target is this cluster itself: it has the same providers, and nothing gets
# there. clusterctl tries for more than six minutes; with "stop" somebody stops it
# when it has said what it waits for.
refuse_move() {
	step "$way: clusterctl move"
	local before unpause move
	before=$(kubectl -n clusters get "$KINDS" -o json | jq -c '[.items[].metadata.uid] | sort')
	"$CLUSTERCTL" --config "$dir/clusterctl.yaml" move -n clusters --to-kubeconfig "$KUBECONFIG" >move.txt 2>&1 &
	move=$!
	until_ 120 "clusterctl says what blocks the move" grep -q 'Move blocked by clusterctl.cluster.x-k8s.io/block-move annotation' move.txt
	[[ ${1:-} != stop ]] || kill "$move"
	! wait "$move" || fail "clusterctl moved the cluster"
	quiet <move.txt
	[[ $(kubectl -n clusters get "$KINDS" -o json | jq -c '[.items[].metadata.uid] | sort') == "$before" ]] || fail "the move changed the objects"
	in_cluster '.items[0].spec.paused == true' clusters.cluster.x-k8s.io || fail "the move left the cluster running: docs/troubleshooting.md says that it is paused"
	unpause=$(mends '^ *(\$ )?kubectl -n clusters patch cluster first --type merge -p .*"paused":false')
	echo "\$ $unpause"
	eval "$unpause"
	until_ 60 "meshi goes on" in_cluster 'all(.items[]; all(.status.conditions[]; .type != "Paused" or .status == "False"))' meshimachines,meshiclusters
}

##### The way with the chart #####

chart_way() {
	manage chart robot 18481
	follow &

	step "chart: meshi, before Cluster API is there"
	typed '^kubectl create namespace clusters$'
	chart '^helm install meshi '
	open_api
	until_ 90 "meshi looks for Cluster API" logged 'the controllers for clusters wait for kinds that are not there'

	step "chart: an account and its servers"
	account hetzner-robot robot-main '{"required":true}' login="$ROBOT_LOGIN" password="$ROBOT_PASSWORD" url="http://$PLAY_IP:8081"
	typed '^kubectl label mhost .* role=control-plane$'
	typed '^kubectl label mhost .* role=worker$' 's/(robot-main-)2345680/& \12345681/'
	make_ready robot-main-23456{78,79,80,81} &
	local ready=$!

	step "chart: Cluster API and Talos's providers"
	typed '^clusterctl init --bootstrap talos --control-plane talos$' "$PINS"
	until_ 120 "meshi finds Cluster API" logged 'the controllers for clusters start'
	is '[.items[].status.containerStatuses[].restartCount] == [0]' pods -n "$NS" || fail "meshi was restarted"
	typed '^kubectl get crd meshimachines\.'
	wait "$ready"
	typed '^kubectl wait mhost .*--timeout=30m$'
	typed '^kubectl get mhost -L role$'
	typed '^kubectl get mhost -l role=control-plane '
	local before
	before=$(secrets)

	make_cluster 203.0.113.11
	played 'any(.[]; .flannel)' || fail "Talos brings no Flannel"

	step "chart: a second worker"
	typed '^kubectl -n clusters scale machinedeployment first-workers --replicas=2$'
	until_ 600 "three machines run" running 3

	step "chart: one worker less, which is paused first"
	local name host
	name=$(worker)
	host=$(host_of "$name")
	kubectl -n clusters annotate mmachine "$name" cluster.x-k8s.io/paused=
	typed '^kubectl -n clusters annotate machine ' "s/first-workers-rhgnw-llcrv/$name/"
	typed '^kubectl -n clusters scale machinedeployment first-workers --replicas=1$'
	ordered "$name"
	stays_ 15 "nothing happens to the server of a machine that is paused" is ".items[] | select(.metadata.name == \"$host\") | .spec.consumerRef and (.spec.giveBack | not)" mhost
	says meshimachines "$name" Paused Paused || fail "the MeshiMachine does not say that it is paused"
	kubectl -n clusters annotate mmachine "$name" cluster.x-k8s.io/paused-
	went "$name" "$host"
	until_ 300 "its server is free" free "$host"

	step "chart: a server is replaced, while another one is free"
	name=$(worker)
	host=$(host_of "$name")
	typed '^kubectl -n clusters delete machine .* --wait=false$' "s/first-workers-rhgnw-llcrv/$name/"
	went "$name" "$host"
	until_ 600 "the new machine runs" running 2
	[[ $(host_of "$(worker)") != "$host" ]] || fail "the new machine did not take the free server"
	until_ 300 "the server is free" free "$host"

	step "chart: the namespace is taken off the list, and is listed again"
	name=$(worker)
	host=$(host_of "$name")
	chart upgrade '[]'
	until_ 120 "meshi says so" logged 'a namespace that is not listed for clusters has servers'
	kubectl -n clusters delete machine "$name" --wait=false
	ordered "$name"
	stays_ 20 "meshi leaves the server of a namespace alone that is not listed" is ".items[] | select(.metadata.name == \"$host\") | .spec.consumerRef and (.spec.giveBack | not)" mhost
	chart upgrade '["clusters"]'
	went "$name" "$host"
	until_ 600 "the new machine runs" running 2
	# (the new machine may have taken this server again)
	until_ 300 "the server was given back" came_back "$name" "$host"

	step "chart: another version for the only control plane server, and the way back"
	typed '^kubectl -n clusters patch taloscontrolplane first .*"v1\.38\.1"'
	until_ 300 "the control plane has a second machine, which gets no server" second_control_plane
	typed '^kubectl -n clusters patch taloscontrolplane first .*"v1\.38\.0"'
	typed '^kubectl -n clusters get mmachine$'
	typed '^kubectl -n clusters delete machine first-[a-z0-9]+$' "s/first-vj8jd/$(second_control_plane)/"
	until_ 300 "the second machine is gone" running 2
	until_ 120 "the control plane counts one machine" in_cluster 'all(.items[]; .status.replicas == 1)' taloscontrolplanes
	stays_ 30 "two machines run, and there is no third one" running 2

	step "chart: another version of Kubernetes for the workers"
	name=$(worker)
	host=$(host_of "$name")
	typed '^kubectl -n clusters patch machinedeployment first-workers '
	went "$name" "$host"
	until_ 600 "two machines run" running 2
	# (Cluster API deletes the old MachineSet a moment after its last machine)
	until_ 120 "the old MachineSet is gone" in_cluster '.items | length == 1' machinesets
	kubectl -n clusters get machines -o wide

	refuse_move stop
	restore
	all_well
	delete_cluster "$before"
	all_well
	without_namespace
	no_restarts
}
# second_control_plane: the name of the machine that the guide has people delete,
# the one of the control plane without a server.
second_control_plane() {
	kubectl -n clusters get mmachine -l cluster.x-k8s.io/control-plane -o json |
		jq -er '.items | select(length == 2) | .[] | select(.status.hostRef == null and any(.status.conditions[]?; .reason == "NoHost")) | .metadata.name'
}

# chart PATTERN | chart upgrade NAMESPACES: installs the chart of this tree as
# the guide does, and changes the list. With watchNamespaces meshi gets its rights
# as Roles, in the namespaces that it needs; the components have a ClusterRole.
chart() {
	local args=" --set watchNamespaces={default} --set image.repository=${IMG%:*},image.tag=${IMG##*:},image.pullPolicy=Never --set ump.storage=http://$PLAY_IP:8083 --set api.auth.tokens.enabled=true --wait --timeout 5m"
	if [[ $1 == upgrade ]]; then
		# shellcheck disable=SC2086 # these are several words
		command "$HELM" upgrade meshi "$ROOT/charts/meshi" --namespace "$NS" --set-json "clusters.namespaces=$2" $args >helm.txt || return
	else
		typed "$1" "s#oci://ghcr\.io/ofzhur/charts/meshi --version <version>#$ROOT/charts/meshi#" "s#\$#$args#" >helm.txt
	fi 2> >(quiet >&2)
	head -3 helm.txt
}
helm() { command "$HELM" "$@"; }

# restore: the objects of a cluster come back from a backup, while its servers
# run. Kubernetes deletes each one that names its owners by the UIDs of before.
# They are mended as docs/troubleshooting.md says, but for one worker, which
# stays as it is.
restore() {
	step "chart: the cluster comes back from a backup"
	typed '^kubectl -n clusters scale machinedeployment first-workers --replicas=2$'
	until_ 600 "three machines run" running 3
	local before kind name lost host command all="$KINDS,$TEMPLATES,secrets"
	before=$(done_to_servers)
	kubectl -n clusters patch cluster first --type merge -p '{"spec":{"paused":true}}'
	until_ 60 "meshi sees that the cluster is paused" in_cluster 'all(.items[]; any(.status.conditions[]; .type == "Paused" and .status == "True"))' meshimachines,meshiclusters
	kubectl -n clusters get "$all" -o json | jq '[.items[] | del(.status, .metadata.uid, .metadata.resourceVersion, .metadata.generation,
		.metadata.creationTimestamp, .metadata.managedFields)]' >backup.json
	command kubectl -n "$NS" scale deploy/meshi --replicas=0
	until_ 120 "meshi has stopped" is '.items | length == 0' pods -n "$NS"
	jq -r 'reverse | .[] | "\(.kind) \(.metadata.name)"' backup.json |
		while read -r kind name; do
			remove "$kind" "$name"
		done
	in_cluster '.items | length == 0' "$all" || fail "the objects are still there"
	jq '{apiVersion: "v1", kind: "List", items: .}' backup.json | command kubectl create -f - >/dev/null
	command kubectl -n "$NS" scale deploy/meshi --replicas=1
	command kubectl -n "$NS" rollout status deploy/meshi --timeout=5m
	until_ 120 "Kubernetes deletes the machines" in_cluster '[.items[] | select(.metadata.deletionTimestamp)] | length == 3' machines.cluster.x-k8s.io
	stays_ 30 "no server is given back" is 'all(.items[]; .spec.giveBack | not)' mhost

	step "chart: its objects are mended"
	going
	lost=$(jq -er '[.[] | select(.kind == "Machine" and (.metadata.labels | has("cluster.x-k8s.io/control-plane") | not))] | last | .metadata.name' backup.json)
	host=$(kubectl get mhost -o json | jq -er --arg name "$lost" '.items[] | select(.spec.consumerRef.name == $name) | .metadata.name')
	echo "$lost, which runs on $host, is not mended"
	for kind in MeshiCluster MeshiMachineTemplate TalosConfigTemplate TalosControlPlane MachineDeployment MachineSet Machine TalosConfig MeshiMachine Secret; do
		for name in $(jq -r --arg kind "$kind" '.[] | select(.kind == $kind) | .metadata.name' backup.json); do
			[[ $name == "$lost"* ]] || again "$kind" "$name"
		done
	done
	stays_ 30 "nothing of what was made again goes" in_cluster "all(.items[]; (.metadata.deletionTimestamp | not) or .metadata.name == \"$lost\")" "$KINDS"
	going

	step "chart: the cluster goes on"
	kubectl -n clusters patch cluster first --type merge -p '{"spec":{"paused":false}}'
	until_ 300 "the machine that nobody mended waits" says meshimachines "$lost" Ready MachineGone
	stays_ 30 "its server is not given back" is ".items[] | select(.metadata.name == \"$host\") | .spec.consumerRef and (.spec.giveBack | not)" mhost
	kubectl -n clusters get machines,mmachine
	until_ 300 "the others are ready" in_cluster "[.items[] | select(.status.nodeRef.name and .metadata.name != \"$lost\"
		and any(.status.conditions[]; .type == \"Ready\" and .status == \"True\"))] | length >= 2" machines.cluster.x-k8s.io
	jq -ne --argjson before "$before" --argjson now "$(done_to_servers)" '$now | to_entries | all(.[]; .value.erases == $before[.key].erases
		and (.value.installs == $before[.key].installs or $before[.key].free))' >/dev/null || fail "something was done to the servers: before $before, now $(done_to_servers)"

	step "chart: a person gives the server of the machine back that nobody mended"
	command=$(kubectl -n clusters get mmachine "$lost" -o json | jq -r '.status.conditions[] | select(.type == "Ready") | .message' | grep -o "kubectl .*}'" | sed 's/<your name>/anna/')
	echo "\$ $command"
	eval "$command"
	went "$lost" "$host"
	until_ 300 "the server is free" free "$host"
	until_ 600 "three machines run" running 3
}
# done_to_servers: what was done to each server of this way so far, and whether it
# is free.
done_to_servers() {
	play /servers | jq -c --arg isp "$isp" 'map(select(.account == $isp) | {key: .name, value: {installs, erases, free: (.node == "")}}) | from_entries'
}
# going: what the document lists of the objects that are being deleted.
going() {
	local command
	command=$(awk '/^### /{ part = $0 } part == "### After a restore" && /^ *```/{ inside = !inside; if (!inside && text ~ /deletionTimestamp/) { print text; exit } text = ""; next } inside { text = text $0 "\n" }' "$ROOT/docs/troubleshooting.md")
	[[ -n $command ]] || fail "docs/troubleshooting.md lists no objects that are being deleted"
	echo "$command"
	eval "$command"
}
# remove KIND NAME: deletes an object without what its controller does then. The
# order comes first: Cluster API puts its finalizer back on an object that is not
# being deleted, also where the cluster is paused.
remove() {
	command kubectl -n clusters delete "$1" "$2" --ignore-not-found --wait=false </dev/null >/dev/null
	command kubectl -n clusters patch "$1" "$2" --type merge -p '{"metadata":{"finalizers":null}}' </dev/null >/dev/null 2>&1 || true
	until_ 30 "$1 $2 is gone" gone "$1" "$2"
}
# again KIND NAME: makes an object again that is being deleted, or is gone, from
# the backup, and has the objects of now own it.
again() {
	local owners object
	if object=$(command kubectl -n clusters get "$1" "$2" -o json 2>/dev/null); then
		jq -e '.metadata.deletionTimestamp' <<<"$object" >/dev/null || return 0
		remove "$1" "$2"
	fi
	owners=$(kubectl -n clusters get "$KINDS,$TEMPLATES" -o json | jq -c '[.items[] | {key: "\(.kind) \(.metadata.name)", value: .metadata.uid}] | from_entries')
	object=$(jq -e --arg kind "$1" --arg name "$2" --argjson owners "$owners" '.[] | select(.kind == $kind and .metadata.name == $name)
		| if .metadata.ownerReferences then .metadata.ownerReferences |= map(.uid = ($owners["\(.kind) \(.name)"] // error("no owner \(.kind) \(.name)"))) else . end' backup.json) ||
		fail "$1 $2 cannot be made again"
	command kubectl create -f - <<<"$object"
}

# api_has N: the API answers, with so many servers.
api_has() { api GET /hosts '' | jq -e ".items | length == $1"; }

# without_namespace: somebody deletes a namespace that is listed, and with it the
# Role that the chart wrote there.
without_namespace() {
	step "chart: the listed namespace is deleted"
	local pod
	pod=$(command kubectl -n "$NS" get pods -l app.kubernetes.io/name=meshi -o 'jsonpath={.items[*].metadata.name}')
	typed '^kubectl delete namespace clusters$'
	until_ 180 "meshi names the namespace that it may not read" grep -F 'meshi does not look after the clusters of a listed namespace' "logs/$pod"
	until_ 60 "the API has the inventory without the namespace" api_has 4
	command kubectl -n "$NS" get pods "$pod"
	if chart upgrade '["clusters"]'; then
		fail "the chart put a Role into a namespace that is gone: docs/helm.md says that it cannot"
	fi
	chart upgrade '[]'
}

##### The way with clusterctl's components #####

components_way() {
	manage components cloud 18482
	follow &

	step "components: $BEFORE by clusterctl, with Cluster API and Talos's providers"
	local list
	sed -E "s#url: .*#url: $OUT/repository/infrastructure-meshi/$BEFORE/infrastructure-components.yaml#" "$OUT/clusterctl.yaml" >clusterctl.yaml
	list=$(grep '^MESHI_CLUSTER_NAMESPACES: "clusters"$' clusterctl.yaml) || fail "the guide's clusterctl.yaml does not list the namespace"
	sed -i "/^MESHI_CLUSTER_NAMESPACES/d" clusterctl.yaml
	typed '^kubectl create namespace clusters$'
	typed '^clusterctl init .*--infrastructure meshi$' "$PINS" "s/--infrastructure meshi/&:$BEFORE/"
	command kubectl -n "$NS" create secret generic meshi-api-tokens --from-literal=admin="$(openssl rand -hex 32)"
	command kubectl -n "$NS" rollout status deploy/meshi --timeout=5m
	[[ $(command kubectl get crd meshimachines.infrastructure.cluster.x-k8s.io 2>&1) == *NotFound* ]] || fail "$BEFORE does not show what the guide says of a meshi that is too old"
	open_api

	step "components: an account and its servers"
	account hetzner-cloud cloud-main '{"required":true,"trustFirstHostKey":true}' token="$CLOUD_TOKEN" url="http://$PLAY_IP:8082"
	typed '^kubectl label mhost .* role=control-plane$' 's/robot-main-/cloud-main-4/g'
	typed '^kubectl label mhost .* role=worker$' 's/robot-main-/cloud-main-4/g'
	make_ready cloud-main-423456{78,79,80}
	typed '^kubectl wait mhost .*--timeout=30m$'
	local before
	before=$(secrets)

	step "components: this tree over it, first without the list"
	upgrade v0.1.98
	typed '^kubectl get crd meshimachines\.'
	[[ $(listed) == "" ]] || fail "an upgrade without MESHI_CLUSTER_NAMESPACES lists $(listed)"
	eval "$(of_guide '^ *\$ kubectl -n meshi-system set env deploy/meshi MESHI_CLUSTER_NAMESPACES=clusters$')"
	command kubectl -n "$NS" rollout status deploy/meshi --timeout=5m
	until_ 120 "meshi looks after the clusters" logged 'the controllers for clusters start'

	without_flannel
	make_cluster 203.0.113.21
	played 'all(.[]; .flannel | not)' || fail "Talos brings Flannel, although the files take it out"

	step "components: an upgrade while the cluster runs, with two namespaces"
	local servers
	servers=$(done_to_servers)
	kubectl create namespace more
	echo "${list/clusters/clusters,more}" >>clusterctl.yaml
	upgrade v0.1.99
	[[ $(listed) == clusters,more ]] || fail "the upgrade lists $(listed)"
	stays_ 30 "the machines run" running 2
	[[ $(done_to_servers) == "$servers" ]] || fail "the upgrade did something to the servers: before $servers, now $(done_to_servers)"

	refuse_move
	all_well
	delete_cluster "$before"
	all_well
}
# upgrade VERSION: clusterctl installs a build of this tree over the one before.
upgrade() {
	sed -i -E "s#(url: .*/infrastructure-meshi/)[^/]*#\1$1#" clusterctl.yaml
	clusterctl upgrade apply --infrastructure "$NS/meshi:$1" 2>&1 | quiet
	command kubectl -n "$NS" rollout status deploy/meshi --timeout=5m
}
# listed: the list of namespaces that meshi runs with.
listed() {
	command kubectl -n "$NS" get deploy meshi -o json | jq -r '.spec.template.spec.containers[0]
		| select(.args | index("--cluster-namespaces=$(MESHI_CLUSTER_NAMESPACES)")) | .env[] | select(.name == "MESHI_CLUSTER_NAMESPACES") | .value // ""'
}
# of_guide PATTERN: the one line of the whole document that PATTERN finds.
of_guide() {
	local found
	found=$(grep -E -- "$1" "$ROOT/$GUIDE") || fail "$GUIDE has no command like $1"
	[[ $found != *$'\n'* ]] || fail "$GUIDE has several commands like $1: $found"
	sed -E 's/^ *\$ //' <<<"$found"
}

##### Both #####

# What the guide has people change to get these versions and not the newest ones.
PINS="s/--bootstrap talos --control-plane talos/$VERSIONS/"
# The credentials that hack/clustertest plants.
ROBOT_LOGIN='#ws+clustertest'
ROBOT_PASSWORD=planted-Robot-Password-4711
CLOUD_TOKEN=planted-Cloud-Token-0815

cleanup() {
	local status=$? way
	trap - EXIT
	set +e
	if docker logs "$PLAY" >"$OUT/play.log" 2>&1 && ((status != 0)); then
		echo "what the servers did:"
		tail -80 "$OUT/play.log"
		curl -sS -m 10 "http://$PLAY_IP:8084/servers" | jq -c '.[]'
	fi
	if [[ ${KEEP_CLUSTER:-} != 1 ]]; then
		docker rm -f "$PLAY" >/dev/null 2>&1
		for way in "${WAYS[@]}"; do
			"$KIND" delete cluster --name "meshi-cluster-test-$way" --kubeconfig "$OUT/deleted" >/dev/null 2>&1
		done
	fi
	exit "$status"
}

read -ra WAYS <<<"${WAYS:-chart components}"
for way in "${WAYS[@]}"; do
	! "$KIND" get clusters 2>/dev/null | grep -qx "meshi-cluster-test-$way" || fail "the kind cluster meshi-cluster-test-$way is there already"
done
! docker inspect "$PLAY" >/dev/null 2>&1 || fail "the container $PLAY is there already"
mkdir -p "$OUT"
rm -rf "${OUT:?}"/*
printf '*\n' >"$OUT/.gitignore" # no commit takes what stays here
the_guide
PLAY_IP=
trap cleanup EXIT

step "the management clusters, and what plays the rest"
pids=()
for way in "${WAYS[@]}"; do
	mkdir -p "$OUT/$way"
	"$KIND" create cluster --name "meshi-cluster-test-$way" --image "$KIND_NODE_IMAGE" --kubeconfig "$OUT/$way/kubeconfig" --wait 180s >"$OUT/$way/kind.log" 2>&1 &
	pids+=($!)
done
mkdir "$OUT/play"
cp "$KUBERNETES_BIN"/{etcd,kube-apiserver} "$OUT/play/"
CGO_ENABLED=0 go build -o "$OUT/play/clustertest" ./hack/clustertest
for pid in "${pids[@]}"; do
	wait "$pid" || {
		tail -20 "$OUT"/*/kind.log
		fail "kind made no cluster"
	}
done
# A node image has what the program needs: ip, and a system that runs kube-apiserver.
docker run -d --name "$PLAY" --network kind --cap-add NET_ADMIN --sysctl net.ipv4.ip_forward=0 \
	-v "$OUT/play:/play:ro" --entrypoint /play/clustertest "$KIND_NODE_IMAGE" --kubernetes /play >/dev/null
PLAY_IP=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' "$PLAY")
until_ 30 "the program that plays the rest answers" curl -sf -m 5 "http://$PLAY_IP:8084/servers"

step "the image, and the components of this tree and of $BEFORE"
docker save -o "$OUT/image.tar" "$IMG"
for way in "${WAYS[@]}"; do
	docker exec "meshi-cluster-test-$way-control-plane" ip route add "$SERVERS" via "$PLAY_IP"
	"$KIND" load image-archive --name "meshi-cluster-test-$way" "$OUT/image.tar"
done
rm "$OUT/image.tar"
repository=$OUT/repository/infrastructure-meshi
# clusterctl takes an image only with its registry.
image=${IMG%:*}
[[ $image == */* ]] || image=docker.io/library/$image
for version in v0.1.98 v0.1.99; do
	OUT=$repository/$version VERSION=$version IMAGE_REPOSITORY=$image IMAGE_TAG=${IMG##*:} HELM=$HELM hack/release-manifests.sh >/dev/null
done
mkdir -p "$repository/$BEFORE"
for file in infrastructure-components.yaml metadata.yaml; do
	curl -fsSL --retry 5 --retry-delay 10 --retry-all-errors -o "$repository/$BEFORE/$file" "https://github.com/ofzhur/meshi/releases/download/$BEFORE/$file"
done
sha256sum --check --quiet <<<"$BEFORE_COMPONENTS  $repository/$BEFORE/infrastructure-components.yaml
$BEFORE_METADATA  $repository/$BEFORE/metadata.yaml"
# The components have no variable for a storage of one's own.
sed -i "s#^\( *\)- --leader-elect\$#&\n\1- --ump-storage=http://$PLAY_IP:8083#" "$repository"/*/infrastructure-components.yaml
[[ $(grep -l -- "--ump-storage=http://$PLAY_IP:8083" "$repository"/*/infrastructure-components.yaml | wc -l) == 3 ]] || fail "the components do not take ump's storage"

# Both ways go side by side, each line with its way.
failed=
pids=()
for way in "${WAYS[@]}"; do
	(
		set -o pipefail
		("${way}_way") 2>&1 | sed -u "s/^/$(printf '%-10s' "$way") | /"
	) &
	pids+=($!)
done
for i in "${!WAYS[@]}"; do
	wait "${pids[$i]}" || failed+=" ${WAYS[$i]}"
done
[[ -z $failed ]] || fail "these ways failed:$failed"
((${#WAYS[@]} < 2)) || all_typed
step "through"
