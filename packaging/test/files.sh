# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# The packages in a container without systemd (packaging/test.sh): what they
# install and leave. meshi runs by hand here, as the service's user and with
# its settings.

. /test/lib.sh

start() {
	# shellcheck disable=SC2016 # for the other shell
	setpriv --reuid meshi --regid meshi --init-groups sh -c 'set -a; . /etc/meshi/meshi.env; exec /usr/bin/meshi $MESHI_ARGS --ump-storage=http://127.0.0.1:9' >>/root/meshi.log 2>&1 &
	pid=$!
	ok "meshi starts" soon ready
}
stop() {
	kill "$pid"
	wait "$pid"
	ok "meshi stops" [ $? = 0 ]
}

ok "a pre-release comes before its release, and a build after its tag" in_order
# name_taken: somebody signs in as a user meshi, such as a meshi elsewhere
# for its inspections. The commands of the message make way for the service's.
name_taken() {
	useradd -m -s /bin/sh meshi && refused "this machine has a user meshi who can sign in" put_in "$old" || return 1
	for line in "the home directory /home/meshi and the shell /bin/sh." "sudo usermod --login meshi-inspect meshi" "sudo groupmod --new-name meshi-inspect meshi"; do
		case $said in *"$line"*) ;; *) printf '%s\nlacks: %s\n' "$said" "$line"; return 1 ;; esac
	done
	[ ! -e /usr/bin/meshi ] && [ ! -e /var/lib/meshi ] && [ ! -e /etc/meshi ] || { echo "a part of it is there"; return 1; }
	sudo usermod --login meshi-inspect meshi && sudo groupmod --new-name meshi-inspect meshi
}
ok "a person's user meshi: nothing is installed, and the message says what to do" name_taken
ok "install $(basename "$old"), and the last lines say how to go on" first_install
ok "the files with their rights, and the empty directory for the database" installed
ok "the user meshi" system_user
ok "meshi version" version v0.0.1-rc.1

start
ok "the UI" the_ui
token=$(meshi token show admin)
ok "an account, with the token that root sees" add_account
stop
ok "stopped: root learns which user can use the commands" says "sudo -u meshi" meshi token show admin
ok "stopped: that user can" [ "$(sudo -u meshi meshi token show admin)" = "$token" ]
ok "another user learns that it needs sudo" says "run this command with sudo" sudo -u nobody meshi token show admin
# led_away: who has taken the service over has its names lead to files of
# root's, and waits for root to run a command.
led_away() {
	echo important >/etc/important.conf && chmod 600 /etc/important.conf || return 1
	# shellcheck disable=SC2016 # for the other shell
	sudo -u meshi sh -c 'cd "$1" && mv meshi.db db && mv tokens/admin tokens/a && ln -s /etc/important.conf meshi.db && ln -s /etc/important.conf tokens/admin' sh /var/lib/meshi || return 1
	refused "belongs to the user meshi" meshi token rotate admin --yes || return 1
	sudo -u meshi sh -c 'cd "$1" && mv -f db meshi.db && mv -f tokens/a tokens/admin' sh /var/lib/meshi || return 1
	# The same with a database that is root's, in a directory that is not.
	touch /var/lib/meshi/root.db && refused "/var/lib/meshi belongs to the user meshi, who can put another file in its place" meshi token rotate admin --yes --database sqlite:/var/lib/meshi/root.db &&
		rm /var/lib/meshi/root.db && [ "$(cat /etc/important.conf)" = important ] && [ ! -e /etc/important.conf.lock ] && the_files
}
ok "stopped: root follows no link of that user's to a file of its own" led_away
# led_away_by_group: the same where everything is root's, but the user may
# write in the directory.
led_away_by_group() {
	mkdir /srv/meshi && chgrp meshi /srv/meshi && chmod 770 /srv/meshi && touch /srv/meshi/meshi.db && mkdir -m 700 /srv/meshi/tokens || return 1
	# shellcheck disable=SC2016 # for the other shell
	sudo -u meshi sh -c 'cd "$1" && mv tokens t && mkdir tokens && ln -s /etc/important.conf tokens/admin' sh /srv/meshi || return 1
	refused "/srv/meshi has the mode 0770, so other users can put another file in its place" meshi token rotate admin --yes --database sqlite:/srv/meshi/meshi.db &&
		[ "$(cat /etc/important.conf)" = important ]
}
ok "stopped: nor where it may write in a directory of root's" led_away_by_group
# A database that only root can touch is root's to use.
roots_own() {
	mkdir -m 700 /root/meshi || return 1
	meshi --database sqlite:/root/meshi/meshi.db --ump-storage=http://127.0.0.1:9 >>/root/meshi.log 2>&1 &
	soon ready && kill $! && wait $! && meshi token rotate admin --yes --database sqlite:/root/meshi/meshi.db
}
ok "stopped: a database of root's own" roots_own
# elsewhere_led_away: the tokens of that database are with the other user.
elsewhere_led_away() {
	install -d -o meshi -g meshi -m 700 /srv/tokens && sudo -u meshi ln -s /etc/important.conf /srv/tokens/admin || return 1
	refused "/srv/tokens belongs to the user meshi, who can put another file in its place" \
		meshi token rotate admin --yes --database sqlite:/root/meshi/meshi.db --tokens-dir /srv/tokens &&
		[ "$(cat /etc/important.conf)" = important ] && meshi database check --database sqlite:/root/meshi/meshi.db --tokens-dir /srv/tokens
}
ok "stopped: but not with tokens that are another user's, except where they do not matter" elsewhere_led_away

echo "# a line of the operator" >>/etc/meshi/meshi.env
upgraded() { put_in "$new" && version v0.0.1 && tail -n 1 /etc/meshi/meshi.env | grep 'a line of the operator' && installed && the_files; }
usermod --shell /bin/sh meshi # as an operator may, and is no reason to refuse an upgrade
ok "upgrade to $(basename "$new"), which keeps the settings and the database" upgraded
usermod --shell /usr/sbin/nologin meshi
start
ok "the account is still there" has_account
stop
ok "remove, which keeps the database and says where it is" removed
ok "install it again" put_in "$new"
start
ok "the account is still there" has_account
stop
[ "$format" = rpm ] || ok "purge, which keeps the database too" purged
