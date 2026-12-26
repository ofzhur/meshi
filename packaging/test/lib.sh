# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# What files.sh and service.sh share. It runs in a container, as root, in
# the shell of the distribution.

set -u
cd /

# ok WHAT COMMAND... runs a command that must succeed.
ok() {
	what=$1
	shift
	if ! out=$("$@" 2>&1); then
		printf '%s\n' "$out" | tail -n 30
		echo "  FAILED: $what"
		if [ -d /run/systemd/system ]; then journalctl -u meshi -n 30 --no-pager; else tail -n 30 /root/meshi.log; fi
		exit 1
	fi
	echo "  ok: $what"
}

# soon COMMAND... waits until a command succeeds.
soon() {
	for _ in $(seq 120); do
		if "$@"; then return 0; fi
		sleep 1
	done
	echo "after two minutes it still fails: $*"
	return 1
}

if command -v apt-get >/dev/null; then
	format=deb licences=/usr/share/doc/meshi
	export DEBIAN_FRONTEND=noninteractive
	put_in() { apt-get install -y -q "$1"; }
	put_back() { apt-get install -y -q --allow-downgrades "$@"; }
	take_out() { apt-get remove -y -q meshi; }
	before() { dpkg --compare-versions "$1" lt "$2"; }
else
	format=rpm licences=/usr/share/licenses/meshi
	put_in() { dnf -y --disablerepo='*' install "$1"; }
	put_back() { dnf -y --disablerepo='*' downgrade "$1"; }
	take_out() { dnf -y --disablerepo='*' remove meshi; }
	before() { [ "$(rpm --eval "%{lua:print(rpm.vercmp('$1','$2'))}")" = -1 ]; }
