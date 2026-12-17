#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Before meshi is unpacked (deb preinst, rpm %pre): its user and group,
# whom the settings file and the database belong to. systemd has the same
# user in /usr/lib/sysusers.d/meshi.conf, but makes it after the unpacking
# or not at all.
set -e
case "$1" in
install | upgrade | [0-9]*) ;;
*) exit 0 ;;
esac
# A user of that name who can sign in is somebody's, such as the login for
# meshi's inspections, and would own the database, its key and the tokens.
# An upgrade does not look: it must not fail for the shell that an operator
# has given to the service's user.
if [ "$1" = install ] || [ "$1" = 1 ]; then
	user=$(getent passwd meshi || true) # which ends with the home directory and the shell
	case $user in
	'' | */nologin | */false) ;;
	*)
		home=${user%:*}
		cat >&2 <<TEXT

meshi is not installed: this machine has a user meshi who can sign in, with
the home directory ${home##*:} and the shell ${user##*:}.
The service needs that name for a user of its own, as whoever is the user
meshi can read every credential that meshi keeps. Give the other one a new
name, and write it where the old one is in use, such as in the accounts of
a meshi that inspects this machine. Then install meshi again:
  sudo usermod --login meshi-inspect meshi
  sudo groupmod --new-name meshi-inspect meshi
TEXT
		exit 1
		;;
	esac
fi
getent group meshi >/dev/null || groupadd --system meshi
getent passwd meshi >/dev/null || useradd --system --gid meshi --home-dir /var/lib/meshi --no-create-home \
	--shell /usr/sbin/nologin --comment meshi meshi
