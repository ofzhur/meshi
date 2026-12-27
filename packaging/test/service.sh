# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# The service in a container that runs systemd (packaging/test.sh), with the
# commands of docs/install.md as they stand there.

. /test/lib.sh

state() { systemctl show -P "$1" meshi; }
active() { [ "$(state ActiveState)" = active ]; }
main_pid() { state MainPID; }
enabled() { systemctl is-enabled -q meshi; }
settings() { sed -i "s|^MESHI_ARGS=.*|MESHI_ARGS=$*|" /etc/meshi/meshi.env; }
runs_version() { says "\"version\":\"$1\"" api GET info; }

systemctl is-system-running --wait >/dev/null 2>&1
ok "install $(basename "$old"), and the last lines say how to go on" first_install
ok "the files with their rights" installed
ok "systemd finds nothing wrong with the unit" systemd-analyze verify meshi.service
idle() { ! active && ! enabled && systemctl preset meshi && ! enabled; }
ok "nothing has started, and the preset keeps it so" idle

# There is no storage to reach here.
settings --ump-storage=http://127.0.0.1:9
at_once() { sudo systemctl enable --now meshi && signs_in_first "mfa-enrollment password-change"; }
ok "the first start, and right after it admin signs in with the one-time password, an app and a password of their own" at_once
ok "there are no shared tokens" no_tokens
ok "until a script needs one" token_for_scripts
token=$(sudo meshi token show admin)
ok "which works then" soon has_access
ok "the journal says where the one-time password is" says "sign in as admin with the one-time password, which is in the database" journalctl -u meshi --no-pager
ok "no secret in the journal" no_secret journalctl --no-pager
ok "/readyz" ready
ok "/readyz on the port of the UI" ready_for_all
ok "a start may take five minutes" [ "$(state TimeoutStartUSec)" = 5min ]
ok "the UI" the_ui
ok "a request with the token" says '"role":"admin"' api GET info
ok "an account" add_account
ok "the database's files" the_files
as_user() { [ "$(stat -c %U "/proc/$(main_pid)")" = meshi ]; }
ok "it runs as the user meshi" as_user
echo "  systemd-analyze security: $(systemd-analyze security --no-pager meshi.service 2>/dev/null | sed -n 's/.*Overall exposure level for .*: //p')"
ok "another user learns that it needs sudo" says "run this command with sudo" sudo -u nobody meshi token show admin
backed_up() {
	sudo install -d -o meshi -g meshi -m 0700 /var/backups/meshi &&
		sudo -u meshi meshi database backup /var/backups/meshi/meshi-2026-12-17.db &&
		is 600 meshi meshi /var/backups/meshi/meshi-2026-12-17.db
}
ok "a backup while it runs" backed_up

ok "stop" sudo systemctl stop meshi
ok "it ended well" [ "$(state Result) $(state ExecMainStatus)" = "success 0" ]
ok "stopped: root learns which user can use the commands" says "sudo -u meshi" sudo meshi token show admin
ok "stopped: that user can" [ "$(sudo -u meshi meshi token show admin)" = "$token" ]
stays_stopped() { put_in "$new" && version v0.0.1 && ! active && enabled; }
ok "upgrade to $(basename "$new"): a stopped meshi stays stopped" stays_stopped
went_back() { put_back "$old" && version v0.0.1-rc.1 && ! active; }
ok "back to $(basename "$old")" went_back

ok "start" sudo systemctl start meshi
before_upgrade=$(main_pid)
ok "upgrade to $(basename "$new")" put_in "$new"
ok "a meshi that ran runs again, with the new version" runs_version v0.0.1
ok "it is another process" [ "$(main_pid)" != "$before_upgrade" ]
ok "the account is still there" has_account

ok "delete the account" api DELETE accounts/default/robot-main
no_account() { ! has_account >/dev/null; }
ok "it is gone" soon no_account
restored() {
	sudo systemctl stop meshi &&
		sudo -u meshi meshi database restore /var/backups/meshi/meshi-2026-12-17.db --yes &&
		sudo systemctl start meshi
}
ok "the backup in the place of the database" restored
ok "the account is there again" has_account

crashed=$(main_pid)
kill -KILL "$crashed"
again() { active && [ "$(main_pid)" != "$crashed" ] && ready; }
ok "a meshi that is killed starts again" soon again
ok "the account is still there" has_account

# The values of --sign-in, in the line that meshi.env has as a comment.
sign_in() {
	settings --ump-storage=http://127.0.0.1:9 "$@" && systemctl reset-failed meshi && systemctl restart meshi
}
# journal is what this start of meshi has written.
journal() { journalctl "_SYSTEMD_INVOCATION_ID=$(state InvocationID)" --no-pager; }
ok "meshi.env has that line" grep -x '#MESHI_ARGS=--sign-in=password' /etc/meshi/meshi.env
ok "admin signs in with the same app" signs_in mfa
ok "--sign-in=password" sign_in --sign-in=password
ok "the journal warns of it" says "WARNING: no second factor: with --sign-in=password" journal
ok "who has an app is asked for its code all the same" signs_in mfa
without_app() {
	sudo meshi user reset-password admin --reset-mfa --reason "a test" --yes >/root/first-password && rm /root/admin.json &&
		own="sentence 2 of the test" && signs_in password-change </root/first-password
}
ok "without the app, a password and one of their own" without_app
ok "from then on the password is enough" signs_in ""
ok "without that line" sign_in
ok "the next sign-in sets up an app" signs_in mfa-enrollment
ok "--sign-in=token" sign_in --sign-in=token
nobody_signs_in() { ! signs_in mfa; }
ok "nobody signs in with an account" nobody_signs_in
ok "the token works" has_account
ok "without that line" sign_in
ok "admin is there as before" signs_in mfa
ok "the token works on" has_account

