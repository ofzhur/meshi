#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# A cluster from beginning to end on servers that are virtual machines: a
# management cluster in kind with cert-manager, Cluster API, Talos's providers
# and meshi with its chart; a fake Hetzner Robot account (hack/qemurobot) whose
# three servers QEMU runs; and everything that ump brings to a server as it is
# published: its rescue system, its installer, its images of Talos. The
# clusters are made from the files that stand in docs/cluster-api.md.
#
#   IMG=meshi:dev hack/cluster-qemu.sh                     # every part
#   IMG=meshi:dev hack/cluster-qemu.sh cluster delete      # these parts
#
# The parts, in this order; one that needs a cluster makes it from the files when
# there is none:
#
#   cluster  a control plane server and a worker become Ready, and a workload runs
#   upgrade  Talos is upgraded in place, and the partition tables keep their GUIDs
#   scale    a second worker
#   replace  a worker is replaced while no server is free: the same one comes back
#   delete   the cluster goes; its disks are read from outside, and a disk that is
#            not the cluster's stays as it is
#   second   the same servers as another cluster, of the Talos before, upgraded
#   stop     meshi is killed in the middle of an install, and of an erase
#   half     an install fails while it writes: the next one on the same disks goes through
#   other    somebody else's system is on a worker's disk: nothing is erased
#   keep     a server is given back with disksOnReturn: Keep
#
# It is for a Linux machine that is thrown away afterwards, with KVM, sudo,
# 4 cores, 16 GB of memory and 40 GB of disk, such as GitHub's
# (.github/workflows/cluster-qemu.yml): it makes a bridge, and changes the
# firewall and the rights of /dev/kvm. So it asks for THROWAWAY=1.
#
# At the end it takes down what it made, but for OUT and Docker's images. KEEP=1
# leaves all of it running; this takes that away, and what a run left that
# was killed:
#
#   THROWAWAY=1 hack/cluster-qemu.sh clear
#
# IMG is an image of meshi that Docker has. OUT (out/cluster-qemu) takes what there is
# to see of a run: logs, conditions, the consoles of the servers. HELM, KIND and
# KUBECTL override the tools, KIND_NODE_IMAGE the management cluster's
# Kubernetes (Cluster API asks for 1.34 or later), WORK the folder for the disks,
# which the script makes, and STORAGE ump's storage.

set -Eeuo pipefail
cd "$(dirname "$0")/.."

