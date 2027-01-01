# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# The stand-in for the provider's rescue system of hack/cluster-qemu.sh: a
# Debian that runs from memory alone, with an SSH server. It is no container
# that runs: the script makes a kernel and an initrd of it, and qemurobot puts the
# keys, the host keys and the network of a server beside it at every start.
FROM debian:13@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c
RUN apt-get update -qq && \
	DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
		linux-image-amd64 systemd systemd-sysv udev kmod dbus openssh-server iproute2 curl ca-certificates procps \
		lvm2 mdadm smartmontools dmidecode >/dev/null
RUN systemctl enable systemd-networkd ssh && \
	rm -rf /etc/ssh/ssh_host_* /etc/initrd-release /usr/share/doc /usr/share/man /usr/share/locale /var/cache/apt /var/lib/apt/lists && \
	: >/etc/fstab && echo 0123456789abcdef0123456789abcdef >/etc/machine-id
