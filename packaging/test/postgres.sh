#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# The guide "With PostgreSQL" in docs/install.md, followed on four machines
# (packaging/test.sh). It runs on the host:
#
#   packaging/test/postgres.sh IMAGE PREFIX WORK
#
# Each machine is a container of IMAGE with systemd. They are on a network of
# their own that leads nowhere, with the names and addresses of the guide:
#
#   db.example.com     192.0.2.5   the PostgreSQL server of the distribution
#   meshi.example.com  192.0.2.10  the balancer
#                      192.0.2.11  the first machine with a meshi
#                      192.0.2.12  the second one
#
# What the guide has people type or write into a file is taken from there, line
# by line (block). So a line that does not work fails here. WORK has the packages,
# as for the other tests.

set -euo pipefail
cd "$(dirname "$0")/../.."
image=$1 prefix=$2 work=$3
guide=docs/install.md

db=$prefix-db balancer=$prefix-balancer one=$prefix-one two=$prefix-two
machines=("$db" "$balancer" "$one" "$two")
said=$(mktemp -d)
cleanup() {
	docker rm -f "${machines[@]}" >/dev/null 2>&1 || true
	docker network rm "$prefix" >/dev/null 2>&1 || true
	rm -rf "$said"
}
trap cleanup EXIT

# The planted passwords. The second one is no trouble, as it is never in a URL.
password=planted-Pass-0123456789
newer='planted:N3wer/p@ss word?#%&'
own="sentence 1 of the test"

# ok WHAT COMMAND... runs a command that must succeed.
ok() {
	local what=$1
	shift
	if ! "$@" >"$said/ok" 2>&1; then
		tail -n 40 "$said/ok"
		echo "  FAILED: $what"
		for m in "$one" "$two"; do
			echo "--- $m"
			docker exec "$m" journalctl -u meshi -n 25 --no-pager 2>&1 | cut -c1-600 || true
		done
		exit 1
	fi
	echo "  ok: $what"
}

# soon COMMAND... waits until a command succeeds, for three minutes: the lead goes
# over after a minute and a half.
soon() {
	local end=$((SECONDS + 180))
	until "$@"; do
		((SECONDS < end)) || {
			echo "after three minutes it still fails: $*"
			return 1
		}
		sleep 1
	done
}

# says WORDS COMMAND... runs a command that must say WORDS, whether it succeeds or
# not. fails WORDS COMMAND... runs one that must fail, and say WORDS where there are
# any.
says() {
	local words=$1
	shift
	"$@" >"$said/says" 2>&1 || true
	grep -qF -- "$words" "$said/says" || {
		cat "$said/says"
		echo "lacks: $words"
		return 1
	}
}
fails() {
	local words=$1
	shift
	if "$@" >"$said/fails" 2>&1; then
		cat "$said/fails"
		echo "It should have failed."
		return 1
	fi
	[ -z "$words" ] || grep -qF -- "$words" "$said/fails" || {
		cat "$said/fails"
		echo "lacks: $words"
		return 1
	}
}

