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
at_once() { sudo systemctl enable --now meshi && token=$(sudo meshi token show admin) && [ ${#token} -ge 32 ]; }
ok "the first start, and the admin token right after it" at_once
token=$(sudo meshi token show admin)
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
signs_in() {
	systemctl reset-failed meshi && systemctl start meshi && password=$(sudo meshi user initial-password) &&
		curl -fsS -m 20 -H 'Content-Type: application/json' -H 'X-Meshi-CSRF: 1' -o /dev/null \
			-d "{\"username\":\"admin\",\"password\":\"$password\"}" http://127.0.0.1:8080/api/v1/auth/login/password
}
ok "sign-in for people: the first one's password right after the start, and it works" signs_in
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
