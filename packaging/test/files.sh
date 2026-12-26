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
ok "admin signs in with the one-time password, an app and a password of their own" signs_in_first "mfa-enrollment password-change"
ok "there are no shared tokens" no_tokens
ok "until a script needs one" token_for_scripts
token=$(meshi token show admin)
ok "which works then" soon has_access
ok "an account, with the token that root sees" add_account
ok "no secret in the log" no_secret cat /root/meshi.log
stop
ok "stopped: root learns which user can see the first password too" says "sudo -u meshi" meshi user initial-password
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
ok "admin signs in with the same app" signs_in mfa
ok "the account is still there" has_account
stop
ok "remove, which keeps the database and says where it is" removed
ok "install it again" put_in "$new"
start
ok "the account is still there" has_account
stop
[ "$format" = deb ] || exit 0
ok "purge, which keeps the database too" purged

# The settings have changed here and in the new package, as in the update from
# v0.1.0-rc.5. dnf puts the new file beside the other one. apt asks, and in a
# script nobody answers: the commands of docs/install.md for that.
other_settings() {
	dpkg-deb -R "$new" /root/other && echo "# one more example" >>/root/other/etc/meshi/meshi.env && dpkg-deb -b /root/other /root/other.deb
}
ok "a package with other settings" other_settings
ok "install $(basename "$old") again" put_in "$old"
echo "# a line of the operator" >>/etc/meshi/meshi.env
half_way() {
	refused "end of file on stdin at conffile prompt" put_in /root/other.deb && [ "$(dpkg-query -W -f '${db:Status-Status}' meshi)" != installed ]
}
ok "an update in a script stops at the question which settings to take" half_way
kept() {
	[ "$(dpkg-query -W -f '${db:Status-Status}' meshi)" = installed ] && version v0.0.1 && installed &&
		grep -x '# a line of the operator' /etc/meshi/meshi.env && ! grep 'one more example' /etc/meshi/meshi.env
}
ends_it() { sudo dpkg --force-confold --configure -a && kept; }
ok "one command ends it, and keeps the settings" ends_it
again() { put_back "$old" -o Dpkg::Options::=--force-confold; }
ok "back to $(basename "$old")" again
no_question() { sudo apt-get install -y -o Dpkg::Options::=--force-confold /root/other.deb && kept; }
ok "the update with an option that keeps the settings" no_question
