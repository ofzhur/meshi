#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Runs the files for Docker Compose (make compose-test), with the image of
# this tree and the commands of docs/install.md:
#
#   - compose.yaml: first start, token, UI, backup, stop, start with the same
#     data, restore, also into a new volume;
#   - compose.https.yaml on the same volume: the UI over HTTPS, the sign-in of
#     the first administrator, and that nobody but Caddy can say who a request
#     comes from. The name ends with .localhost, for which Caddy makes the
#     certificate itself, and asks no certificate authority.
#
# It works on copies that name an image of its own, as a release's name
# theirs, listens on free ports of 127.0.0.1, and removes at the end what it
# has made: containers, networks, volumes and the image. The only account is
# paused, so meshi asks no ISP.
#
#   BUILD=docker-build-dev deploy/compose/test.sh

set -euo pipefail
cd "$(dirname "$0")/../.."

version=v0.0.0-compose-test.$$
image=ghcr.io/ofzhur/meshi:$version
project=meshi-compose-test-$$
host=meshi-test.localhost
work=$(mktemp -d)
file=compose.yaml

# compose is docker compose as a person types it beside the files.
compose() {
	docker compose --project-name "$project" --project-directory "$work" -f "$work/$file" -f "$work/test.yaml" "$@"
}
cleanup() {
	for file in compose.https.yaml compose.yaml; do
		compose down --volumes --timeout 5 >/dev/null 2>&1 || true
	done
	docker rmi -f "$image" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

fail() {
	echo "  FAILED: $*" >&2
	compose logs --tail 40 >&2 || true
	exit 1
}
# ok WHAT COMMAND... runs a command that must succeed.
ok() {
	local what=$1 out
	shift
	out=$("$@" 2>&1) || {
		echo "$out" | tail -n 30 >&2
		fail "$what"
	}
	echo "  ok: $what"
}
# soon COMMAND... waits until a command succeeds.
soon() {
	for _ in $(seq 60); do
		if "$@"; then return 0; fi
		sleep 1
	done
	echo "after a minute it still fails: $*"
	return 1
}

echo "==> the files"
for f in compose.yaml compose.https.yaml; do
	MESHI_HOST=$host docker compose -f "deploy/compose/$f" config --quiet
	awk -v image="$image" '
		$0 == "    image: ghcr.io/ofzhur/meshi:dev" { print "    image: " image; n++; next }
		{ print }
		# Beside an ISP, the storage of ump is all that meshi would reach.
		$0 == "      - --api-bind-address=:8080" { print "      - --ump-storage=http://127.0.0.1:9"; n++ }
		END { exit n != 2 }' "deploy/compose/$f" >"$work/$f"
	echo "  ok: $f"
done
cp deploy/compose/Caddyfile "$work/"
# ports FILE are those that it publishes, as docker compose reads it.
ports() {
	MESHI_HOST=$host docker compose -f "deploy/compose/$1" config --format json | python3 -c 'import json, sys
for name, service in sorted(json.load(sys.stdin)["services"].items()):
    for p in service.get("ports", []):
        print(name, p.get("host_ip"), p["published"], p["target"], p["protocol"])'
}
ok "compose.yaml publishes meshi on this machine only" [ "$(ports compose.yaml)" = "meshi 127.0.0.1 8080 8080 tcp" ]
# Over IPv6, every client would have the address of Docker's own.
ok "compose.https.yaml publishes Caddy only, and for IPv4" [ "$(ports compose.https.yaml)" = "caddy 0.0.0.0 80 80 tcp
caddy 0.0.0.0 443 443 tcp
caddy 0.0.0.0 443 443 udp" ]
no_name() { ! docker compose -f deploy/compose/compose.https.yaml config --quiet 2>"$work/err" && grep 'write MESHI_HOST=meshi.example.com into .env' "$work/err"; }
ok "compose.https.yaml says which name is missing" no_name

echo "==> the image $image"
make "${BUILD:-docker-build}" VERSION="$version" IMG="$image" >"$work/log" 2>&1 || {
	tail -n 30 "$work/log" >&2
	exit 1
}

# url PATH is one of meshi on the port that docker has chosen.
url() { echo "http://$(compose port meshi 8080)/$1"; }
the_ui() {
	local page script
	page=$(curl -fsS -m 20 "$@") || return 1
	script=$(sed -n 's|.*src="/*\(assets/[^"]*\.js\)".*|\1|p' <<<"$page" | head -n 1)
	[ -n "$script" ] || { echo "$page"; return 1; }
	[ "$(curl -fsS -m 20 "$@$script" | wc -c)" -gt 10000 ] || { echo "$script is not there"; return 1; }
}
api() {
	curl -fsS -m 20 -X "$1" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' ${3:+-d "$3"} "$(url "api/v1/$2")"
}
has_account() { api GET accounts | grep '"robot-main"'; }
no_account() { ! has_account; }

echo "==> compose.yaml"
cat >"$work/test.yaml" <<'YAML'
services:
  meshi:
    pull_policy: never
    ports: !override ["127.0.0.1::8080"]
YAML
ok "up" compose up -d
ok "the admin token right after it" compose exec -T meshi /meshi token show admin
token=$(compose exec -T meshi /meshi token show admin)
ok "the UI" the_ui "$(url '')"
ready() { [ "$(curl -fsS -m 20 "$@")" = ok ]; }
ok "/readyz, without a token" soon ready "$(url readyz)"
ok "an account" api POST accounts '{"name":"robot-main","type":"hetzner-robot","paused":true,"credentials":{"login":"#ws+example","password":"example-password"}}'
id=$(compose ps -q meshi)
confined() {
	local got
	got=$(docker inspect -f '{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}}' "$id")
	[ "$got" = "65532:65532 true [ALL] [no-new-privileges:true]" ] || { echo "$got"; return 1; }
}
ok "it has no rights that it does not need" confined
mkdir "$work/backup" "$work/keys"
chmod 777 "$work/backup" # for the user of the container
backed_up() {
	compose run --rm -T -v "$work/backup:/backup" meshi database backup /backup/meshi.db &&
		compose cp meshi:/var/lib/meshi/meshi.db.key "$work/keys/" && compose cp meshi:/var/lib/meshi/tokens "$work/keys/" &&
		[ -s "$work/backup/meshi.db" ] && [ -s "$work/keys/meshi.db.key" ] && [ -s "$work/keys/tokens/admin" ]
}
ok "a backup into a directory, with the key and the tokens" backed_up
ok "a backup into the volume" compose exec -T meshi /meshi database backup /var/lib/meshi/backup.db
ok "stop" compose stop
ok "it ended well" [ "$(docker inspect -f '{{.State.ExitCode}}' "$id")" = 0 ]
ok "start" compose start
ok "the same token" [ "$(compose exec -T meshi /meshi token show admin)" = "$token" ]
ok "the account is still there" soon has_account
ok "delete the account" api DELETE accounts/default/robot-main
ok "it is gone" soon no_account
restored() {
	compose stop && compose run --rm -T -v "$work/backup:/backup" meshi database restore /backup/meshi.db --yes && compose up -d
}
ok "the backup in the place of the database" restored
# The database is there already, so a command can have it open before meshi.
ok "a command right after that start" compose exec -T meshi /meshi user list
no_restart() { [ "$(docker inspect -f '{{.RestartCount}}' "$(compose ps -q meshi)")" = 0 ]; }
ok "and meshi did not end for it" no_restart
ok "the account is there again" soon has_account
ok "a new container with the same volume" compose up -d --force-recreate
ok "a command right after that start" compose exec -T meshi /meshi user list
ok "and meshi did not end for it" no_restart
ok "the account is still there" soon has_account
# The keys have the number of whoever ran the backup, and nobody but root may
# change that.
elsewhere() {
	compose down --volumes && compose create && compose cp "$work/keys/." meshi:/var/lib/meshi/ &&
		docker run --rm -v "${project}_data:/data" -v "$work/backup:/backup" busybox chown -R 65532:65532 /data /backup &&
		compose run --rm -T -v "$work/backup:/backup" meshi database restore /backup/meshi.db && compose up -d
}
ok "the backup with the key and the tokens in a new volume, as on another machine" elsewhere
ok "the same token there" [ "$(compose exec -T meshi /meshi token show admin)" = "$token" ]
ok "the account is there too" soon has_account
ok "and its secrets have their key" compose exec -T meshi /meshi database check

echo "==> compose.https.yaml"
ok "down, which keeps the volume" compose down
file=compose.https.yaml
network=10.213.$((RANDOM % 250))
cat >"$work/.env" <<ENV
MESHI_HOST=$host
MESHI_NETWORK=$network
ENV
cat >"$work/test.yaml" <<'YAML'
services:
  meshi:
    pull_policy: never
  caddy:
    ports: !override ["127.0.0.1::443"]
YAML
no_auth() { ! compose up -d meshi 2>"$work/err" && grep 'auth' "$work/err"; }
ok "without the directory auth it does not start" no_auth
mkdir "$work/auth"
cat >"$work/auth/auth.yaml" <<YAML
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://$host
local:
  enabled: true
  bootstrap: {username: alice}
YAML
chmod 755 "$work/auth"
chmod 644 "$work/auth/auth.yaml"
ok "up" compose up -d
ok "the first administrator's password right after it" compose exec -T meshi /meshi user initial-password
password=$(compose exec -T meshi /meshi user initial-password 2>/dev/null)
ok "Caddy's own certificate authority" soon compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$work/root.crt"
https=(--cacert "$work/root.crt" --connect-to "$host:443:$(compose port caddy 443)")
ok "the UI over HTTPS" soon the_ui "${https[@]}" "https://$host/"
ok "/readyz through Caddy" soon ready "${https[@]}" "https://$host/readyz"
signs_in() {
	curl -fsS -m 20 "${https[@]}" -H 'Content-Type: application/json' -H 'X-Meshi-CSRF: 1' -H 'X-Forwarded-For: 203.0.113.50' -D "$work/headers" \
		-d "{\"username\":\"alice\",\"password\":\"$password\"}" "https://$host/api/v1/auth/login/password" && grep -i '^set-cookie: __Host-' "$work/headers"
}
ok "the sign-in, with a cookie for HTTPS only" signs_in
no_lie() { ! compose logs meshi | grep 203.0.113.50; }
ok "through Caddy, nobody gets another address into the audit log" no_lie
# past_caddy signs in as nobody's user, as a program of this machine can: it
# reaches the container itself. What meshi answers does not matter.
past_caddy() {
	local address
	address=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(compose ps -q meshi)")
	docker run --rm --network host "$(compose config --images | grep '^caddy:')" wget -O - -T 20 \
		--header "Host: $host" --header 'Content-Type: application/json' --header 'X-Meshi-CSRF: 1' --header 'X-Forwarded-For: 203.0.113.50' \
		--post-data '{"username":"bob","password":"not-the-password"}' "http://$address:8080/api/v1/auth/login/password" || true
	compose logs meshi | grep '"outcome":"failure"' | grep "\"address\":\"$network.1\"" || {
		compose logs --tail 5 meshi
		return 1
	}
}
ok "past Caddy, the audit log has the address of this machine" past_caddy
ok "and not the one that the program has named" no_lie
other_name() { [ -z "$(curl -sS -m 20 "${https[@]}" -H 'Host: other.example.com' "https://$host/")" ]; }
ok "another name gets nothing" other_name
no_port() { [ -z "$(docker port "$(compose ps -q meshi)")" ]; }
ok "meshi has no port on this machine" no_port
token=$(compose exec -T meshi /meshi token show admin)
the_account() { curl -fsS -m 20 "${https[@]}" -H "Authorization: Bearer $token" "https://$host/api/v1/accounts" | grep '"robot-main"'; }
ok "the account of compose.yaml is there" the_account
echo "==> the Docker Compose files passed"
