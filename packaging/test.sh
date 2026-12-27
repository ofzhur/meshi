#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Tests the deb and rpm packages in containers (make package-test).
#
# It builds two versions of this tree, a pre-release and its release, so
# that the upgrade from one to the other also shows that the first sorts
# before the second. Then:
#
#   packaging/test/files.sh    in a container of every distribution, without
#                              systemd: what the package installs, an upgrade
#                              with data in the database, removal and purge
#   packaging/test/service.sh  in containers that run systemd: the service's
#                              life, from its first start to its removal
#   packaging/test/postgres.sh on four machines with systemd: two meshis on one
#                              PostgreSQL server, as docs/install.md has it line
#                              by line, with a balancer, a restore, an update, a new
#                              key and a lost one
#
#   PACKAGE_TEST_IMAGES="debian:13" SERVICE_TEST_IMAGES="" POSTGRES_TEST_IMAGES="" packaging/test.sh
#
# The packages are for the architecture that Docker runs. The containers
# have no network, or one that leads nowhere, so nothing in them reaches an ISP. The image that each
# one needs is built first, and removed at the end with the container.

set -euo pipefail
cd "$(dirname "$0")/.."

read -ra files_images <<<"${PACKAGE_TEST_IMAGES-debian:13}"
read -ra service_images <<<"${SERVICE_TEST_IMAGES-debian:13}"
read -ra postgres_images <<<"${POSTGRES_TEST_IMAGES-debian:13}"
: "${NFPM_VERSION:?the version of nfpm, as make package-test has it}"

case $(docker version --format '{{.Server.Arch}}') in
amd64) arch=amd64 ;;
arm64) arch=arm64 ;;
*)
	echo "packaging/test.sh: there are no packages for the architecture that docker runs" >&2
	exit 1
	;;
esac

prefix=meshi-package-test-$$
work=$(mktemp -d)
made=()
cleanup() {
	for name in ${made[@]+"${made[@]}"}; do
		docker rm -f "$name" >/dev/null 2>&1 || true
		docker rmi -f "$name" >/dev/null 2>&1 || true
	done
	rm -rf "$work"
}
trap cleanup EXIT

old=v0.0.1-rc.1
new=v0.0.1
for v in "$old" "$new"; do
	echo "==> building $v for $arch"
	go run ./packaging -packages -version "$v" -arch "$arch" -nfpm-version "$NFPM_VERSION" -out "$work/$v" >"$work/log" 2>&1 || {
		cat "$work/log"
		exit 1
	}
done
mv "$work/$old" "$work/old"
mv "$work/$new" "$work/new"
# What signs a person in there, with a password and an app of its own.
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o "$work/signin" ./hack/signin
# The order of versions, each as the packages have it, for dpkg and rpm.
go run ./packaging -show-versions v0.0.1-rc.1 v0.0.1-rc.1-3-gabc1234 v0.0.1-rc.2 v0.0.1-rc.10 v0.0.1 v0.0.1-2-gabc1234 v0.0.1-10-g0123456 v0.0.2-rc.1 v0.0.2 >"$work/versions"
chmod -R a+rX "$work"

# image NAME FROM PACKAGES... builds an image with these packages more.
# Ubuntu's image has dpkg leave out /usr/share/doc, as no machine does.
image() {
	local name=$1 from=$2
	shift 2
	made+=("$name")
	docker build -q -t "$name" - >/dev/null <<DOCKERFILE
FROM $from
RUN rm -f /etc/dpkg/dpkg.cfg.d/excludes; \
	if command -v apt-get; then \
		apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $*; \
	else \
		dnf -y -q install $*; \
	fi
DOCKERFILE
}

# curl is there already in the images of Fedora and Rocky, in a smaller
# package that does not go with the full one.
tools() { case $1 in *debian* | *ubuntu*) echo "curl sudo" ;; *) echo "sudo util-linux" ;; esac; }

mounts=(-v "$work:/pkg:ro" -v "$PWD/packaging/test:/test:ro")
for from in ${files_images[@]+"${files_images[@]}"}; do
	echo "==> $from"
	name=$prefix-files-${from//[^a-z0-9]/-}
	# shellcheck disable=SC2046 # words
	image "$name" "$from" $(tools "$from")
	docker run --rm --name "$name" --hostname localhost --network none "${mounts[@]}" "$name" sh /test/files.sh
done
for from in ${service_images[@]+"${service_images[@]}"}; do
	echo "==> $from with systemd"
	name=$prefix-service-${from//[^a-z0-9]/-}
	case $from in *debian* | *ubuntu*) init="systemd systemd-sysv" ;; *) init=systemd ;; esac
	# shellcheck disable=SC2046 # words
	image "$name" "$from" $(tools "$from") $init
	docker run -d --name "$name" --hostname localhost --network none --privileged --cgroupns=private \
		--tmpfs /run --tmpfs /run/lock -e container=docker "${mounts[@]}" "$name" /sbin/init >/dev/null
	docker exec "$name" sh /test/service.sh
done
for from in ${postgres_images[@]+"${postgres_images[@]}"}; do
	echo "==> two of $from with a PostgreSQL server"
	name=$prefix-postgres-${from//[^a-z0-9]/-}
	# shellcheck disable=SC2046 # words
	image "$name" "$from" $(tools "$from") systemd systemd-sysv postgresql haproxy openssl ca-certificates iproute2
	packaging/test/postgres.sh "$name" "$name" "$work"
done
echo "==> the packages passed"
