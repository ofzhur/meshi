#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# After meshi is installed or upgraded (deb postinst, rpm %post). A meshi
# that runs is started again with the new version. A stopped one stays
# stopped, and nothing is enabled.
set -e
case "$1" in
configure | [0-9]*) ;;
*) exit 0 ;; # deb: an upgrade or a removal that was undone
esac
# The service would make it too, but a command can come before its start,
# such as meshi database restore.
if [ ! -e /var/lib/meshi ] && [ ! -L /var/lib/meshi ]; then
	install -d -o meshi -g meshi -m 0700 /var/lib/meshi
fi
# on_server: the settings name a database on a PostgreSQL server.
on_server() { grep -Eqs '^[[:space:]]*MESHI_(DATABASE|ARGS)=.*postgres(ql)?://' /etc/meshi/meshi.env; }
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
	job=try-restart
	if on_server; then
		# An older meshi ends, tries again and gives up when a newer one, on
		# another machine, has brought their database up to date. It was meant to
		# run, and its last tries do not count for this one.
		if systemctl is-failed -q meshi.service; then job=start; fi
		systemctl reset-failed meshi.service || true
	fi
	if ! systemctl "$job" meshi.service; then
		echo "meshi did not start again: sudo journalctl -u meshi says why." >&2
		exit 0
	fi
	if systemctl is-active -q meshi.service; then
		exit 0
	fi
fi
if [ -e /var/lib/meshi/meshi.db ] || on_server; then
	cat <<'TEXT'

meshi is installed, and does not run. Its database is there already, so people
sign in as before.
  Start it, now and at every boot:  sudo systemctl enable --now meshi
TEXT
	exit 0
fi
cat <<'TEXT'

meshi is installed, and does not run yet.
  Start it, now and at every boot:  sudo systemctl enable --now meshi
  Show the one-time password:       sudo meshi user initial-password
  Sign in with it as admin:         http://127.0.0.1:8080, on this machine
The first sign-in asks for an app on your phone that shows codes, and for a
password of your own. A script needs a token: sudo meshi token rotate admin
TEXT