HELM=${HELM:-helm} KIND=${KIND:-kind} KUBECTL=${KUBECTL:-kubectl}
KIND_NODE_IMAGE=${KIND_NODE_IMAGE:-kindest/node:v1.34.11@sha256:44e222ee2132dab25ff87301682f89eb82c7880ea3a1bf543bfe9708fd08d67d}
OUT=${OUT:-$PWD/out/cluster-qemu}
WORK=${WORK:-$HOME/cluster-qemu}
STORAGE=${STORAGE:-https://ump.zhurko.de/dl}
MANAGEMENT=meshi-cluster-qemu

# What the run fetches, with its sums (sha256) below.
CERT_MANAGER=v1.22.0
CLUSTER_API=v1.15.1
TALOS_BOOTSTRAP=v0.7.0
TALOS_CONTROL_PLANE=v0.6.0
WORKLOAD=registry.k8s.io/e2e-test-images/agnhost:2.53
# The Talos of the cluster's files, and the one before, with a Kubernetes that it
# knows. Which patch release of each a server gets, ump's storage says
# (the_talos), and so does this script: there is a newer one now and then.
TALOS_MINOR=1.15
TALOS_MINOR_BEFORE=1.14
KUBERNETES_BEFORE=v1.37.1

# The servers are beside the management cluster, at addresses of the range for
# documents, and get out through this machine. Each is another kind of computer:
# BIOS and one disk, which says of a discard that it did it and keeps everything;
# UEFI and two disks; BIOS, a hard disk and another one, both without discard.
# (None has NVMe disks: hack/qemurobot/machine.go says why.)
BRIDGE=br-robot
GATEWAY=192.0.2.1
ROBOT=$GATEWAY:8090
HANDS=127.0.0.1:8091
CONTROL_PLANE=2345678
WORKER=2345679
SPARE=2345680
declare -A ADDRESS=([$CONTROL_PLANE]=192.0.2.11 [$WORKER]=192.0.2.12 [$SPARE]=192.0.2.13)

ALL=(cluster upgrade scale replace delete second stop half other keep)

refuse() {
	echo "cluster-qemu: $*" >&2
	exit 2
}
[[ ${THROWAWAY:-} == 1 ]] || refuse "it changes the network of this machine: THROWAWAY=1 says that it may"
export KUBECONFIG=$WORK/kubeconfig
export PATH=$WORK/bin:$PATH:/usr/sbin:/sbin

# take_down: everything that a run makes on this machine beside $OUT and Docker's
# images. The servers end with the program that runs them.
take_down() {
	local n
	pkill -f "^$WORK/bin/qemurobot " || true
	for n in {1..50}; do
		pgrep -f "^$WORK/bin/qemurobot " >/dev/null || break
		sleep 0.2
	done
	"$KIND" delete cluster --name "$MANAGEMENT" || true
	sudo iptables -t nat -D POSTROUTING -s "$GATEWAY/24" ! -d "$GATEWAY/24" -j MASQUERADE || true
	sudo iptables -D FORWARD -i "$BRIDGE" -j ACCEPT || true
	sudo iptables -D FORWARD -o "$BRIDGE" -j ACCEPT || true
	for n in "${!ADDRESS[@]}"; do sudo ip link delete "robot$((n % 100))" || true; done
	sudo ip link delete "$BRIDGE" || true
	# (a run that was killed may have left files of root there)
	sudo rm -rf "${WORK:?}"
}
if [[ $* == clear ]]; then
	[[ ! -d $WORK || -e $WORK/made-by-cluster-qemu ]] || refuse "$WORK is not a folder that a run made: look at it yourself"
	take_down 2>/dev/null
	exit 0
fi

IMG=${IMG:?IMG names the image to test, e.g. IMG=meshi:dev (make docker-build IMG=meshi:dev builds it)}
parts=("$@")
((${#parts[@]})) || parts=("${ALL[@]}")
for part in "${parts[@]}"; do
	[[ " ${ALL[*]} " == *" $part "* ]] || refuse "there is no part $part; the parts are ${ALL[*]}"
done
for tool in "$HELM" "$KIND" "$KUBECTL" docker go qemu-system-x86_64 ip iptables sudo curl jq python3 openssl ssh-keygen zstd cpio sfdisk mkfs.ext4; do
	command -v "$tool" >/dev/null || refuse "$tool is missing on this machine"
done
# Nothing of it may be there already, as all of it goes at the end.
if [[ -e $WORK ]] || ip link show "$BRIDGE" >/dev/null 2>&1; then
	refuse "another run is there, or left $WORK or the bridge $BRIDGE: when none runs any more, THROWAWAY=1 hack/cluster-qemu.sh clear takes that away"
fi

mkdir -p "$OUT" "$WORK"/{disks,robot,repository,rescue,bin}
touch "$WORK/made-by-cluster-qemu"
rm -f "$OUT"/*.{log,png,txt,yaml} # (those of an earlier run)

step() { printf -- '--- %s (%d:%02d)\n' "$*" $((SECONDS / 60)) $((SECONDS % 60)); }
say() { printf '    %s\n' "$*"; }
fail() {
	echo "cluster-qemu: $*" >&2
	exit 1
}
# check WHAT COMMAND...: the run ends where it is not so.
check() {
	local what=$1
	shift
	"$@" || fail "it is not so: $what"
	say "ok: $what"
}
same() {
	[[ $1 == "$2" ]] || {
		echo "    it is '$1', and not '$2'" >&2
		return 1
	}
}
# command: with KUBECTL=kubectl, the function must not call itself.
kubectl() { command "$KUBECTL" "$@"; }
# in_cluster NAME ARGS...: kubectl in a cluster that runs on the servers.
in_cluster() {
	local name=$1
	shift
	kubectl --kubeconfig "$WORK/$name.kubeconfig" --request-timeout=30s "$@"
}
host() { echo "robot-main-$1"; }

# fetch URL SHA256 FILE
fetch() {
	curl -fsSL --retry 5 --retry-all-errors -o "$3" "$1" || fail "$1 cannot be fetched"
	echo "$2  $3" | sha256sum --check --quiet || fail "$1 is not what it was"
}

# --- what it saw ------------------------------------------------------------

# sight: a line for every server and every machine of a cluster.
sight() {
	kubectl get mhost -o json | jq -r '.items[] | .metadata.name + ": " + (.status.phase // "new")
		+ (if .spec.consumerRef then ", claimed by " + .spec.consumerRef.name else "" end)
		+ (if .spec.hold then ", held: " + .spec.hold.reason + " " + (.spec.hold.note // "") else "" end)
		+ (if .spec.giveBack then ", given back: " + (.status.giveBack.state // "asked for") + " " + (.status.giveBack.message // "") else "" end)
		+ (.status.lastOperation // empty | " | " + .action + " " + .state + (if .step then " at " + .step else "" end) + (if .message then ": " + .message else "" end))' || return 0
	kubectl -n clusters get machines.cluster.x-k8s.io,meshimachines -o json | jq -r '.items[] | .kind + " " + .metadata.name + ": "
		+ ([.status.phase, (.status.conditions[]? | select(.type == "Ready") | .reason + (if .status == "True" or .reason == "NotReady" or .reason == "Installing" then "" else " (" + .message + ")" end))] | map(strings | gsub("\\s+"; " ")) | join(", "))
		+ (if .metadata.deletionTimestamp then " [deleted]" else "" end)' || return 0
}
# watch_it: writes the lines that are new.
watch_it() {
	local line
	sight >"$WORK/sight.new" 2>/dev/null || true
	touch "$WORK/sight"
	while IFS= read -r line; do
		printf '    [%d:%02d] %s\n' $((SECONDS / 60)) $((SECONDS % 60)) "$line"
	done < <(grep -vxFf "$WORK/sight" "$WORK/sight.new" || true)
	mv "$WORK/sight.new" "$WORK/sight"
}
# within MINUTES WHAT COMMAND...: waits until the command succeeds, and writes
# meanwhile what changes.
within() {
	local end=$((SECONDS + $1 * 60)) what=$2 from=$SECONDS
	shift 2
	until "$@" >"$WORK/within" 2>&1; do
		watch_it
		((SECONDS < end)) || {
			tail -n 5 "$WORK/within" >&2
			fail "not within the time: $what"
		}
		sleep 3
	done
	watch_it
	say "ok, after $((SECONDS - from)) s: $what"
}

# evidence: what there is to see, into OUT. Secrets are not among it; words of
# the clusters' secrets are looked for in all of it, and a file with one goes.
evidence() {
	set +e
	local n file kind
	kubectl get mhost -o yaml >"$OUT/hosts.yaml"
	kubectl get mdisks -o yaml >"$OUT/hostdisks.yaml"
	kubectl get macct -o yaml >"$OUT/accounts.yaml"
	for kind in clusters.cluster.x-k8s.io machines.cluster.x-k8s.io machinedeployments.cluster.x-k8s.io machinesets.cluster.x-k8s.io \
		taloscontrolplanes.controlplane.cluster.x-k8s.io meshiclusters meshimachines meshimachinetemplates; do
		kubectl -n clusters get "$kind" -o yaml
		echo ---
	done >"$OUT/clusters.yaml"
	kubectl get events -A --sort-by=.lastTimestamp >"$OUT/events.txt"
	kubectl get pods -A -o wide >"$OUT/pods.txt"
	kubectl -n meshi-system logs deploy/meshi --tail=-1 >"$OUT/meshi.log"
	kubectl -n meshi-system logs deploy/meshi --tail=-1 --previous >"$OUT/meshi-before.log"
	for n in capi-system/capi-controller-manager cabpt-system/cabpt-controller-manager cacppt-system/cacppt-controller-manager; do
		kubectl -n "${n%/*}" logs "deploy/${n#*/}" --tail=3000 >"$OUT/${n#*/}.log"
	done
	cp "$WORK"/robot/*.log "$OUT/"
	for n in "${!ADDRESS[@]}"; do
		curl -fsS -o "$OUT/screen-$n.png" "http://$HANDS/$n/screen"
	done
	for file in "$WORK"/*.talosconfig; do
		n=$(basename "$file" .talosconfig)
		kubectl -n clusters get clusters.cluster.x-k8s.io "$n" >/dev/null 2>&1 || continue
		timeout 30 talosctl --talosconfig "$file" -e "${ADDRESS[$CONTROL_PLANE]}" -n "${ADDRESS[$CONTROL_PLANE]}" services >"$OUT/talos-$n-services.txt" 2>&1
		timeout 30 talosctl --talosconfig "$file" -e "${ADDRESS[$CONTROL_PLANE]}" -n "${ADDRESS[$CONTROL_PLANE]}" dmesg >"$OUT/talos-$n-dmesg.txt" 2>&1
		timeout 60 kubectl --kubeconfig "$WORK/$n.kubeconfig" --request-timeout=10s get nodes,pods -A -o wide >"$OUT/talos-$n-pods.txt" 2>&1
	done
	words_now
	if [[ -s $WORK/words ]]; then
		grep -rlaFf "$WORK/words" "$OUT" | while IFS= read -r file; do
			echo "cluster-qemu: a secret of a cluster stands in $file, which is taken out" >&2
			rm -f "$file"
			touch "$WORK/leaked"
		done
	fi
	set -e
}

cleanup() {
	local status=$?
	trap - EXIT
	if ((status != 0)); then
		echo "cluster-qemu: failed after $((SECONDS / 60)) minutes; the servers and the machines:" >&2
		sight >&2 || true
		curl -fsS "http://$HANDS/" 2>/dev/null | jq -c . >&2 || true
	fi
	evidence >/dev/null 2>"$WORK/evidence.err" || true
	grep '^cluster-qemu' "$WORK/evidence.err" >&2 || true
	if ((status != 0)); then
		echo "the last errors in meshi's log:" >&2
		grep -iE '"level":"(error|warn)|ERROR|WARN' "$OUT/meshi.log" 2>/dev/null | tail -n 15 | cut -c1-600 >&2 || true
		echo "qemurobot:" >&2
		tail -n 25 "$OUT/qemurobot.log" >&2 || true
		echo "more is in $OUT" >&2
	fi
	[[ ! -e $WORK/leaked ]] || status=1
	if [[ ${KEEP:-} == 1 ]]; then
		echo "cluster-qemu: all of it still runs; THROWAWAY=1 hack/cluster-qemu.sh clear takes it away" >&2
	else
		take_down >/dev/null 2>&1
	fi
	exit "$status"
}

# words_now: the secrets of the clusters that are in the management cluster now, and
# pieces of the long ones, go into $WORK/words, a line each. They are never printed.
# Where no cluster is there, nothing is added: an empty line there would be found in
# every file.
words_now() {
	kubectl -n clusters get secrets -o json | python3 -I -c '
import base64, json, re, sys
found = set()
for s in json.load(sys.stdin)["items"]:
    for v in (s.get("data") or {}).values():
        t = base64.b64decode(v).decode(errors="replace")
        found.update(re.findall(r"(?mi)^\s*(?:- )?[\w-]*(?:key|token|secret|key-data):[ \t]+[\"\x27]?([^\s\"\x27#]{20,})", t))
        for body in re.findall(r"PRIVATE KEY-----\s+(.*?)\s+-----END", t, re.S):
            found.update(l for l in body.split() if len(l) >= 40)
words = set()
for w in found:
    if len(w) < 200: words.add(w)
    else: words.update(w[i:i + 60] for i in range(64, len(w) - 120, 60))
for w in sorted(words): print(w)' >>"$WORK/words"
}

# --- the servers and the management cluster ---------------------------------

# the_network: the cable of each server, and the way out.
the_network() {
	step "the network of the servers"
	sudo chmod 666 /dev/kvm /dev/net/tun
	sudo ip link add "$BRIDGE" type bridge
	sudo ip addr add "$GATEWAY/24" dev "$BRIDGE"
	sudo ip link set "$BRIDGE" up
	local n
	for n in "${!ADDRESS[@]}"; do
		sudo ip tuntap add "robot$((n % 100))" mode tap user "$(id -un)"
		sudo ip link set "robot$((n % 100))" master "$BRIDGE" up
	done
	sudo sysctl -qw net.ipv4.ip_forward=1
	sudo iptables -t nat -A POSTROUTING -s "$GATEWAY/24" ! -d "$GATEWAY/24" -j MASQUERADE
	# (before Docker's rules, which let nothing through to other networks)
	sudo iptables -I FORWARD -i "$BRIDGE" -j ACCEPT
	sudo iptables -I FORWARD -o "$BRIDGE" -j ACCEPT
}

# the_rescue_system: the provider's, a kernel and an initrd.
the_rescue_system() {
	step "the stand-in for the provider's rescue system"
	local root=$WORK/rescue/root id
	docker build -q -t meshi-cluster-qemu-rescue hack/cluster-qemu >/dev/null
	id=$(docker create meshi-cluster-qemu-rescue)
	mkdir "$root"
	# (without what Docker lays there for a container, and what qemurobot brings)
	docker export "$id" | sudo tar -x -C "$root" --exclude=.dockerenv --exclude=etc/resolv.conf --exclude=etc/hostname
	docker rm "$id" >/dev/null
	echo rescue | sudo tee "$root/etc/hostname" >/dev/null
	sudo install -o "$(id -u)" "$root"/boot/vmlinuz-* "$WORK/rescue/vmlinuz"
	(cd "$root" && sudo find . -path ./boot -prune -o -print | sudo cpio -o -H newc --quiet) | zstd -q -T0 -3 -o "$WORK/rescue/initrd"
	sudo rm -rf "${root:?}"
	say "$(du -h "$WORK/rescue/initrd" | cut -f1) of initrd"
}

# disk FILE SIZE: an empty one.
disk() {
	truncate -s "$2" "$WORK/disks/$1"
	printf '%s' "$WORK/disks/$1"
}

the_servers() {
	step "three servers of a Robot account, switched off, with empty disks"
	(umask 077 && openssl rand -hex 16 >"$WORK/robot-password")
	(umask 077 && jq -n --arg password "$(cat "$WORK/robot-password")" --arg work "$WORK" --arg robot "$ROBOT" --arg hands "$HANDS" --arg gateway "$GATEWAY" \
		--arg cp "$(disk control-plane-0 12G)" --arg w0 "$(disk worker-0 16G)" --arg w1 "$(disk worker-1 16G)" --arg s0 "$(disk spare-0 12G)" --arg s1 "$(disk spare-1 4G)" '{
		listen: $robot, hands: $hands, login: "#ws+AbCdEfGh", password: $password, dir: ($work + "/robot"),
		firmware: "/usr/share/OVMF/OVMF_CODE_4M.fd", variables: "/usr/share/OVMF/OVMF_VARS_4M.fd",
		rescue: {kernel: ($work + "/rescue/vmlinuz"), initrd: ($work + "/rescue/initrd"),
			append: "rdinit=/sbin/init net.ifnames=0 console=tty0 console=ttyS0,115200n8"},
		network: {gateway: $gateway, bits: 24, dns: ["1.1.1.1", "8.8.8.8"]},
		servers: [
			{number: 2345678, name: "control-plane", product: "EX44", dc: "FSN1-DC14", ipv4: "192.0.2.11", mac: "00:00:5e:00:53:11", tap: "robot78", uefi: false, memoryMB: 3072, cpus: 2,
				disks: [{file: $cp, serial: "QEMU-CP-0", bus: "virtio", discard: "lies"}]},
			{number: 2345679, name: "worker", product: "EX44", dc: "FSN1-DC14", ipv4: "192.0.2.12", mac: "00:00:5e:00:53:12", tap: "robot79", uefi: true, memoryMB: 3072, cpus: 2,
				disks: [{file: $w0, serial: "QEMU-W-0", bus: "virtio"}, {file: $w1, serial: "QEMU-W-1", bus: "virtio"}]},
			{number: 2345680, name: "spare", product: "EX44", dc: "FSN1-DC14", ipv4: "192.0.2.13", mac: "00:00:5e:00:53:13", tap: "robot80", uefi: false, memoryMB: 3072, cpus: 2,
				disks: [{file: $s0, serial: "QEMU-S-0", bus: "sata", discard: "none"}, {file: $s1, serial: "QEMU-S-1", bus: "virtio", discard: "none"}]}
		]}' >"$WORK/robot.json")
	CGO_ENABLED=0 go build -o "$WORK/bin/qemurobot" ./hack/qemurobot
	"$WORK/bin/qemurobot" "$WORK/robot.json" >"$WORK/robot/qemurobot.log" 2>&1 &
	within 1 "the datacenter answers" curl -fsS "http://$HANDS/"
}

# the_talos: which Talos ump's storage installs, and talosctl and the installer
# (Talos without extensions) of the newer one, to which the older one is upgraded.
the_talos() {
	step "the Talos of ump's storage"
	local minor
	for minor in $TALOS_MINOR $TALOS_MINOR_BEFORE; do
		curl -fsSL --retry 5 --retry-all-errors -o "$WORK/talos-$minor.json" "$STORAGE/os/talos-$minor/amd64/manifest.json" || fail "ump's storage has no Talos $minor"
	done
	TALOS=v$(jq -er .version "$WORK/talos-$TALOS_MINOR.json")
	TALOS_BEFORE=v$(jq -er .version "$WORK/talos-$TALOS_MINOR_BEFORE.json")
	INSTALLER=factory.talos.dev/metal-installer/$(jq -er .schematic "$WORK/talos-$TALOS_MINOR.json"):$TALOS
	fetch "$(jq -er .talosctl.url "$WORK/talos-$TALOS_MINOR.json")" "$(jq -er .talosctl.sha256 "$WORK/talos-$TALOS_MINOR.json")" "$WORK/bin/talosctl"
	say "$TALOS, and $TALOS_BEFORE before it"
}

the_management_cluster() {
	step "the management cluster: kind, cert-manager, Cluster API and Talos's providers"
	"$KIND" create cluster --name "$MANAGEMENT" --image "$KIND_NODE_IMAGE" --kubeconfig "$KUBECONFIG" --wait 180s
	kubectl version -o json | jq -r '"    Kubernetes \(.serverVersion.gitVersion)"'
	local r=$WORK/repository github=https://github.com
	# clusterctl reads the releases that lie here, and asks nobody for the newest.
	mkdir -p "$r/cluster-api/$CLUSTER_API" "$r/bootstrap-talos/$TALOS_BOOTSTRAP" "$r/control-plane-talos/$TALOS_CONTROL_PLANE"
	fetch "$github/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml" \
		31988d40b809e2a07393c3fbcb954601bc262fb50e2c6bfb394f8acf57a348fd "$r/cert-manager.yaml"
	fetch "$github/kubernetes-sigs/cluster-api/releases/download/$CLUSTER_API/clusterctl-linux-amd64" \
		861c8f60bf400fe1a809ea055cbeff8684d842675df43146d540b15cf4c8591b "$WORK/bin/clusterctl"
	fetch "$github/kubernetes-sigs/cluster-api/releases/download/$CLUSTER_API/core-components.yaml" \
		5e071a7813d8243614c34ff5d060d95b844edc20703b356696d175350c488966 "$r/cluster-api/$CLUSTER_API/core-components.yaml"
	fetch "$github/kubernetes-sigs/cluster-api/releases/download/$CLUSTER_API/metadata.yaml" \
		82a36f78f0e16b547b23de41e2bceb0e8349de5188ec9eb5f7780b5d8cb5177d "$r/cluster-api/$CLUSTER_API/metadata.yaml"
	local talos=$github/siderolabs/cluster-api-bootstrap-provider-talos/releases/download/$TALOS_BOOTSTRAP
	fetch "$talos/bootstrap-components.yaml" \
		db5585274621b136b6df1ab388aaaa90807cab16328e8284bf41af8e3d179c61 "$r/bootstrap-talos/$TALOS_BOOTSTRAP/bootstrap-components.yaml"
	fetch "$talos/metadata.yaml" \
		d5774698bf60bd884217a24870366979b5c2ba9dc90fb1bf94e5edc13a7fe152 "$r/bootstrap-talos/$TALOS_BOOTSTRAP/metadata.yaml"
	talos=$github/siderolabs/cluster-api-control-plane-provider-talos/releases/download/$TALOS_CONTROL_PLANE
	fetch "$talos/control-plane-components.yaml" \
		f24dc2cd98bb9d4e360cf80cd1f909c0018f3ac18bcf45bb7f6cdf7a94e74bd0 "$r/control-plane-talos/$TALOS_CONTROL_PLANE/control-plane-components.yaml"
	fetch "$talos/metadata.yaml" \
		12f69f607250e060f7dc0b52cb58aa606c33cab227aa876182baa45475ddf0e1 "$r/control-plane-talos/$TALOS_CONTROL_PLANE/metadata.yaml"
	chmod +x "$WORK"/bin/*
	cat >"$WORK/clusterctl.yaml" <<-YAML
		providers:
		  - {name: cluster-api, type: CoreProvider, url: "file://$r/cluster-api/$CLUSTER_API/core-components.yaml"}
		  - {name: talos, type: BootstrapProvider, url: "file://$r/bootstrap-talos/$TALOS_BOOTSTRAP/bootstrap-components.yaml"}
		  - {name: talos, type: ControlPlaneProvider, url: "file://$r/control-plane-talos/$TALOS_CONTROL_PLANE/control-plane-components.yaml"}
	YAML
	kubectl apply -f "$r/cert-manager.yaml" >/dev/null
	kubectl -n cert-manager rollout status deploy --timeout 5m >/dev/null
	CLUSTERCTL_DISABLE_VERSIONCHECK=true clusterctl init --config "$WORK/clusterctl.yaml" --core "cluster-api:$CLUSTER_API" \
		--bootstrap "talos:$TALOS_BOOTSTRAP" --control-plane "talos:$TALOS_CONTROL_PLANE" --wait-providers --wait-provider-timeout 600
}

the_meshi() {
	step "meshi with its chart, and the account"
	local archive=$WORK/meshi.tar platform
	platform=linux/$(docker version --format '{{.Server.Arch}}')
	docker save --platform "$platform" -o "$archive" "$IMG" 2>/dev/null || docker save -o "$archive" "$IMG"
	"$KIND" load image-archive --name "$MANAGEMENT" "$archive"
	rm -f "$archive"
	kubectl create namespace clusters
	"$HELM" install meshi charts/meshi --namespace meshi-system --create-namespace --set "image.repository=${IMG%:*}" --set "image.tag=${IMG##*:}" --set image.pullPolicy=Never \
		--set 'clusters.namespaces={clusters}' --wait --timeout 5m >/dev/null
	ssh-keygen -q -t ed25519 -N '' -C meshi -f "$WORK/account-key"
	kubectl create secret generic robot-main-ssh --from-file=ssh-privatekey="$WORK/account-key"
	kubectl create secret generic robot-main-credentials --from-literal=login='#ws+AbCdEfGh' --from-literal=url="http://$ROBOT" --from-file=password=<(tr -d '\n' <"$WORK/robot-password")
	kubectl apply -f - <<-'YAML'
		apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
		kind: MeshiAccount
		metadata:
		  name: robot-main
		spec:
		  type: hetzner-robot
		  credentialsRef:
		    name: robot-main-credentials
		  inspection:
		    sshKeyRef:
		      name: robot-main-ssh
		  acquisition:
		    enabled: true
		    rescue:
		      required: true
	YAML
	within 3 "the servers are in the inventory" hosts_listed
	# As step 6 of the guide has it.
	kubectl label mhost "$(host $CONTROL_PLANE)" role=control-plane
	kubectl label mhost "$(host $WORKER)" role=worker
	into_rescue "$CONTROL_PLANE" "$WORKER" "$SPARE"
}
hosts_listed() { [[ $(kubectl get mhost -o name | wc -l) == 3 ]]; }

# ask NUMBER ACTION [PARAMS]: an operation that a person asks for with kubectl.
ask() {
	local none='{}'
	kubectl annotate mhost "$(host "$1")" --overwrite "meshi.zhurko.de/operation=$(jq -nc --arg id "$(openssl rand -hex 8)" --arg action "$2" \
		--arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson params "${3:-$none}" '{id: $id, action: $action, requestedBy: "kubectl:jane", requestedAt: $at} + (if $params == {} then {} else {params: $params} end)')"
}
into_rescue() {
	local n
	for n in "$@"; do ask "$n" acquire-rescue '{"then":"wait"}'; done
	for n in "$@"; do within 15 "$(host "$n") is Available: it waits in the rescue system, and its disks are empty" phase_is "$n" Available; done
}
phase_is() { [[ $(kubectl get mhost "$(host "$1")" -o jsonpath='{.status.phase}') == "$2" ]]; }

# --- the clusters -----------------------------------------------------------

# the_files: the files of a first cluster as docs/cluster-api.md has them. Only the
# address of the control plane becomes that of its server.
the_files() {
	awk '/^### The files$/ {here = 1} here && /^```$/ {exit} inside {print} here && /^```yaml$/ {inside = 1}' docs/cluster-api.md >"$WORK/document.yaml"
	grep -q '^kind: TalosControlPlane$' "$WORK/document.yaml" || fail "docs/cluster-api.md does not have the files of a cluster under The files"
	grep -q "name: talos-$TALOS_MINOR\$" "$WORK/document.yaml" || fail "the files in docs/cluster-api.md have another Talos than $TALOS_MINOR, which stands at the head of hack/cluster-qemu.sh"
	sed -e "s/first\.k8s\.example\.com/${ADDRESS[$CONTROL_PLANE]}/" "$WORK/document.yaml"
}

# nodes_ready CLUSTER NUMBER...: these servers are the cluster's nodes, all of
# them and no other, each with the provider ID that meshi reports.
nodes_ready() {
	local name=$1 want
	shift
	want=$(printf 'meshi://hetzner-robot/%s Ready\n' "$@" | sort)
	same "$(in_cluster "$name" get nodes -o json | jq -r '.items[] | .spec.providerID + " " + (if any(.status.conditions[]; .type == "Ready" and .status == "True") then "Ready" else "NotReady" end)' | sort)" "$want"
}
# machines_ready CLUSTER NUMBER...: Cluster API knows each of them by its node.
machines_ready() {
	local name=$1 want
	shift
	want=$(printf 'meshi://hetzner-robot/%s True\n' "$@" | sort)
	same "$(kubectl -n clusters get machines.cluster.x-k8s.io -l "cluster.x-k8s.io/cluster-name=$name" -o json | jq -r '.items[] | (.spec.providerID // "none") + " "
		+ (if .status.nodeRef.name then ([.status.conditions[] | select(.type == "Ready") | .status] | first // "none") else "no node" end)' | sort)" "$want"
}
kubeconfig_of() {
	kubectl -n clusters get secret "$1-kubeconfig" -o jsonpath='{.data.value}' | base64 -d >"$WORK/$1.kubeconfig"
	kubectl -n clusters get secret "$1-talosconfig" -o jsonpath='{.data.talosconfig}' | base64 -d >"$WORK/$1.talosconfig"
	[[ -s $WORK/$1.kubeconfig && -s $WORK/$1.talosconfig ]]
}
cluster_is_available() { [[ $(kubectl -n clusters get clusters.cluster.x-k8s.io "$1" -o json | jq -r '[.status.conditions[] | select(.type == "Available") | .status] | first') == True ]]; }

# look NUMBER EXPRESSION: what the person in the datacenter sees of a server.
look() { curl -fsS "http://$HANDS/" | jq -r --arg n "$1" ".[\$n] | $2"; }
# tables NUMBER: the GUIDs of the partition tables on its disks, read from outside.
tables() { look "$1" '.disks[] | select(.table != "") | .serial + " " + .table'; }
disks_of() { look "$1" '.disks[].file'; }
# clusters_disks NUMBER: those of them that a cluster takes: all but the one that
# part_delete puts in. The first has the system.
clusters_disks() { disks_of "$1" | grep -vxF "$LATE"; }
LATE=$WORK/disks/late
sums_of() { disks_of "$1" | xargs sha256sum; }

# words_on FILE: how many of the words of $WORK/words stand on a disk.
words_on() { LC_ALL=C tr -s '\0' '\n' <"$1" | { LC_ALL=C grep -aoFf "$WORK/words" || (($? == 1)); } | sort -u | wc -l; }
# left_on FILE: how many bytes of a disk are not zero.
left_on() { LC_ALL=C tr -d '\0' <"$1" | wc -c; }

# The clusters that are there, and the servers each of them has; and whether one
# gave them back.
declare -A SERVERS=()
given=

# make_cluster NAME FILE: a cluster of one control plane server and one worker.
make_cluster() {
	local name=$1 n
	kubectl apply -f "$2"
	within 30 "the cluster's kubeconfig is there" kubeconfig_of "$name"
	# The installer gives the partition table a GUID of its own; meshi wrote it down.
	for n in $CONTROL_PLANE $WORKER; do
		within 25 "$(host "$n") is installed" installed "$n"
		tables "$n" >"$WORK/tables-$n"
		say "$(host "$n") has the partition table $(tr '\n' ' ' <"$WORK/tables-$n")"
		check "meshi wrote the GUID of that table down" table_is_known "$n"
	done
	within 25 "both servers are nodes and Ready, with meshi's provider IDs" nodes_ready "$name" $CONTROL_PLANE $WORKER
	within 10 "Cluster API has both machines Ready" machines_ready "$name" $CONTROL_PLANE $WORKER
	within 10 "Cluster API says that the cluster is Available" cluster_is_available "$name"
	SERVERS[$name]="$CONTROL_PLANE $WORKER"
	words_now
	in_cluster "$name" get nodes -o wide | sed 's/^/    /'
	for n in $CONTROL_PLANE $WORKER; do
		check "$(host "$n") has the partition table that it was installed with" same "$(tables "$n")" "$(cat "$WORK/tables-$n")"
	done
	workload "$name"
}
installed() {
	kubectl -n clusters get meshimachines -o json | jq -e --arg host "$(host "$1")" 'any(.items[]; .status.hostRef.name == $host and any(.status.conditions[]; .type == "Installed" and .status == "True"))' >/dev/null
}
table_is_known() {
	local table
	for table in $(tables "$1" | cut -d' ' -f2); do
		kubectl get mdisks "$(host "$1")" -o json | jq -e --arg table "$table" '.status.claimed.tables | map(ascii_downcase) | index($table) != null' >/dev/null || return 1
	done
}

# workload CLUSTER: a pod on every worker, with a file full of a secret of its
# own, and an answer from it through the cluster's API and its network. Another pod
# uses the worker's second disk: it writes the secret there at the beginning, in the
# middle and near the end.
workload() {
	local word
	word=workload-$(openssl rand -hex 16)
	echo "$word" >>"$WORK/words"
	in_cluster "$1" create secret generic hello --from-literal=word="$word" >/dev/null
	in_cluster "$1" -n kube-system create secret generic hello --from-literal=word="$word" >/dev/null
	in_cluster "$1" create configmap hello --from-literal=word="$word" >/dev/null
	in_cluster "$1" apply -f - >/dev/null <<-YAML
		apiVersion: apps/v1
		kind: DaemonSet
		metadata: {name: hello}
		spec:
		  selector: {matchLabels: {app: hello}}
		  template:
		    metadata: {labels: {app: hello}}
		    spec:
		      securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: RuntimeDefault}}
		      containers:
		        - name: hello
		          image: $WORKLOAD
		          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
		          command: [sh, -c, 'yes "\$WORD" | head -c 67108864 >/data/words && sync && exec /agnhost netexec --http-port=8080']
		          env: [{name: WORD, valueFrom: {secretKeyRef: {name: hello, key: word}}}]
		          readinessProbe: {httpGet: {path: /healthz, port: 8080}}
		          volumeMounts: [{name: data, mountPath: /data}]
		      volumes: [{name: data, emptyDir: {}}]
		---
		apiVersion: v1
		kind: Service
		metadata: {name: hello}
		spec: {selector: {app: hello}, ports: [{port: 80, targetPort: 8080}]}
		---
		apiVersion: apps/v1
		kind: DaemonSet
		metadata: {name: second-disk, namespace: kube-system}
		spec:
		  selector: {matchLabels: {app: second-disk}}
		  template:
		    metadata: {labels: {app: second-disk}}
		    spec:
		      terminationGracePeriodSeconds: 1
		      containers:
		        - name: second-disk
		          image: $WORKLOAD
		          securityContext: {privileged: true}
		          command:
		            - sh
		            - -ec
		            - |
		              yes "\$WORD" | head -c 33554432 >/tmp/words
		              disk=\$(readlink -f /hostdev/disk/by-id/virtio-QEMU-*-1)
		              size=\$((\$(cat "/sys/class/block/\${disk##*/}/size") / 2048))
		              for at in 0 \$((size / 2)) \$((size - 48)); do dd if=/tmp/words of="\$disk" bs=1M seek=\$at conv=fsync; done
		              touch /tmp/written
		              exec /agnhost pause
		          env: [{name: WORD, valueFrom: {secretKeyRef: {name: hello, key: word}}}]
		          readinessProbe: {exec: {command: [test, -e, /tmp/written]}}
		          volumeMounts: [{name: dev, mountPath: /hostdev}]
		      volumes: [{name: dev, hostPath: {path: /dev}}]
	YAML
	within 10 "a workload runs on every worker, and answers" answers "$1"
}
answers() {
	in_cluster "$1" rollout status ds/hello --timeout=5s &&
		in_cluster "$1" -n kube-system rollout status ds/second-disk --timeout=5s &&
		[[ $(in_cluster "$1" get --raw /api/v1/namespaces/default/services/hello:80/proxy/hostname) == hello-* ]]
}

# need_first: the first cluster is there, and made where it is not.
need_first() { [[ -n ${SERVERS[first]:-} ]] || part_cluster; }
# need_one: $name becomes a cluster that is there.
need_one() {
	for name in second first; do [[ -z ${SERVERS[$name]:-} ]] || return 0; done
	part_cluster
}
# need_spare: the third server is a worker as well.
need_spare() {
	[[ " ${SERVERS[$1]} " == *" $SPARE "* ]] || two_workers "$1"
}

# step_is NUMBER ACTION STEP: that is what runs on the server.
step_is() { [[ $(kubectl get mhost "$(host "$1")" -o json | jq -r '.status.lastOperation | .action + " " + .state + " " + .step') == "$2 Running $3" ]]; }

# two_workers CLUSTER [STEP]: the third server becomes the second worker. At STEP
# of its install meshi is killed.
two_workers() {
	kubectl label mhost "$(host $SPARE)" role=worker --overwrite
	kubectl -n clusters scale machinedeployment "$1-workers" --replicas 2
	[[ -z ${2:-} ]] || cut_at "$SPARE" install "$2"
	# shellcheck disable=SC2086 # the servers are words
	within 35 "three nodes are Ready, with meshi's provider IDs" nodes_ready "$1" ${SERVERS[$1]} $SPARE
	# shellcheck disable=SC2086
	within 10 "Cluster API has the three machines Ready" machines_ready "$1" ${SERVERS[$1]} $SPARE
	SERVERS[$1]+=" $SPARE"
	within 10 "the workload runs on both workers, and answers" answers "$1"
}

# cut_at NUMBER ACTION STEP: meshi is killed while that step runs.
cut_at() {
	local from
	from=$(restarts)
	within 30 "$(host "$1") is at the step $3 of its $2" step_is "$1" "$2" "$3"
	docker exec "$MANAGEMENT-control-plane" pkill -KILL -x meshi || fail "no meshi to kill"
	within 5 "meshi was killed there, and runs again" restarted "$from"
}
restarts() { kubectl -n meshi-system get pods -l app.kubernetes.io/component=manager -o json | jq '[.items[].status.containerStatuses[].restartCount] | add'; }
restarted() { (($(restarts) > $1)) && kubectl -n meshi-system rollout status deploy/meshi --timeout=5s; }

# machine_of CLUSTER NUMBER: the name of the Machine that has the server.
machine_of() {
	kubectl -n clusters get machines.cluster.x-k8s.io -l "cluster.x-k8s.io/cluster-name=$1" -o json | jq -r --arg id "meshi://hetzner-robot/$2" '.items[] | select(.spec.providerID == $id) | .metadata.name'
}

# given_back NUMBER: no machine has the host any more, and the give-back ended.
given_back() {
	kubectl get mhost "$(host "$1")" -o json | jq -e '.spec.consumerRef == null and .spec.giveBack == null and .status.giveBack.state == "Ended"' >/dev/null
}

# control NUMBER: the search finds secrets of the cluster on each of the server's
# disks. Without this, a search that finds nothing later would say nothing.
control() {
	local file n least=3
	words_now
	sort -u -o "$WORK/words" "$WORK/words"
	for file in $(clusters_disks "$1"); do
		n=$(words_on "$file")
		say "$(basename "$file") of $(host "$1") has $n of $(wc -l <"$WORK/words") words of secrets, and $(left_on "$file") bytes that are not zero"
		((n >= least)) || fail "the search for the cluster's secrets finds $n on $(basename "$file"), and $least or more have to be there"
		least=1 # (on a second disk, that of the workload)
	done
}
# erased FILE...: read from outside, nothing is on these disks.
erased() {
	local file
	for file in "$@"; do
		check "no word of a secret stands on $(basename "$file")" same "$(words_on "$file")" 0
		check "$(basename "$file") is zeros from end to end" same "$(left_on "$file")" 0
	done
}

part_cluster() {
	the_files >"$WORK/first.yaml"
	make_cluster first "$WORK/first.yaml"
}

# upgrade_talos CLUSTER NUMBER: Talos there becomes $TALOS, in place.
upgrade_talos() {
	local before boot end=${ADDRESS[$CONTROL_PLANE]}
	before=$(tables "$2")
	boot=$(node_says "$1" "$2" bootID)
	say "$(host "$2") runs $(node_says "$1" "$2" osImage)"
	talosctl --talosconfig "$WORK/$1.talosconfig" --endpoints "$end" --nodes "${ADDRESS[$2]}" upgrade --image "$INSTALLER" --timeout 15m --progress plain >"$OUT/upgrade-$1-$2.txt" 2>&1 || {
		tail -n 20 "$OUT/upgrade-$1-$2.txt" >&2
		fail "talosctl upgrade failed on $(host "$2")"
	}
	within 10 "$(host "$2") has started again" started_again "$1" "$2" "$boot"
	# shellcheck disable=SC2086
	within 10 "the nodes are Ready again" nodes_ready "$1" ${SERVERS[$1]}
	check "it runs Talos $TALOS" same "$(node_says "$1" "$2" osImage)" "Talos ($TALOS)"
	check "its partition tables have the GUIDs from before the upgrade: $before" same "$(tables "$2")" "$before"
	# The upgrade restarts Talos without the firmware. Here the firmware has to
	# find the new one.
	plug "$1" "$2"
	check "it still runs Talos $TALOS" same "$(node_says "$1" "$2" osImage)" "Talos ($TALOS)"
	check "its partition tables have the same GUIDs still" same "$(tables "$2")" "$before"
}
# plug CLUSTER NUMBER [DISK]: the plug of the server is pulled, and put back. In
# between it gets one more disk.
plug() {
	local boot
	boot=$(node_says "$1" "$2" bootID)
	curl -fsS -X POST "http://$HANDS/$2/off"
	[[ -z ${3:-} ]] || curl -fsS -X POST -d "$3" "http://$HANDS/$2/disks"
	curl -fsS -X POST "http://$HANDS/$2/on"
	within 10 "$(host "$2") has started again after its plug was pulled" started_again "$1" "$2" "$boot"
	# shellcheck disable=SC2086
	within 10 "the nodes are Ready" nodes_ready "$1" ${SERVERS[$1]}
}
node_says() { in_cluster "$1" get nodes -o json | jq -r --arg id "meshi://hetzner-robot/$2" --arg what "$3" '.items[] | select(.spec.providerID == $id) | .status.nodeInfo[$what]'; }
started_again() {
	local boot
	boot=$(node_says "$1" "$2" bootID)
	[[ -n $boot && $boot != "$3" ]]
}

part_upgrade() {
	need_first
	upgrade_talos first $CONTROL_PLANE
	upgrade_talos first $WORKER
	within 10 "the workload answers again" answers first
}

part_scale() {
	need_first
	need_spare first
}

part_replace() {
	need_first
	need_spare first
	local machine before
	machine=$(machine_of first $WORKER)
	before=$(tables $WORKER)
	kubectl -n clusters delete machines.cluster.x-k8s.io "$machine" --wait=false
	within 15 "its successor waits for a server, as none is free" one_waits
	within 45 "the same server comes back, as another machine" another_machine first $WORKER "$machine"
	# shellcheck disable=SC2086
	within 15 "the nodes are Ready" nodes_ready first ${SERVERS[first]}
	# shellcheck disable=SC2086
	within 10 "Cluster API has the machines Ready" machines_ready first ${SERVERS[first]}
	[[ $(tables $WORKER) != "$before" ]] || fail "$(host $WORKER) has the partition table of the machine before"
	say "ok: it has another partition table: $(tables $WORKER | tr '\n' ' ')"
	within 10 "the workload runs there, and answers" answers first
}
one_waits() {
	kubectl -n clusters get meshimachines -o json | jq -e 'any(.items[]; any(.status.conditions[]?; .type == "HostClaimed" and .status == "False" and .reason == "NoHost"))' >/dev/null
}
another_machine() {
	local now
	now=$(machine_of "$1" "$2")
	[[ -n $now && $now != "$3" ]]
}

part_delete() {
	need_one
	local n file sum used
	used=${SERVERS[$name]}
	# A disk that somebody puts into a worker while the cluster runs.
	somebody_elses "$LATE"
	sum=$(sha256sum <"$LATE")
	plug "$name" $WORKER "$(jq -nc --arg file "$LATE" '{file: $file, serial: "LATE-0", bus: "virtio"}')"
	for n in $used; do control "$n"; done

	kubectl -n clusters delete clusters.cluster.x-k8s.io "$name" --wait=false
	within 60 "Cluster API has nothing of the cluster left" cluster_is_gone
	for n in $used; do within 60 "$(host "$n") is given back" given_back "$n"; done
	unset "SERVERS[$name]"
	given=1
	for n in $used; do
		say "$(host "$n"): $(kubectl get mhost "$(host "$n")" -o jsonpath='{.status.giveBack.message}')"
		for file in $(clusters_disks "$n"); do erased "$file"; done
		[[ $n == "$WORKER" ]] || within 5 "$(host "$n") is Available again" phase_is "$n" Available
	done
	check "the disk that is not the cluster's is as it was, byte for byte" same "$(sha256sum <"$LATE")" "$sum"
	within 5 "$(host $WORKER) is Pending: somebody has to look at that disk" phase_is $WORKER Pending
	curl -fsS -X POST "http://$HANDS/$WORKER/off"
	curl -fsS -X DELETE "http://$HANDS/$WORKER/disks/LATE-0"
	into_rescue $WORKER
}
# somebody_elses FILE: an ext4 with a file, which is not the cluster's.
somebody_elses() {
	rm -rf "$WORK/somebody-elses"
	mkdir "$WORK/somebody-elses"
	openssl rand -base64 3000000 >"$WORK/somebody-elses/file"
	truncate -s 1G "$1"
	mkfs.ext4 -q -L somebody -d "$WORK/somebody-elses" "$1"
}
cluster_is_gone() { [[ -z $(kubectl -n clusters get clusters.cluster.x-k8s.io,machines.cluster.x-k8s.io,meshimachines,meshiclusters -o name) ]]; }

# part_second: the files again, with another name and the Talos before.
part_second() {
	[[ -n $given ]] || part_delete
	the_files | sed -E "s/\bfirst\b/second/g; s/talos-$TALOS_MINOR/talos-$TALOS_MINOR_BEFORE/; s/(talosVersion: )v$TALOS_MINOR/\1v$TALOS_MINOR_BEFORE/; s/( version: )v[0-9.]+/\1$KUBERNETES_BEFORE/" >"$WORK/second.yaml"
	make_cluster second "$WORK/second.yaml"
	check "it runs the Talos before" same "$(node_says second $CONTROL_PLANE osImage)" "Talos ($TALOS_BEFORE)"
	upgrade_talos second $CONTROL_PLANE
	upgrade_talos second $WORKER
}

# one_worker CLUSTER [STEP]: the third server goes. At STEP of its give-back meshi
# is killed.
one_worker() {
	kubectl -n clusters annotate machines.cluster.x-k8s.io "$(machine_of "$1" $SPARE)" cluster.x-k8s.io/delete-machine=true
	kubectl -n clusters scale machinedeployment "$1-workers" --replicas 1
	[[ -z ${2:-} ]] || cut_at $SPARE give-back "$2"
	within 60 "$(host $SPARE) is given back" given_back $SPARE
	say "$(host $SPARE): $(kubectl get mhost "$(host $SPARE)" -o jsonpath='{.status.giveBack.message}')"
	SERVERS[$1]=${SERVERS[$1]/ $SPARE/}
	# shellcheck disable=SC2086
	within 10 "the others are the machines that are left" machines_ready "$1" ${SERVERS[$1]}
}

part_stop() {
	local name file
	need_one
	[[ " ${SERVERS[$name]} " != *" $SPARE "* ]] || one_worker "$name"
	two_workers "$name" run-installer
	control $SPARE
	one_worker "$name" erase
	for file in $(clusters_disks $SPARE); do erased "$file"; done
	within 5 "$(host $SPARE) is Available again" phase_is $SPARE Available
}

# part_half: on the third server the program that writes Talos's image to the disk is
# killed while it writes. Its cluster installs again by itself, on a disk that is
# half-written.
part_half() {
	local name
	need_one
	[[ " ${SERVERS[$name]} " != *" $SPARE "* ]] || one_worker "$name"
	kubectl label mhost "$(host $SPARE)" role=worker --overwrite
	kubectl -n clusters scale machinedeployment "$name-workers" --replicas 2
	within 30 "$(host $SPARE) is at the step run-installer of its install" step_is $SPARE install run-installer
	check "the program that writes Talos's image was killed while it wrote" writer_killed $SPARE
	within 10 "that install failed" same_installs $SPARE Failed
	say "$(kubectl get mhost "$(host $SPARE)" -o jsonpath='{.status.lastOperation.message}')"
	# (the next one begins a minute later)
	check "$(host $SPARE) still runs ump's rescue system" in_rescue $SPARE test -e /etc/ump-rescue-version
	check "its first disk is half-written: no partition table, and something else" half_written $SPARE
	two_workers "$name"
	check "the second install went through" same_installs $SPARE "Failed Succeeded"
}
# in_rescue NUMBER COMMAND...: runs in the rescue system of the server.
in_rescue() {
	local address=${ADDRESS[$1]}
	shift
	ssh -q -i "$WORK/account-key" -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "root@$address" "$@"
}
# writer_killed NUMBER: waits until the installer's dd writes an image, and kills it a
# second later.
writer_killed() {
	# shellcheck disable=SC2016 # it runs there
	in_rescue "$1" 'for i in $(seq 1500); do
		if pgrep -f "d[d] of=/dev/[a-z]* bs=4M" >/dev/null; then sleep 1; pkill -KILL -f "d[d] of=/dev/[a-z]* bs=4M"; exit; fi
		sleep 0.2
	done
	exit 1'
}
# same_installs NUMBER STATES: how the installs for the machine that has the server ended.
same_installs() {
	local machine
	machine=$(kubectl get mhost "$(host "$1")" -o jsonpath='{.spec.consumerRef.name}')
	same "$(kubectl get mhost "$(host "$1")" -o json | jq -r --arg by "machine:clusters/$machine" '[.status.history[] | select(.type == "Operation" and .action == "install" and .by == $by) | .state] | join(" ")')" "$2"
}
half_written() {
	local left
	left=$(left_on "$(clusters_disks "$1" | head -n 1)")
	say "it has $left bytes that are not zero"
	[[ -z $(tables "$1") ]] && ((left > 0))
}

# part_other: the system's disk of a worker gets another partition table and somebody's
# files, as after a restore, or an install in the provider's console.
part_other() {
	local name sums note file=$WORK/disks/spare-0
	need_one
	need_spare "$name"
	curl -fsS -X POST "http://$HANDS/$SPARE/off"
	somebody_elses "$WORK/somebody"
	disk spare-0 0 >/dev/null
	disk spare-0 12G >/dev/null
	printf 'label: gpt\n2048,2097152,L\n' | sfdisk -q "$file"
	dd if="$WORK/somebody" of="$file" bs=1M seek=1 conv=notrunc,sparse status=none
	sums=$(sums_of $SPARE)
	one_worker "$name"
	check "$(host $SPARE) is held" phase_is $SPARE Held
	note=$(held $SPARE)
	say "$note"
	check "the note says why" grep -qE '^GivenBack: .*there is something else on it than .* left.*: nothing was erased' <<<"$note"
	check "its disks are as they were, byte for byte" same "$(sums_of $SPARE)" "$sums"

	# Somebody looks at the server, empties its disks and releases it.
	curl -fsS -X POST "http://$HANDS/$SPARE/off"
	disk spare-0 0 >/dev/null
	disk spare-0 12G >/dev/null
	disk spare-1 0 >/dev/null
	disk spare-1 4G >/dev/null
	ask $SPARE release
	within 2 "$(host $SPARE) is released" released $SPARE
	into_rescue $SPARE
}
held() { kubectl get mhost "$(host "$1")" -o jsonpath='{.spec.hold.reason}: {.spec.hold.note}'; }
released() { [[ $(held "$1") == ": " ]]; }

part_keep() {
	local name machine starts before second
	need_one
	need_spare "$name"
	control $SPARE
	machine=$(machine_of "$name" $SPARE)
	before=$(tables $SPARE)
	second=$(sha256sum <"$WORK/disks/spare-1")
	starts=$(look $SPARE .starts)
	kubectl -n clusters patch meshimachines "$(kubectl -n clusters get machines.cluster.x-k8s.io "$machine" -o jsonpath='{.spec.infrastructureRef.name}')" --type merge -p '{"spec":{"disksOnReturn":"Keep"}}'
	one_worker "$name"
	check "$(host $SPARE) is held" phase_is $SPARE Held
	say "$(held $SPARE)"
	check "it is switched off, and was not started again" same "$(look $SPARE '.system + " " + (.starts | tostring)')" "off $starts"
	check "its partition tables are as they were" same "$(tables $SPARE)" "$before"
	check "its second disk is as it was, byte for byte" same "$(sha256sum <"$WORK/disks/spare-1")" "$second"
	control $SPARE
}

trap cleanup EXIT
trap 'echo "cluster-qemu: line $LINENO ended with $?" >&2' ERR
the_network
the_rescue_system
the_servers
the_talos
the_management_cluster
the_meshi
for part in "${parts[@]}"; do
	step "part $part"
	"part_$part"
done
step "the parts ${parts[*]} went through"
