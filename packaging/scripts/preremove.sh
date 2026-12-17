#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Before meshi is removed (deb prerm, rpm %preun), and not before an
# upgrade: the service stops, and is not enabled any more.
set -e
case "$1" in
remove | 0) ;;
*) exit 0 ;;
esac
if [ -d /run/systemd/system ]; then
	systemctl stop meshi.service || true
fi
if command -v systemctl >/dev/null 2>&1; then
	systemctl --no-reload disable meshi.service >/dev/null 2>&1 || true
fi