# block HEADING N is what the Nth block of code below that heading of the guide
# has.
block() {
	awk -v heading="$1" -v want="$2" '
		{ line = $0; sub(/^ +/, "", line) }
		line ~ /^```/ {
			fenced = !fenced
			if (fenced && here) { count++; indent = length($0) - length(line) }
			next
		}
		!fenced && /^#+ / { here = ($0 == heading); next }
		fenced && here && count == want { print substr($0, indent + 1); found = 1 }
		END { exit !found }' "$guide" || {
		echo "$guide has no block $2 below \"$1\"" >&2
		return 1
	}
}

# as MACHINE LINE runs a line there as jane types it, who may use sudo.
as() { docker exec -i -u jane -w /home/jane -e HOME=/home/jane -e SUDO_EDITOR=/home/jane/editor "$1" bash -c "$2"; }

# lines HEADING N are the commands of a block.
lines() { block "$1" "$2" | sed -n 's/^\$ //p'; }

# types MACHINE HEADING N has jane type the commands of a block there.
types() {
	local lines
	lines=$(lines "$2" "$3")
	[ -n "$lines" ] || return 1
	while IFS= read -r line; do
		as "$1" "$line" </dev/null || {
			echo "the line failed: $line"
			return 1
		}
	done <<<"$lines"
}

# at_terminal MACHINE WORD LINE has jane type the line at a terminal, and WORD once it
# asks. What it says is in $said/typed.
at_terminal() {
	local code=0
	: >"$said/typed"
	rm -f "$said/over"
	{
		until grep -qE 'Go on\?|to go on:' "$said/typed"; do
			[ ! -e "$said/over" ] || exit 0
			sleep 0.2
		done
		echo "$2"
		until [ -e "$said/over" ]; do sleep 0.2; done
	} | {
		as "$1" "script -qec '$3' /dev/null" >"$said/typed" 2>&1 || code=$?
		touch "$said/over"
		cat "$said/typed"
		return "$code"
	}
}

# administrator runs what comes on its standard input as the server's. \password
# asks at the terminal; without one, as here, it reads the standard input.
administrator() { docker exec -i -u postgres "$db" psql -v ON_ERROR_STOP=1 "$@"; }
sql() { block "$1" "$2" | administrator; }
new_password() { printf '%s\n%s\n' "$1" "$1" | administrator -c "$(block "### The role and the database" 2)"; }

# put MACHINE FILE writes its standard input into a file of jane's there.
put() { docker exec -i -u jane -w /home/jane "$1" sh -c 'umask 077; cat >"$0"' "$2"; }

# settings MACHINE HEADING N puts the settings of a block in the place of those that
# meshi.env has.
settings() {
	block "$2" "$3" >"$said/settings"
	while IFS= read -r line; do
		docker exec "$1" sed -i "/^${line%%=*}=/d" /etc/meshi/meshi.env
	done <"$said/settings"
	docker exec -i "$1" sh -c 'cat >>/etc/meshi/meshi.env' <"$said/settings"
}

journal() { docker exec "$1" journalctl -u meshi --no-pager -o cat; }
main_pid() { docker exec "$1" systemctl show -P MainPID meshi; }
# answers ARGUMENTS... is curl on the balancer, whatever machine it asks.
answers() { docker exec "$balancer" curl -sS -m 10 "$@"; }
everybody=https://meshi.example.com first=http://192.0.2.11:8080 second=http://192.0.2.12:8080
ready() { [ "$(answers -o /dev/null -w '%{http_code}' "$1/readyz")" = 200 ]; }
not_ready() { ! ready "$1"; }
# api URL METHOD PATH [BODY]
api() {
	answers -f -X "$2" -H 'Host: meshi.example.com' -H "Authorization: Bearer $token" -H 'Content-Type: application/json' ${4:+-d "$4"} "$1/api/v1/$3"
}

docker network create --internal --subnet 192.0.2.0/24 "$prefix" >/dev/null
machine() {
	local name=$1 host=$2
	shift 2
	docker run -d --name "$name" --hostname "$host" --network "$prefix" "$@" --privileged --cgroupns=private \
		--tmpfs /run --tmpfs /run/lock -e container=docker -v "$work:/pkg:ro" "$image" /sbin/init >/dev/null
}
machine "$db" db --ip 192.0.2.5 --network-alias db.example.com
machine "$balancer" balancer --ip 192.0.2.10 --network-alias meshi.example.com
machine "$one" one --ip 192.0.2.11
machine "$two" two --ip 192.0.2.12

# The certificates of both names are from an authority that every machine trusts, as
# they trust those of the internet. The editor writes what is in new-password.
prepare() {
	local m
	for m in "${machines[@]}"; do
		docker exec "$m" systemctl is-system-running --wait || true
		docker exec "$m" sh -ec '
			systemctl disable --now postgresql "postgresql@*" haproxy || true
			useradd -m -s /bin/bash jane
			echo "jane ALL=(ALL) NOPASSWD: ALL" >/etc/sudoers.d/jane
			printf "%s\n" "#!/bin/sh" "cat /home/jane/new-password >\"\$1\"" >/home/jane/editor
			chmod 755 /home/jane/editor'
	done
	docker exec "$db" sh -ec '
		mkdir /root/ca && cd /root/ca
		openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=an authority of the test" -keyout ca.key -out ca.pem
		for name in db meshi; do
			openssl req -newkey rsa:2048 -nodes -subj "/CN=$name.example.com" -keyout "$name.key" -out "$name.csr"
			printf "subjectAltName=DNS:%s.example.com\n" "$name" >"$name.ext"
			openssl x509 -req -in "$name.csr" -CA ca.pem -CAkey ca.key -CAcreateserial -days 2 -extfile "$name.ext" -out "$name.pem"
		done'
	for m in "${machines[@]}"; do
		docker exec "$db" cat /root/ca/ca.pem | docker exec -i "$m" sh -c 'cat >/usr/local/share/ca-certificates/test.crt; update-ca-certificates'
	done
	docker exec "$db" sh -c 'cat /root/ca/meshi.pem /root/ca/meshi.key' | docker exec -i "$balancer" sh -c 'cat >/etc/haproxy/meshi.example.com.pem'
}
ok "four machines" prepare

# --- The role and the database

server_starts() { docker exec "$db" sh -c 'systemctl start "postgresql@$(basename /etc/postgresql/*)-main"' && soon docker exec -u postgres "$db" psql -c 'SELECT 1'; }
server() {
	block "### The role and the database" 3 | docker exec -i "$db" sh -ec '
		cd /etc/postgresql/*/main
		cat >>pg_hba.conf
		install -o postgres -g postgres -m 0600 /root/ca/db.key server.key
		install -o postgres -g postgres -m 0644 /root/ca/db.pem server.pem
		cat >>postgresql.conf <<CONF
listen_addresses = '\''*'\''
ssl = on
ssl_cert_file = '\''$PWD/server.pem'\''
ssl_key_file = '\''$PWD/server.key'\''
CONF' && server_starts
}
ok "the server listens in the network, with TLS" server
echo "  PostgreSQL $(docker exec -u postgres "$db" psql -Atc 'SHOW server_version')"
ok "the role and the database" sql "### The role and the database" 1
ok "the password of the role" new_password "$password"

# --- The first machine

install() { docker exec "$1" sh -c "apt-get install -y -q /pkg/$2/*.deb"; }
ok "meshi on the first machine" install "$one" old
printf '%s\n' "$password" | put "$one" new-password
ok "the file with the password" types "$one" "### The first machine" 1
ok "the settings" settings "$one" "### The first machine" 2
start() { types "$one" "### The first machine" 3 >"$said/start" && tail -n 1 "$said/start" | put "$one" first-password; }
ok "the first start, and the one-time password right after it" start
ok "the log says what the next machine needs" says "Every other meshi on it needs a copy of the key file before it starts" journal "$one"
warned() { journal "$one" | grep WARNING; }
ok "and warns of nothing" fails "" warned
# printed is the command in the log that shows the password, as it stands there.
printed() {
	local line
	line=$(journal "$one" | sed -n "s/.*meshi is ready: .*'\(meshi user initial-password[^']*\)'.*/\1/p" | tail -n 1)
	[ "$line" = "meshi user initial-password" ] && as "$one" "sudo $line" | cmp - <(docker exec "$one" cat /home/jane/first-password)
}
ok "the command in the log needs no flags" printed
signs_in() { # MACHINE URL STEPS
	as "$1" "/pkg/signin -url $2 -state admin.json -own '$own' -get /api/v1/users <first-password" >"$said/signin" || return 1
	[ "$(head -n 1 "$said/signin")" = "steps: $3" ] && grep -q '"name":"admin".*"role":"user-admin"' "$said/signin" || {
		cat "$said/signin"
		return 1
	}
}
ok "admin signs in on that machine, with an app" signs_in "$one" http://127.0.0.1:8080 "mfa-enrollment password-change"
checked() { types "$one" "### The first machine" 4 >"$said/check" && cat "$said/check" && grep -x 'It is in order.' "$said/check"; }
ok "meshi database check" checked
ok "it says how the way is protected" grep -x 'Way there: TLS 1.3, with a checked certificate for the name of the server' "$said/check"
ok "and names this machine" grep -E '^Meshis: +one ' "$said/check"
ok "and has no remark on a server made as the guide says" fails "" grep '^Note:' "$said/check"
ok "a copy of the key" types "$one" "### The first machine" 5

# --- A second machine

ok "meshi on the second machine" install "$two" old
bring() { # as scp does it
	docker exec "$one" cat /etc/meshi/meshi.env | put "$two" meshi.env &&
		docker exec "$one" cat /etc/meshi/db-password | put "$two" db-password &&
		docker exec "$one" cat /var/lib/meshi/meshi.key | put "$two" meshi.key
}
ok "the three files" bring
no_key() {
	block "### A second machine" 1 | sed -n 's/^\$ //p' | grep -v 'meshi.key' >"$said/without"
	as "$two" "$(sed '$d' "$said/without")" && fails "" as "$two" "$(tail -n 1 "$said/without")" &&
		says "$(block "### A second machine" 2 | sed 's/.*, and the key file/, and the key file/')" journal "$two" &&
		docker exec "$two" sh -c '[ ! -e /var/lib/meshi/meshi.key ] && systemctl stop meshi && systemctl reset-failed meshi'
}
ok "without the key file it ends, and says so in the words of the guide" no_key
ok "with it, it starts" types "$two" "### A second machine" 1
both() { as "$1" "sudo meshi database check" >"$said/check" && cat "$said/check" && grep -E '^Meshis: .*one .*two ' "$said/check" && grep -x 'It is in order.' "$said/check"; }
ok "the check names both, on the first" both "$one"
ok "and on the second" both "$two"
root_leaves_nothing() { [ -z "$(docker exec "$1" find /var/lib/meshi /etc/meshi/db-password ! -user meshi)" ]; }
ok "root leaves nothing of its own there" root_leaves_nothing "$two"

# --- One address for several machines

balance() {
	block "### One address for several machines" 1 | docker exec -i "$balancer" sh -c 'cat >/etc/haproxy/haproxy.cfg' &&
		docker exec "$balancer" haproxy -c -f /etc/haproxy/haproxy.cfg && docker exec "$balancer" systemctl restart haproxy
}
ok "the balancer" balance
in_the_network() {
	block "### One address for several machines" 2 | put "$1" auth.yaml &&
		types "$1" "### One address for several machines" 3 && settings "$1" "### One address for several machines" 4 &&
		docker exec "$1" systemctl restart meshi
}
ok "the first machine answers in the network" in_the_network "$one"
ok "and the second" in_the_network "$two"
docker exec "$one" cat /home/jane/admin.json | put "$balancer" admin.json
docker exec "$one" cat /home/jane/first-password | put "$balancer" first-password
ok "both are ready behind one address" soon ready "$everybody"
ok "admin signs in there with the same password and app" signs_in "$balancer" "$everybody" mfa
ok "plain http leads to https" says "location: https://meshi.example.com/" answers -I http://meshi.example.com/

# A terminal on a host is a WebSocket, and a setting of each machine.
terminals_on() {
	block "### Terminals on hosts" 2 | docker exec -i "$1" sh -c 'cat >>/etc/meshi/auth.yaml' && soon says "terminals on hosts are on" journal "$1"
}
ok "terminals are on, on the first machine" terminals_on "$one"
ok "and on the second" terminals_on "$two"
opens_websocket() {
	says "The page did not say in 5 seconds what to open." \
		as "$balancer" "/pkg/signin -url $everybody -state admin.json -terminal /api/v1/hosts/default/none/terminal </dev/null"
}
ok "a WebSocket goes through the balancer" opens_websocket

ok "there is no token until somebody makes one" fails "'meshi token rotate admin' makes" as "$one" "sudo meshi token show admin"
ok "a token, made on one machine" as "$one" "sudo meshi token rotate admin"
token=$(as "$two" "sudo meshi token show admin")
opens() { says '"storage":"postgres"' api "$1" GET info; }
ok "opens the first" soon opens "$first"
ok "and the second" soon opens "$second"
ok "an account" api "$everybody" POST accounts '{"name":"robot-main","type":"hetzner-robot","paused":true,"credentials":{"login":"#ws+example","password":"example-password"}}'
has_account() { says '"robot-main"' api "$1" GET accounts; }
no_account() { ! has_account "$1" >/dev/null; }

# One machine loses its way to the database, and to nothing else.
ok "the second machine is cut off from the database" docker exec "$two" ip route add blackhole 192.0.2.5/32
ok "it says that it is not ready" soon not_ready "$second"
sleep 6 # until the balancer has asked it twice
nobody_waits() { for _ in $(seq 20); do opens "$everybody" || return 1; done; }
ok "the balancer sends nobody there" nobody_waits
ok "its way is back" docker exec "$two" ip route del blackhole 192.0.2.5/32
ok "it is ready by itself" soon ready "$second"

ok "the server stops" docker exec "$db" systemctl stop 'postgresql@*'
own_answer() {
	[ "$(answers -w '%{http_code}' "$everybody/readyz")" = "not ready503" ] &&
		says '"code":"unavailable"' answers -X DELETE -H "Authorization: Bearer $token" "$everybody/api/v1/accounts/default/robot-main"
}
ok "nobody is ready, and people get meshi's own answer" soon own_answer
ok "what meshi has read before is there" has_account "$everybody"
ok "the server starts" server_starts
ok "meshi goes on by itself" soon ready "$everybody"
ok "with the account" has_account "$everybody"

# --- The only one dies

count_leads() { journal "$one" | grep -c 'this meshi leads now' || true; }
leads_more() { [ "$(count_leads)" -gt "$led" ]; }
ok "the second machine stops" docker exec "$two" systemctl stop meshi
crashed=$(main_pid "$one")
ok "and the first is killed" docker exec "$one" kill -KILL "$crashed"
led=$(count_leads)
again() { docker exec "$one" systemctl is-active -q meshi && [ "$(main_pid "$one")" != "$crashed" ] && ready "$first"; }
ok "it starts again" soon again
ok "it leads again" soon leads_more
ok "the second machine starts" docker exec "$two" systemctl start meshi

# --- Back up and restore

restore="### Back up and restore with PostgreSQL"
printf '%s' "db.example.com:5432:*:meshi:$password" | put "$one" .pgpass
ok "a backup while both run" types "$one" "$restore" 1
# same COMMAND N: what a command prints has the lines of a block of the guide.
same() {
	as "$one" "$1" 2>/dev/null | sed "s|'/home/jane/meshi.dump'|meshi.dump|" >"$said/printed" || true
	block "$restore" "$2" | sed 's/^\$ //; s/^sudo meshi/meshi/' >"$said/wanted"
	while IFS= read -r line; do
		grep -qF -- "$line" "$said/printed" || {
			cat "$said/printed"
			echo "lacks: $line"
			return 1
		}
	done <"$said/wanted"
}
ok "meshi database backup prints that line" same "sudo meshi database backup meshi.dump" 1
for n in 3 4 5 6; do
	ok "meshi database restore prints block $n of the guide" same "sudo meshi database restore meshi.dump" "$n"
done
ok "and names both machines" grep -E 'Connected now: one .*two ' "$said/printed"
# The user meshi, as whom root goes on, may not enter this directory.
at_home() { docker exec -w /root "$one" bash -c "[ \$(stat -c %a .) = 700 ] && $1"; }
ok "root gets the line for a backup in its own home too" fails "--file='/root/meshi.dump'" at_home "meshi database backup meshi.dump"
ok "and the steps of a restore" fails " '/root/meshi.dump'" at_home "meshi database restore meshi.dump"
ok "the account is deleted, which the backup has" api "$everybody" DELETE accounts/default/robot-main
ok "it is gone" soon no_account "$everybody"

# The second machine is forgotten: its meshi is killed and started all the time.
docker exec -d "$two" sh -c 'touch /root/forgotten
	while [ -e /root/forgotten ]; do
		systemctl kill -s KILL meshi; systemctl reset-failed meshi; systemctl start --no-block meshi; sleep 4
	done; touch /root/remembered'
ok "stop" types "$one" "$restore" 2
ok "the database aside, once the forgotten one is not connected" soon sql "$restore" 3
ok "the backup in a new database" types "$one" "$restore" 4
looked() { types "$one" "$restore" 5 >"$said/check" && cat "$said/check" && grep -x 'It is in order.' "$said/check"; }
ok "it is in order" looked
ok "and says that it was put back" grep "put back from a backup" "$said/check"
ok "it gets the name" sql "$restore" 6
ok "start" types "$one" "$restore" 7
remember() { docker exec "$two" rm /root/forgotten && soon docker exec "$two" test -e /root/remembered && docker exec "$two" systemctl restart meshi; }
ok "the forgotten one starts for good" remember
ok "the account is there again" soon has_account "$first"
ok "on both" soon has_account "$second"
ok "admin signs in as before" signs_in "$balancer" "$everybody" mfa
query() { docker exec -u postgres "$db" psql -At "$1" -c "$2"; }
somebody_leads() { query meshi "SELECT data FROM objects WHERE kind LIKE 'leases.%' AND name = 'meshi.zhurko.de'" | grep -E '"holderIdentity": ?"(one|two)'; }
ok "one of them leads" soon somebody_leads
losses() { { journal "$one"; journal "$two"; } | grep -F '"event":"database.changes-lost"'; }
one_loss() { losses >"$said/losses" && [ "$(wc -l <"$said/losses")" -eq 1 ] && grep -F '"name":"postgres://meshi@db.example.com:5432/meshi"' "$said/losses" | grep -F 'put back from a backup'; }
ok "one of them has noticed the loss, and has the one line about it in its audit log" one_loss
accounts_in() { query "$1" "SELECT count(*) FROM objects WHERE kind LIKE 'meshiaccounts.%'"; }
as_before() { [ "$(accounts_in meshi) $(accounts_in meshi_before)" = "1 0" ]; }
ok "the database from before is there too, as it was" as_before

# --- A new password

ok "a new password for the role" new_password "$newer"
ok "the check says which file has the old one" fails "The password is that in the file /etc/meshi/db-password" as "$two" "sudo meshi database check"
for m in "$one" "$two"; do
	printf '%s\n' "$newer" | put "$m" new-password
	ok "the file on machine $(docker exec "$m" hostname), and the check" types "$m" "### A new password for the role" 1
done

# --- A new key

new_key="### A new key with PostgreSQL" by_a_tool="#### Where a tool provides the key file"
key_file=/var/lib/meshi/meshi.key
# keep_keys notes every key that there has been, for no_secret.
keep_keys() { docker exec "$one" grep -v '^#' "$key_file" >>"$said/keys"; }
typed() { says "$1" cat "$said/typed"; }
# bring_key MACHINE brings the key file of the other one there, as scp does it.
bring_key() {
	local from=$one
	[ "$1" = "$two" ] || from=$two
	docker exec "$from" cat "$key_file" | put "$1" meshi.key && types "$1" "$new_key" 2 && as "$1" "rm meshi.key" && keep_keys
}
# noted MACHINE HEADING N: the check there has the note of that block, with other ids
# and lines.
noted() {
	local note any='s/[0-9a-f]{8}/ID/g; s/\(line [0-9]+\)/(line N)/g'
	note=$(block "$2" "$3" | sed -E "$any")
	types "$1" "$new_key" 3 >"$said/check" && sed -E "$any" "$said/check" | grep -xF -- "$note" || {
		cat "$said/check"
		echo "lacks: $note"
		return 1
	}
}
everybody_has_it() { says "Every meshi that is connected has it" as "$one" "sudo meshi database check"; }
first_run() { at_terminal "$one" y "$(lines "$new_key" 1)" && typed "This is the first of two runs." && typed "Connected now, with the new key: one " && typed "Connected now, without it: two " && keep_keys; }
ok "the first run adds a new key, and names who lacks it" first_run
ok "the second run is refused, with that name" fails "to these machines: two (192.0.2.12)" as "$one" "$(lines "$new_key" 5) --yes"
ok "and on the other machine, which has the old file" fails "was added on another machine" as "$two" "$(lines "$new_key" 5) --yes"
ok "the check says it in the words of the guide" noted "$one" "$new_key" 4
ok "the file on the second machine" bring_key "$two"
ok "which its meshi reads by itself" soon everybody_has_it
second_run() { at_terminal "$1" y "$(lines "$new_key" 5)" && typed "This is the second of two runs." && typed "the change of the key is done" && typed '"event":"database.key.rotated"'; }
# After a start of the server it waits for each meshi to be connected again, and says so.
ok "the second run, there" soon second_run "$two"
ok "a copy of the key" types "$one" "$new_key" 6
ok "both meshis work" opens "$first"
ok "on both machines" opens "$second"
rights() { [ "$(docker exec "$1" stat -c '%U %G %a' "$key_file")" = "meshi meshi 600" ]; }
ok "the key file is the service's" rights "$one"
# without_first takes the first key out of the file.
without_first() { docker exec "$1" sed -i '0,/^[^#]/{/^[^#]/d}' "$key_file" && docker exec "$1" systemctl restart meshi; }
ok "the first machine starts without the old key" without_first "$one"
ok "and the second" without_first "$two"
ok "they are ready" soon ready "$first"
ok "both" soon ready "$second"
ok "the check, after the change" both "$one"

# A tool provides the file, whose last line has no end: a person adds the line, and
# names the key.
adds_a_line() { printf %s "$(docker exec "$one" cat "$key_file")" | put "$one" meshi.key && types "$one" "$by_a_tool" 1 && as "$one" "$(lines "$new_key" 2)" && as "$one" "rm meshi.key" && bring_key "$two"; }
ok "a line that a person makes, on both machines" adds_a_line
ok "the check names its key in the words of the guide" noted "$one" "$by_a_tool" 2
by_hand=$(sed -n 's/.*in the key file here: \([0-9a-f]*\) (line .*/\1/p' "$said/check")
names_it() { at_terminal "$one" y "$(lines "$by_a_tool" 3 | sed "s/=5f0c1a2b/=$by_hand/")" && typed "The key $by_hand, which the key file" && typed "This was the first of two runs."; }
ok "it is the next one" names_it
ok "both meshis have it" soon everybody_has_it
ok "the second run" second_run "$one"
ok "the check, after that one" both "$two"

# --- Update

ok "the new version on the first machine" install "$one" new
runs() { says "\"version\":\"$2\"" api "$1" GET info; }
ok "it runs" soon runs "$first" v0.0.1
ok "beside the old one" runs "$second" v0.0.1-rc.1
# An older meshi gives up when the newer one has changed the tables. These two have
# the same ones, so a wrong flag has it do so.
wrong() { docker exec "$two" sh -c 'cp -p /etc/meshi/meshi.env /root/ && echo MESHI_ARGS=--no-such-flag >>/etc/meshi/meshi.env && ! systemctl restart meshi'; }
ok "the old one ends each time" wrong
gave_up() { [ "$(docker exec "$two" systemctl show -P ActiveState meshi)" = failed ]; }
ok "and gives up" soon gave_up
ok "the cause is gone" docker exec "$two" cp -p /root/meshi.env /etc/meshi/meshi.env
ok "the new version on the second machine starts it again" install "$two" new
ok "it runs" soon runs "$second" v0.0.1
ok "the check, at the end" both "$one"

# --- The key is lost

lost="### When the key is lost with PostgreSQL"
forget=$(lines "$lost" 2)
old_key=$(docker exec "$one" sh -c "grep -v '^#' $key_file | tail -n 1")
# The second machine has a file from long ago, with a key that nothing needs now.
older_key=$(head -n 1 "$said/keys")
key_is_gone() { docker exec "$one" rm -r "$key_file" /root/meshi-keys && printf '%s\n' "$older_key" | docker exec -i "$two" sh -c "cat >$key_file"; }
ok "no machine has the key any more" key_is_gone
ok "while a meshi has the key in its memory, it is not lost" fails "a meshi that is connected to it has that: one " as "$one" "$forget"
ok "stop on the first machine" types "$one" "$lost" 1
ok "stop on the second" types "$two" "$lost" 1
listed() {
	fails "nothing has changed. With --yes, " as "$one" "$forget" && cp "$said/fails" "$said/listed" &&
		says "  account default/robot-main (paused): the credentials at the ISP" cat "$said/listed" && says "  $(lines "$lost" 3)" cat "$said/listed"
}
ok "the list of what is lost, and the line for a backup as in the guide" soon listed
printf '%s' "db.example.com:5432:*:meshi:${newer//:/\\:}" | put "$one" .pgpass
ok "that backup" types "$one" "$lost" 3
unanswered() { fails "nothing has changed" at_terminal "$one" yes "$forget" && docker exec "$one" sh -c "[ ! -e $key_file ]"; }
ok "a yes is not the word" unanswered
forgets() { at_terminal "$one" forget "$forget" && typed '"event":"database.key.forgotten"' && typed "is the new one. Copy that file to every other machine" && keep_keys && rights "$one"; }
ok "forget" forgets
ok "a copy of the new key" types "$one" "$lost" 4
ok "once more there is nothing left to do" says "Nothing is left to do here" as "$one" "$forget"
ok "without the new file the second machine does not start" fails "" as "$two" "$(lines "$lost" 6)"
new_file() { docker exec "$one" cat "$key_file" | put "$two" meshi.key && types "$two" "$lost" 5 && as "$two" "rm meshi.key"; }
ok "the new file there" new_file
older_stays() { docker exec "$two" grep -qxF "$older_key" "$key_file.~1~" && fails "nothing in the database needs this key in the key file here: " as "$two" "sudo meshi database check --database-key-file=$key_file.~1~"; }
ok "beside the older one, whose key the check names" older_stays
ok "start on the first machine" types "$one" "$lost" 6
ok "start on the second" types "$two" "$lost" 6
ok "both are ready" soon ready "$second"
new_first_password() { as "$one" 'sudo meshi user reset-password admin --reason "the key of the database was lost" --yes' 2>"$said/reset" | put "$balancer" first-password && docker exec "$balancer" rm /home/jane/admin.json; }
ok "a new password for admin" new_first_password
ok "who signs in with it, and an app" soon signs_in "$balancer" "$everybody" "mfa-enrollment password-change"
ok "a token, as the old one is gone" as "$one" "sudo meshi token rotate admin"
old_token=$token
token=$(as "$two" "sudo meshi token show admin")
ok "with which the account is there" soon has_account "$everybody"
ok "the check, after the lost key" both "$two"

# The key turns up: with the backup, in a new database, everything is there again.
turns_up() {
	block "$restore" 3 | sed 1d | administrator &&
		printf '%s\n' "$old_key" | docker exec -i "$one" sh -c "cat >>$key_file" &&
		as "$one" "$(lines "$restore" 4 | sed 's/meshi\.dump$/meshi-before-forget-key.dump/')" &&
		types "$one" "$restore" 5 >"$said/check" && cat "$said/check" && grep -x 'It is in order.' "$said/check"
}
ok "with the key and the backup from before, all is there again" turns_up

# --- Nothing secret came out

no_secret() {
	local m secret
	for m in "$one" "$two"; do
		docker exec "$m" journalctl --no-pager >"$said/journal"
		docker exec "$m" sh -c 'cat /proc/[0-9]*/cmdline 2>/dev/null | tr "\0" " "' >>"$said/journal"
		[ "$(wc -l <"$said/journal")" -gt 50 ] || return 1
		for secret in "$password" "$newer" "$own" "$token" "$old_token" example-password "$(docker exec "$one" cat /home/jane/first-password)" \
			"$(docker exec "$balancer" cat /home/jane/first-password)" $(sort -u "$said/keys"); do
			[ ${#secret} -ge 15 ] || return 1
			! grep -qF -- "$secret" "$said/journal" || {
				echo "a secret is in the journal of $m"
				return 1
			}
		done
	done
}
ok "no password, no token and no key in what the machines have logged" no_secret
removed() {
	docker exec "$two" apt-get remove -y -q meshi >"$said/removed" 2>&1 && grep -F "The key of its database on a PostgreSQL server stays" "$said/removed" &&
		docker exec "$two" test -e /var/lib/meshi/meshi.key
}
ok "remove, which keeps the key and says so" removed