fi
old=$(ls /pkg/old/*."$format")
new=$(ls /pkg/new/*."$format")

# is MODE OWNER GROUP FILE
is() {
	got=$(stat -c '%a %U %G' "$4") || return 1
	[ "$got" = "$1 $2 $3" ] || {
		echo "$4 is $got, and not $1 $2 $3"
		return 1
	}
}

# says WORDS COMMAND... runs a command that must say WORDS, whether it
# succeeds or not.
says() {
	words=$1
	shift
	said=$("$@" 2>&1)
	case $said in *"$words"*) return 0 ;; esac
	printf '%s\nlacks: %s\n' "$said" "$words"
	return 1
}

# refused WORDS COMMAND... runs a command that must fail and say WORDS.
refused() {
	words=$1
	shift
	if said=$("$@" 2>&1); then
		printf '%s\nIt should have failed.\n' "$said"
		return 1
	fi
	case $said in *"$words"*) return 0 ;; esac
	printf '%s\nlacks: %s\n' "$said" "$words"
	return 1
}

installed() {
	is 755 root root /usr/bin/meshi &&
		is 644 root root /usr/lib/systemd/system/meshi.service &&
		is 644 root root /usr/lib/systemd/system-preset/90-meshi.preset &&
		is 644 root root /usr/lib/sysusers.d/meshi.conf &&
		is 755 root root /etc/meshi &&
		is 640 root meshi /etc/meshi/meshi.env &&
		is 700 meshi meshi /var/lib/meshi &&
		grep -q 'Apache License' "$licences/LICENSE" &&
		grep -q SecLists "$licences/THIRD_PARTY_NOTICES.md" &&
		all_licences
}

# all_licences: each kind of part that the binary has is there, as Go, its
# modules, the UI's packages and the styles.
all_licences() {
	for part in 'Go go1' 'modernc.org/sqlite ' 'react ' 'tailwindcss '; do
		grep -q "^$part" "$licences/THIRD_PARTY_LICENSES" || { echo "THIRD_PARTY_LICENSES lacks '$part'"; return 1; }
	done
}

# system_user: no person's, without a shell.
system_user() {
	getent passwd meshi | grep -E '^meshi:[^:]*:[1-9][0-9]{0,2}:[^:]*:[^:]*:/var/lib/meshi:/usr/sbin/nologin$' ||
		{ getent passwd meshi; return 1; }
}

# first_install: the last lines say what to do next.
first_install() {
	put_in "$old" >/root/out 2>&1 || { cat /root/out; return 1; }
	for line in "sudo systemctl enable --now meshi" "sudo meshi user initial-password" "http://127.0.0.1:8080" "sudo meshi token rotate admin"; do
		grep -F "$line" /root/out || { cat /root/out; return 1; }
	done
}

version() { [ "$(meshi version)" = "$1" ] || { meshi version; return 1; }; }

ready() { curl -fsS -m 5 -o /dev/null http://127.0.0.1:8081/readyz; }

# ready_for_all: the port of the UI says it too, to whoever asks.
ready_for_all() { [ "$(curl -fsS -m 5 http://127.0.0.1:8080/readyz)" = ok ]; }

# the_ui: its page, and a script that this loads.
the_ui() {
	curl -fsS -m 20 http://127.0.0.1:8080/ >/root/index.html || return 1
	script=$(sed -n 's|.*src="/*\(assets/[^"]*\.js\)".*|\1|p' /root/index.html | head -n 1)
	[ -n "$script" ] || { cat /root/index.html; return 1; }
	size=$(curl -fsS -m 20 "http://127.0.0.1:8080/$script" | wc -c)
	[ "$size" -gt 10000 ] || { echo "$script has $size bytes"; return 1; }
}

# signs_in STEPS signs admin in as a browser on this machine does, and the
# sign-in has these steps after the password. The administrator's rights are
# there after it. The first time it reads the one-time password.
own="sentence 1 of the test"
signs_in() {
	/pkg/signin -state /root/admin.json -own "$own" -get /api/v1/users >/root/out 2>&1 &&
		[ "$(head -n 1 /root/out)" = "steps: $1" ] && grep -q '"name":"admin".*"role":"user-admin"' /root/out || { cat /root/out; return 1; }
}
signs_in_first() { sudo meshi user initial-password >/root/first-password && signs_in "$1" </root/first-password; }

no_tokens() { [ ! -e /var/lib/meshi/tokens ] || { ls -l /var/lib/meshi/tokens; return 1; }; }

# no_secret: the first password, the app's secret and the person's password
# are not in what meshi has written so far.
no_secret() {
	[ -s /root/first-password ] && [ -s /root/admin.json ] || { echo "there is nothing to look for"; return 1; }
	seed=$(sed -n 's/.*"seed":"\([A-Z2-7]*\)".*/\1/p' /root/admin.json)
	[ ${#seed} -ge 32 ] || { echo "the app has no secret"; return 1; }
	for secret in "$(cat /root/first-password)" "$own" "$seed"; do
		! "$@" 2>&1 | grep -qF -- "$secret" || { echo "a secret is in the log"; return 1; }
	done
}

# token_for_scripts: with people, meshi has none before somebody asks for it.
token_for_scripts() {
	refused "People sign in with accounts of their own here" meshi token show admin || return 1
	refused "'meshi token rotate admin' makes a token" meshi token show admin || return 1
	says "without a password and a second factor" meshi token rotate admin && [ ! -e /var/lib/meshi/tokens/viewer ]
}
has_access() { api GET info >/dev/null 2>&1; }

# api METHOD PATH [BODY]
api() {
	curl -fsS -m 20 -X "$1" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' ${3:+-d "$3"} "http://127.0.0.1:8080/api/v1/$2"
}

# The account is paused, so meshi asks no ISP about it.
add_account() {
	api POST accounts '{"name":"robot-main","type":"hetzner-robot","paused":true,"credentials":{"login":"#ws+example","password":"example-password"}}'
}
has_account() { says '"robot-main"' api GET accounts; }

# the_files of a database that was in use.
the_files() {
	is 700 meshi meshi /var/lib/meshi && is 600 meshi meshi /var/lib/meshi/meshi.db && is 600 meshi meshi /var/lib/meshi/meshi.db.key &&
		is 700 meshi meshi /var/lib/meshi/tokens && is 600 meshi meshi /var/lib/meshi/tokens/admin
}

# removed: the program is gone, and not what it kept. The message says
# where that is.
removed() {
	take_out >/root/out 2>&1 || { cat /root/out; return 1; }
	[ ! -e /usr/bin/meshi ] && [ ! -e /usr/lib/systemd/system/meshi.service ] || { echo "it is still there"; return 1; }
	grep -F 'sudo rm -r /var/lib/meshi' /root/out || { cat /root/out; return 1; }
	the_files
}

# purged: the settings are gone too, and still not what meshi kept.
purged() {
	apt-get purge -y -q meshi >/root/out 2>&1 || { cat /root/out; return 1; }
	[ ! -e /etc/meshi/meshi.env ] || { echo "the settings are still there"; return 1; }
	grep -F 'sudo rm -r /var/lib/meshi' /root/out || { cat /root/out; return 1; }
	the_files
}

# in_order: each version of /pkg/versions comes before the next one.
in_order() {
	last=
	while read -r v; do
		[ -z "$last" ] || before "$last" "$v" || { echo "$last does not come before $v"; return 1; }
		last=$v
	done </pkg/versions
}
