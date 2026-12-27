#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# After meshi is removed (deb postrm, rpm %postun), and not after an
# upgrade. Nothing here deletes a database, also not apt purge: only who
# knows that no server is missed may.
set -e
case "$1" in
remove | purge | 0) ;;
*) exit 0 ;;
esac
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
fi
rmdir /var/lib/meshi 2>/dev/null || true # when there is nothing in it
if [ -e /var/lib/meshi/meshi.key ] && [ ! -e /var/lib/meshi/meshi.db ]; then
	cat <<'TEXT'

meshi is removed. The key of its database on a PostgreSQL server stays in
/var/lib/meshi, unless /etc/meshi/meshi.env named another place. Nobody can read
the credentials in that database without the key.
  Delete it only when another machine with a meshi or a copy of yours has it:
  sudo rm -r /var/lib/meshi
TEXT
elif [ -d /var/lib/meshi ]; then
	cat <<'TEXT'

meshi is removed. Its database stays in /var/lib/meshi, with everything that
belongs to it, such as its key, unless /etc/meshi/meshi.env named another place.
  Delete them for good:  sudo rm -r /var/lib/meshi
TEXT
fi