# A database from a meshi that did not know --sign-in, as this one, which
# notes nothing where another flag says how people sign in.
from_before() {
	systemctl stop meshi && mv /var/lib/meshi /var/lib/meshi.people && sign_in --auth-mode=none && systemctl stop meshi && no_tokens &&
		echo "nobody has named this file" >/etc/meshi/auth.yaml && sign_in
}
ok "an installation from before, with an auth.yaml that no flag names" from_before
people=$token
token=$(sudo meshi token show admin)
ok "it has its tokens" has_access
ok "and no account" refused "people sign in with the shared tokens here" sudo meshi user initial-password
not_a_word() { journal | grep "meshi is ready" && ! journal | grep -i "second factor"; }
ok "and the journal says nothing of a second factor" not_a_word
over() { sign_in --sign-in=two-factor && mv /root/admin.json /root/people.json && signs_in_first "mfa-enrollment password-change" && has_access; }
ok "with --sign-in=two-factor it goes over to people, and the token works on" over
ok "without that line" sign_in
ok "that stays" signs_in mfa
back_again() {
	systemctl stop meshi && rm -r /var/lib/meshi && mv /var/lib/meshi.people /var/lib/meshi && mv /root/people.json /root/admin.json &&
		rm /etc/meshi/auth.yaml && sign_in
}
ok "the first database again" back_again
token=$people
ok "with its own token" has_account

systemctl reset-failed meshi # the starts until now count too
settings --no-such-flag
fails() { ! systemctl restart meshi; }
ok "a wrong flag: the start fails" fails
gave_up() { [ "$(state ActiveState)" = failed ]; }
ok "and systemd gives up soon" soon gave_up
ok "the log has the reason" says "no-such-flag" journalctl -u meshi --no-pager

# Another program has the port of the metrics, which is the last that meshi
# listens on: here a second meshi.
settings --ump-storage=http://127.0.0.1:9
systemctl reset-failed meshi
port_taken() {
	mkdir -m 700 /root/other || return 1
	meshi --database sqlite:/root/other/meshi.db --ump-storage=http://127.0.0.1:9 --api-bind-address=127.0.0.1:9080 \
		--health-probe-bind-address=127.0.0.1:9081 >/root/other/log 2>&1 &
	other=$!
	soon curl -fsS -m 5 -o /dev/null http://127.0.0.1:9081/readyz && fails && systemctl stop meshi && kill "$other" && wait "$other"
}
ok "a port that another program has: the start fails" port_taken
ok "and the log names it" says "127.0.0.1:8082: bind: address already in use" journalctl -u meshi --no-pager

cat >/etc/meshi/auth.yaml <<'YAML'
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: http://127.0.0.1:8080
local:
  enabled: true
  bootstrap: {username: admin}
YAML
settings --ump-storage=http://127.0.0.1:9 --auth-config=/etc/meshi/auth.yaml
ok "with an auth.yaml" systemctl reset-failed meshi
ok "the start" systemctl start meshi
ok "admin goes along, with the app and the rights" signs_in mfa
with_terminals() {
	printf 'terminal:\n  enabled: true\n' >>/etc/meshi/auth.yaml && systemctl restart meshi && journal >/root/journal &&
		grep -q "terminals on hosts are on" /root/journal && ! grep "cannot read the addresses of this machine" /root/journal
}
ok "with terminals on hosts it knows the addresses of its machine" with_terminals
knows_auth() {
	systemctl stop meshi && users=$(sudo -u meshi meshi user list 2>&1) || return 1
	case $users in *auth-config*) echo "$users"; return 1 ;; *admin*user-admin*) ;; *) echo "$users"; return 1 ;; esac
}
ok "stopped: the commands take auth.yaml from the settings" knows_auth
ok "start" systemctl start meshi

ok "remove, which keeps the database and says where it is" removed
gone() { ! active && ! enabled && ! ls -l /proc/[0-9]*/exe 2>/dev/null | grep /usr/bin/meshi; }
ok "the service has stopped, and is not enabled any more" gone
[ "$format" = rpm ] || ok "purge, which keeps the database too" purged
ok "delete it as the message says" sudo rm -r /var/lib/meshi
ok "delete the backups" sudo rm -r /var/backups/meshi
ok "delete the settings" sudo rm -rf /etc/meshi
# It takes a moment until the last sudo -u meshi counts as signed out.
ok "delete the user" soon sudo userdel meshi
# /pkg and /test are the test's own, and belong to whoever runs it.
no_orphans() {
	left=$(find / -xdev \( -path /pkg -o -path /test \) -prune -o \( -nouser -o -nogroup \) -print) && [ -z "$left" ] || { echo "$left"; return 1; }
}
ok "nothing is left for the next user with that number" no_orphans
