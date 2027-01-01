<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Development

How to build meshi, run it on your machine, test it and release it.
[CONTRIBUTING](../CONTRIBUTING.md) has the rules for pull requests;
[design](design.md) the architecture.

## Toolchain

| Tool | Version | For |
|---|---|---|
| Go | the one `go.mod` names (`GOTOOLCHAIN=auto` fetches it) | meshi, its tests, the dev stack |
| Node.js and npm | 22.12 or later | the web UI |
| Docker with Buildx | 23 or later | the image, `make kind-test`, `make cluster-test`, `make cluster-qemu`, `make package-test` |
| Docker Compose | 2.24.4 or later | `make compose-test` |
| Helm | 3.8 or later, or 4 | the chart; `make` builds one into `bin/` if none is on `PATH` |
| kubeconform, helm-docs | | chart checks and docs; `make` builds them into `bin/` likewise |
| kind | 0.30 or later | `make kind-test`, `make cluster-test` and `make cluster-qemu` |
| clusterctl | 1.15 | `make cluster-test` only |
| QEMU with KVM, and more | | `make cluster-qemu` only ([its tools](#clusters-in-qemu)) |

Everything `make` downloads goes into `bin/` (ignored by git):
envtest's `kube-apiserver` and `etcd` under `bin/k8s/`, and the chart
tools. nfpm, which builds the deb and rpm packages, is the exception: `make
packages` builds the version in `NFPM_VERSION` in a temporary directory.

### ump next to meshi

meshi talks to ISPs through [ump](https://github.com/ofzhur/ump)'s
provider layer (`github.com/ofzhur/ump/pkg/provider`) and reads OS
profiles with its `pkg/profile`. `go.mod` requires a release of ump like
any other module.

To change both at once, check ump out next to meshi and replace the
module with it for as long as you work on both:

```console
$ git clone https://github.com/ofzhur/ump.git
$ git clone https://github.com/ofzhur/meshi.git
$ cd meshi
$ go mod edit -replace github.com/ofzhur/ump=../ump
```

CI follows such a replace (`.github/actions/checkout-ump` checks ump out
next to meshi; the repository variable `UMP_REF` picks ump's branch).
Before merging, require the ump commit or release instead:

```console
$ go mod edit -dropreplace=github.com/ofzhur/ump
$ go get github.com/ofzhur/ump@<commit or vA.B.C> && go mod tidy
```

A release needs a released ump ([releasing](#releasing)).

## Make targets

`make help` lists them all.

| Target | What it does |
|---|---|
| `make build` | `bin/meshi`, with whatever `ui/dist` holds (run `make ui-deps ui-build` first for a binary with the UI) |
| `make test` | the Go tests with the race detector, those that need a store on each: `make test-envtest`, then `make test-sqlite`, and `make test-postgres` if `MESHI_TEST_POSTGRES` is set; with `PART=2/5` each runs [the second of five parts](#the-parts-of-the-go-tests) |
| `make test-envtest` | all Go tests, with envtest as the store (downloads envtest first) |
| `make test-sqlite` | the Go tests that need a store, with SQLite as the store; needs no envtest |
| `make test-postgres` | the same with PostgreSQL as the store, on [the server](#three-stores) that `MESHI_TEST_POSTGRES` names |
| `make test-postgres-store` | of those only the tests of the store itself, with one more that lets the server crash |
| `make test-short` | the Go unit tests only |
| `make envtest` | download `kube-apiserver` and `etcd` for envtest into `bin/k8s/<version>` |
| `make fmt`, `make vet` | `gofmt -w`, `go vet ./...` |
| `make generate` | deepcopy code, CRDs and RBAC from the types and markers; copies the CRDs into the chart |
| `make ui-deps` | `npm ci` in `ui/` |
| `make ui-build` | build the UI into `ui/dist`, which the binary embeds |
| `make ui-test` | ESLint, the TypeScript check, Vitest |
| `make ui-e2e` | Playwright against the dev stack: the inventory suite; `E2E_SUITE=auth` the sign-in suites, `E2E_SUITE=all` both |
| `make dev` | the dev stack: meshi with a new SQLite database and fake Hetzner APIs, the shared tokens only (`DEV_AUTH=token`); `DEV_STORE=kubernetes` with a local API server instead (downloads envtest first) |
| `make dev-auth` | the dev stack with sign-in sessions: local users with TOTP, fake identity providers, role bindings (`make dev DEV_AUTH=all`) |
| `make docker-build` | the image `IMG` (default `ghcr.io/ofzhur/meshi:<git describe>`), from a `go.mod` without the ump replace |
| `make docker-build-dev` | the image, with the ump checkout in `UMP_DIR` (`../ump`) as the build context `ump` |
| `make packages` | the deb and rpm packages into `dist/`, for amd64 and arm64, with the UI as it is now |
| `make dist` | all that a release has for a meshi without Kubernetes, into `dist/`: the packages, the archives with the binary for Linux and macOS, the files for Docker Compose, `SHA256SUMS` |
| `make package-test` | build two versions of the packages, and install, upgrade, run and remove them in containers ([the packages](#the-packages)) |
| `make compose-test` | build the image, and run the files in `deploy/compose` with it |
| `make chart-check` | lint the chart, validate what it renders, check the refusals and that its CRDs are current |
| `make chart-docs` | write `charts/meshi/README.md` from `values.yaml` and `README.md.gotmpl` |
| `make kind-test` | build the image, install the chart into kind, `helm test`, upgrade, uninstall |
| `make cluster-test` | build the image, and make a [first Talos cluster](cluster-api.md#a-first-talos-cluster) with the real Cluster API, on servers that it plays (Linux) |
| `make cluster-qemu` | build the image, and run clusters of real Talos on virtual machines ([clusters in QEMU](#clusters-in-qemu)); only on a machine to throw away |
| `make chart-package` | package the chart into `out/` |
| `make release-manifests` | clusterctl's `infrastructure-components.yaml` and `metadata.yaml` into `out/` |

Variables: `VERSION` (default `git describe`) is stamped into the
binary and the image, and names the packages and archives; `IMG` names the
image; `HELM`, `KUBECONFORM`, `HELM_DOCS`, `KIND`, `CLUSTERCTL` override the tools;
`KUBERNETES_VERSION` is the version manifests are validated against.
`DIST_ARCHS` (`amd64,arm64`) are the architectures of `make packages` and
`make dist`, and `FORCE=1` lets them build from a tree with changes that
are not committed. `PACKAGE_TEST_IMAGES` and `SERVICE_TEST_IMAGES` are the
images that `make package-test` uses. `DEV_AUTH` (`token`, `all` or
`none`) is the dev stack's sign-in, `DEV_STORE` (`sqlite` or
`kubernetes`) where its meshi keeps everything, for `make ui-e2e` too,
and `DEV_FLAGS` passes more flags to it, such as `DEV_FLAGS="--port 8081
--auth-idle-timeout 45s"`.
`E2E_SUITE` (`token`, `auth`, `all`) and `E2E_BROWSERS` (`chromium`,
`firefox`, `webkit`, comma-separated) pick what `make ui-e2e` runs.

## The local dev stack

```console
$ make dev
```

runs `hack/devserver`: meshi's controllers, API and UI on
<http://localhost:8080>, with a new SQLite database in a temporary
directory, as [`--database`](install.md#without-kubernetes) runs it, the
fake Hetzner Robot and Cloud APIs of `internal/fakehetzner` with made-up
servers, and a small copy of ump's storage of OS profiles
(`internal/osprofile/osprofiletest`). It needs no cluster and no
envtest. It seeds six accounts in the namespace `default`,
`robot-demo`, `cloud-demo`, `existing-demo` (whose servers have [logins
of their own](#servers-with-a-login-of-their-own)), `takeover-demo`
(whose servers [were there before](#servers-that-were-there-before)),
`rescue-demo` (whose servers [start a rescue
system](#servers-that-start-a-rescue-system)) and `new-servers-demo` (where you
[order servers](#servers-that-arrive)),
syncing every minute (`rescue-demo` every hour), gives `cloud-demo`, `rescue-demo` and
`new-servers-demo` a key that their first sync
[registers at their fakes](accounts.md#the-key-at-the-isp), leaves
one server of `robot-demo` alone once it is listed (`nbg-backup-01`, so
that there is a `Held` host to look at), records [an
install](hosts.md#installing-an-operating-system) that went through on
another (`fsn-arm-01`: held after the install, with its Installs panel
and the offer to point its reverse DNS to the new system), writes what
recorded looks found [on the disks](hosts.md#what-is-on-the-disks) of
four others (`fsn-worker-02` has data that only a decision disk by disk
keeps, `nbg-app-01` data that [stays when its system is
replaced](hosts.md#keeping-the-data), `hel-ci-01` an old system only,
and those of `auction-01` look empty; the servers of `robot-demo` and
`cloud-demo` take no SSH logins), and prints the admin and viewer tokens
(`dev-admin-token-for-local-development-only`,
`dev-viewer-token-for-local-development-only`), a `curl` command that
lists the hosts, and the fakes' URLs and credentials. Accounts you add
in the UI talk to the fakes: a Hetzner Cloud account with the fake's
token (`e2e-cloud-token`) lists the fake project's servers, one with any
other token fails its sync as a wrong token does. Nothing reaches a real
ISP, a real server or ump's storage.

For `kubectl`, run it on Kubernetes:

```console
$ make dev DEV_STORE=kubernetes
```

starts a Kubernetes API server and etcd from envtest (no cluster, no
kubelet) in place of the database, and prints a kubeconfig for `kubectl
get macct,mhost,mdisks,mosp`. It needs envtest's binaries in
`KUBEBUILDER_ASSETS` or `bin/k8s/<version>`, which `make` downloads.
envtest runs no garbage collector, so the dev server deletes what belongs
to a deleted account or host itself, as a cluster would (hosts, Secrets
and what was seen on the disks); a database does it by itself. On the
database you look at objects through the API, and change them in the UI,
through the API or with meshi's [commands](install.md#commands), which
work on the dev server too, with the path of the database that it prints:

```console
$ bin/meshi user list --database sqlite:<its database>
```

Work on what only `kubectl` does, such as operations asked for with an
annotation, needs Kubernetes.

`go run ./hack/devserver -h` lists its flags: `--store` (`sqlite` or
`kubernetes`, as `DEV_STORE`), `--port` (8080), `--address` (127.0.0.1),
`--token`, `--viewer-token` (empty turns the role off), `--ui-dir`
(serve a build from disk), `-v` (the providers' calls),
`--multi-namespace` (meshi's flag: the UI shows namespaces although the
demo accounts are all in `default`), `--no-meshi` (the store with the
demo accounts, and the fakes, only, to run `go run ./cmd/meshi` yourself
on them, in a debugger for instance: it prints the flags, `--database
<its database>` or `--kubeconfig <its kubeconfig>`), `--auth` and the
sign-in flags below, and `--audit-log` (the audit log's file, `-` for
stderr; by default `audit.log` in the temporary directory). Ctrl-C stops
it and removes its temporary directory, the database included.

The dev server embeds `ui/dist` as it was when it was compiled: build
the UI first for the UI as it is now, or work on the UI with Vite's dev
server ([Working on the UI](#working-on-the-ui)). SSH inspections and acquisitions run
there only on the servers of `existing-demo`, `takeover-demo` and
`rescue-demo`, and on those that you order in `new-servers-demo`. The
addresses of all fake servers are documentation addresses: the dev server
connects meshi to the SSH servers behind those of these four accounts and
to nothing else, so any other address fails at once. The hosts of an
account you add in the UI therefore stay `Pending`: their servers [were
there before](concepts.md#servers-that-were-there-before), so meshi
waits for you, and an inspection or an acquisition that you ask for
fails, until you accept them or turn the account's acquisition off. An
acquisition through the rescue system waits 15 minutes for a server that
never answers: cancel it. Those of `rescue-demo` answer. `robot-demo`,
`cloud-demo` and `rescue-demo` have acquisition off.

### Servers with a login of their own

The account `existing-demo` is there to try [a server's own
login](hosts.md#a-server-with-a-login-of-its-own). Its acquisition is on
and it has no SSH settings, so its two hosts wait until you press **Enter
login…** on their pages. The passwords are the same in every run:

| Server | User | Port | Password | Afterwards |
|---|---|---|---|---|
| `old-web-01` | `root` | 22 | `Juniper-harvest-2026` | acquired; it waits for a decision about its disks, which have an old system |
| `old-git-01` | `admin` | 2222 | `Walnut-compass-2026` | acquired and `Available`; `admin` is not root, so nobody sees what is on the disks |

- On the port 22 of `old-git-01` its Git service answers, with a host key
  of its own, and lets nobody in: change the port in the dialog, and it
  shows the other key.
- Both also take a private key, for a login with **Private key**. The dev
  server writes it to `existing-servers.key` in its temporary directory.
- The host keys and the private key are new in each run. The banner prints
  the fingerprints and the path, and the logins too.
- To start over with a host, delete it from the inventory: the next sync
  brings it back without a login.
- They are SSH servers of the tests (`internal/inspect/inspecttest`) on
  free ports of 127.0.0.1. They answer an inspection with recordings, and
  run no command.
- A meshi that you run yourself (`--no-meshi`) does not reach them: only
  the dev server's own does.

### Servers that were there before

The account `takeover-demo` is there to try what a person does with
[servers that were there
before](concepts.md#servers-that-were-there-before). Its acquisition is on
and meshi made a key for it, but meshi logs in to neither of its two
servers until you ask for it:

| Server | The account's key | **Inspect** |
|---|---|---|
| `shop-web-01` | somebody put it on the server | gets in; the host says then that it has been looked at. Once it is acquired it waits for a decision about its disks, which have data |
| `shop-db-01` | refused | fails, and says what to do. The server takes the user `root` on the port 22 with the password `Cobalt-orchard-2026`; the banner has the fingerprint of its host key |

They are SSH servers like those of `existing-demo`: they answer with
recordings and run no command. The account's key is new in each run.

### Servers that start a rescue system

The account `rescue-demo` is there to try what restarts a server. Its two
servers, `rack-spare-01` and `rack-spare-02`, have an old Debian on their
disks and take the account's key. They are played by the fake machine of
ump's tests (`installtest`), which their fake Robot resets and switches off
and on, and which starts the rescue system where that is armed:

- **Acquire through rescue…** shuts `rack-spare-01` down, goes through in
  less than a minute, and leaves the server in the rescue system if you ask
  for that ([a server that waits
  there](hosts.md#a-server-that-waits-in-the-rescue-system)). **Check
  again** and **Start from its disks…** work too.
- `rack-spare-02` takes no notice of its power button, so it [does not shut
  down](hosts.md#when-the-server-does-not-shut-down). With the box about the
  reset ticked it is reset after 5 minutes. Without it the operation fails:
  it asks for 15 minutes, and watches the server for 15 more.
- **Install OS…** goes through as well: on the server as it is at first,
  which is reset into the rescue system for it, and on the server that waits
  there, which [goes on from
  there](hosts.md#an-install-on-a-server-that-waits). The machine answers as
  ump's installer does, and has the new system on its disks afterwards. The
  host is held then, as after every install.
- **Talos** goes on both servers too. The machine configuration that it needs
  is a file in the dev server's temporary directory, whose path is in the
  banner: of a made-up cluster, for a control plane, and new in each run. Take
  it with **Choose a file…**. The server answers as an installed Talos does
  then: on port 50000 alone, and to nobody over SSH.
- **What `Available` is to mean** is open for this account alone, so the UI
  asks: on the hosts page and on the account's card. **Have them wait in the
  rescue system…** leads to the box; saved, the host is `Pending` until you
  choose **Make ready for an install…**, for one server or for both, and decide
  about their disks, there or afterwards ([servers
  that wait in the rescue
  system](accounts.md#servers-that-wait-in-the-rescue-system)). Turn the box
  off, or start the dev server again, to begin anew.
- **A server that restarts while it waits.** The banner has a `curl` that resets
  `rack-spare-01` at its fake Robot, as somebody at the ISP would. With the box
  above ticked and the server waiting in the rescue system, meshi [moves it
  back](hosts.md#when-a-server-that-waits-restarts) once it sees that: within 10
  minutes by itself, or a minute or two after a **Check again** that finds its old
  system.
- **The account syncs every hour**, the others every minute: meshi counts
  the syncs as requests to Robot, and a minute would leave [one move an
  hour](accounts.md#how-many-moves-an-hour). **Sync now** does not wait.

The account's key is new in each run, and the servers are as before when you
start the dev server again.

### Servers that arrive

The account `new-servers-demo` is there to try [new servers that meshi moves by
itself](accounts.md#new-servers-by-themselves). It has a fake Cloud project of its own that
takes orders, and one server at first, `app-old-01`, which was there before. The dev server
writes that the list of its servers was closed an hour ago: otherwise you would wait 10
minutes for that. The banner has the address of the project, and the command that orders a
server:

```console
$ curl -H 'Authorization: Bearer dev-new-servers-token' -d '{"name":"app-01"}' http://127.0.0.1:<port>/servers
```

- The server comes with the next sync, which **Sync now** does at once. meshi acquires it,
  sees that its system is new, and moves it: about a minute later its host is `Available`,
  and its server waits in the rescue system. Nobody has to do anything.
- To see it left to a person, order one with `"image":"snapshot"`: it has the system and
  the data of another server, and the host says why meshi does not move it.
- To stop the move, be quick: leave the server alone, or cancel the move on the host's page.
- **Install OS…** works on the server that waits there, as in `rescue-demo`.
- To see how the setting begins, delete the account and add one of your own for Hetzner
  Cloud with the token `dev-new-servers-token`: the box is ticked there. The servers that you
  order 10 minutes after its first sync are new ones. The key that meshi registers for the new
  account gets into the servers that you order from then on.
- 40 servers can be ordered in one run, and none is ever deleted. meshi starts no more than
  one such move at a time.

### Sign-in in the dev stack

```console
$ make dev-auth
```

runs the dev server with `--auth=all`: sign-in sessions on its
`publicURL` (`http://127.0.0.1:8080`, or `--public-url`), with
everything to try each sign-in method and role in a browser. Its banner
says how to sign in:

- the shared tokens, which make a session of `token:admin` or
  `token:viewer`;
- the bootstrap user `admin` with a one-time password, whose first
  sign-in changes the password and sets up TOTP;
- local users with fixed passwords and TOTP seeds, the same in every
  run: `alice` (`user-admin` and `admin` in all namespaces), `bob`
  (`viewer`), `olivia` (`operator` in `default`, `viewer` in `team-b`),
  and per Playwright browser `alice-<browser>`, `locked-<browser>` (for
  the lockout test) and `new-<browser>` (a temporary password; the
  first sign-in sets up TOTP, shows the recovery codes and changes the
  password). The banner prints each user's password and seed;
- fake identity providers on `localhost`, each with its own sign-in
  page that asks which made-up person signs in: one like Google (no
  groups, an email domain), one like Microsoft Entra ID named Example
  Corp (groups as object IDs), Keycloak, GitLab and a GitHub OAuth App
  with an organization and teams; and the role bindings that name their
  groups and emails;
- the account `cloud-team-b` in the namespace `team-b`, with its own
  fake Cloud project, for roles per namespace. With it, accounts are in
  two namespaces, so the UI shows namespaces (`make dev` has one, and
  leaves them out);
- the path of the `auth.yaml` it wrote, and with `DEV_STORE=kubernetes`
  a `kubectl` command for the `MeshiUser`, `MeshiRoleBinding` and
  `MeshiSession` objects.

`localhost`, `127.0.0.1` and `[::1]` with `publicURL`'s port offer the
same sign-in with a password, as in an installation, and a link to
`publicURL` for the providers. `--token= --viewer-token=` runs it without
shared tokens.

```console
$ go run ./hack/devserver totp alice
```

prints a local user's current code (or the code of a base32 seed, such
as one a new user's set-up showed), and on stderr how long it is valid.

- `--auth-idle-timeout 45s` sets the sessions' idle limit, also below
  `auth.yaml`'s minimum of `1m`, to see the idle warning and the
  sign-out soon. With `--terminals` it is that of the terminals too, `1m`
  at least.
- `--terminals` turns [terminals on hosts](#terminals-in-the-dev-stack) on.
- `--public-url http://localhost:5173` makes the sessions Vite's
  ([below](#working-on-the-ui)). With an `https` address they are at a proxy or a
  tunnel in front, for example for a phone: it has to keep the `Host` header and pass
  WebSockets. The passwords above are public, so let nobody else in there.
- `--auth=none` runs auth mode `none`, for a proxy in front:
  `--proxy-user-header X-Forwarded-User` names the header in which the
  proxy names the person, and `--trusted-proxies` the proxy's CIDRs
  (`127.0.0.1/32,::1/128` by default with `--proxy-user-header`). The
  person then shows up as `proxy:<name>` in `requestedBy` and the audit
  log.
- `go run ./hack/authconfig FILE.yaml...` checks the `auth.yaml` of the
  ConfigMaps in rendered manifests with meshi's own loader, and prints
  their `publicURL`, providers and the settings below their floor;
  `make chart-check` runs it on what the chart renders.

[Authentication](authentication.md) explains what each of these does
in an installation.

### Terminals in the dev stack

```console
$ make dev-auth DEV_FLAGS=--terminals
```

turns [terminals on hosts](install.md#terminals-on-hosts) on and adds the account
`terminal-demo`. Sign in as `alice`, open the page of `shell-web-01`, and press
**Terminal**. The banner has the host keys to compare. Nothing there is real: the
shells are made up (`hack/devserver/shell.go`), and `help` in one lists what it knows.
`tries` sends what a server could try with your browser, `flood` 100 MB (`flood marks`
of letters that all differ), `keys` shows the bytes of each key, `rekey` gives the server
another host key, and `cut` breaks the connection.

- `shell-web-01` has a shell.
- `shell-talos-01` takes no SSH, as Talos.
- `shell-node-01` is claimed by a cluster: its name has to be typed.
- `shell-strict-01` lets the account's key in, and gives it no terminal.
- `shell-chromium`, `shell-firefox` and `shell-webkit` are for the Playwright tests.
- The servers of `existing-demo` and `takeover-demo` have a shell too, once meshi
  knows their host keys: inspect them first.

An install or a move to the rescue system that you begin on one of these servers ends
its terminal. It gets no further than its first steps, since these servers do not
restart: cancel it. Whoever has no second factor cannot change who may do what in this
dev stack, which is why terminals are off without the flag.

## Working on the UI

```console
$ make ui-deps
$ make dev                      # the API on :8080
$ cd ui && npm run dev          # the UI on :5173
```

Vite serves the UI on <http://localhost:5173> with hot reloading and
proxies `/api` (WebSockets too), `/auth/` and `/healthz` to `http://localhost:8080`;
`MESHI_API=http://host:port npm run dev` proxies to another meshi (a
port-forward to a cluster's, for instance). `meshi --ui-dir ui/dist`
serves a build from disk instead of the embedded one. [UI
development](../ui/README.md) has the UI's stack, layout and tests.

The proxy keeps the browser's `Host` header, so sign-in sessions work
through Vite only when the dev server's `publicURL` is Vite's address:

```console
$ make dev-auth DEV_FLAGS="--public-url http://localhost:5173"
$ cd ui && npm run dev
```

## Tests

- **Go unit tests** next to the code (`make test-short`): conversions,
  names, phases, parsers on recorded outputs, handlers on
  controller-runtime's fake client, sign-in (sessions, the keyring,
  passwords, TOTP, the identity providers against the fakes of
  `oidctest` and `githubtest`, the rules of access).
- **Integration tests** (`make test`): the controllers, the API, the
  sign-in and the secrets on a real store, with the fake Hetzner APIs.
  They run on [each store](#three-stores).
- **The store** (`internal/sqlstore`): a contract test on each store
  (`internal/sqlstore/contract`), and beside it what only the database
  has. `go test ./internal/sqlstore -run '^$' -bench .` measures a
  status patch and lists of 1,000 and 2,000 hosts.
- **Sign-in end to end in Go** (`internal/authtest`, part of `make
  test`): meshi's manager as the binary builds it, on one store,
  with several installations side by side and up to three replicas
  each: what one replica does the others see at once, the rules of
  access through the API, and no secret in the logs, the audit log, the
  API's answers, the events, the metrics or the auth objects.
- **Fuzzing**: the parsers of sign-in (`auth.yaml`, the authorization
  header, cookies and session records, passwords, recovery codes,
  TOTP, IDs) and of the API (the Host check, request paths) have fuzz
  targets. The [full checks](#ci) run each for 30 seconds; locally,
  one at a time:

  ```console
  $ go test -run '^$' -fuzz '^FuzzAuthConfig$' -fuzztime 30s ./internal/auth/config/
  ```

  A failing input lands in the package's `testdata/fuzz/` and becomes a
  regression test.
- **The binary on its own** (`cmd/meshi/database_test.go`, and
  `command_test.go` for [the commands](install.md#commands)): builds
  meshi and runs it with `--database`, an empty home directory and a
  umask that protects nothing: the first start, accounts, power,
  profiles and a local user, a stop, a `kill -9` in the middle of two
  operations, a backup put back in another directory, and no secret in
  the raw files, the log or what a command says that is not there to show
  it. Every command runs against a running and a stopped meshi, and
  `database rotate-key`, `database restore` and `database forget-key` are
  killed at random moments. A meshi whose key file is lost is followed to
  its new credentials. With every way to name a cluster set to a trap, nothing
  connects to it. On macOS a sandbox keeps the process from the network.
- **UI** (`make ui-test`): Vitest and Testing Library, the API mocked.
- **End to end** (`make ui-e2e`): Playwright drives Chromium against the
  dev stack. Once: `cd ui && npx playwright install chromium` (the
  full checks add `--with-deps` for the system libraries). `make ui-e2e` runs the
  inventory suite against a dev server with the shared tokens only;
  `E2E_SUITE=auth make ui-e2e` runs the sign-in suites
  (`ui/e2e/auth-*.spec.ts`) against five servers on ports 18081
  (sessions), 18084 (sessions with an idle limit of 2 minutes), 18085
  ([terminals](#terminals-in-the-dev-stack)), 18083
  (auth mode `none`) and 18082 (a proxy in front of 18083), in the
  browsers of `E2E_BROWSERS` (Chromium by default). Their audit logs are
  in `ui/test-results/servers/`. [UI development](../ui/README.md#end-to-end-tests)
  has the details.
- **Helm** (`make chart-check`): `helm lint`, `helm template` with each
  value set in `charts/meshi/ci/` given to kubeconform
  (`hack/kubeconform.sh`: `-strict`, Kubernetes' schemas, and
  `MeshiAccount` against its CRD's schema made by `hack/crdschema`), what
  each set must render, values the chart must refuse, and the chart's CRDs
  equal to `config/crd/bases`. A new value gets a line in a `ci/` set and,
  with `make chart-docs`, a row in the chart's README. What the chart asks
  the cluster is not to be seen there: `go test ./hack/authconfig` installs,
  upgrades, rolls back and removes it with Helm against envtest's API
  server. `HELM` names another Helm, and `MESHI_CHART_BEFORE` the folder of
  an earlier release's chart to upgrade from.
- **kind** (`make kind-test`, `hack/kind-test.sh`): the image installed
  with the chart into a kind cluster (Kubernetes 1.34 by default,
  `KIND_NODE_IMAGE`), `helm test`, the API with and without the admin
  token, an OS profile checked while ump's storage does not answer, an
  upgrade that keeps the tokens and creates an account from values, an
  uninstall that keeps the CRDs and the users. On the way `admin` signs in
  through a port-forward, with the one-time password first and with an app
  code after an upgrade. It installs again over the users, and over a role
  binding without them. It ends with the chart of v0.1.0-rc.5, from the
  registry: upgrades from it keep its tokens. `KEEP_CLUSTER=1` leaves the
  cluster for a look around.
- **A first Talos cluster** (`make cluster-test`, `hack/cluster-test.sh`): goes
  through [the guide](cluster-api.md#a-first-talos-cluster) in two kind clusters, side by
  side: one with the chart, which is there before Cluster API, and one with the
  components of clusterctl, over the last release. Cluster API, cert-manager and
  Talos's two providers are the real ones, in the versions at the head of the script, which
  are those that the guide names.
  **The commands and the files come out of the document**: who changes the guide changes the
  test. Each command stands in a `console` block after `$ `. A command that neither way runs
  is a failure, and so is a block that the script does not know; only `talosctl` is left out,
  as no Talos answers. A program in a container
  beside them plays the rest (`hack/clustertest`): the two fake Hetzner APIs, servers
  behind real addresses, ump's storage, and at a control plane's address a real
  `kube-apiserver` in place of the one that Talos would start. Beyond the guide it
  takes the namespace off the list, tries `clusterctl move`, brings the cluster
  back from a backup as [troubleshooting](troubleshooting.md#after-a-restore) says, and
  deletes the namespace while it is listed. No machine goes before its server has stopped. At
  the end every server is free and erased, nothing of the cluster is left, no controller was
  refused anything, meshi was never started again, and no planted secret is in a log, an event
  or a condition. Logs, events and objects are in `out/cluster-test`. It needs Linux, and a
  quarter of an hour.

- **Clusters in QEMU** (`make cluster-qemu`, `hack/cluster-qemu.sh`): real
  Talos on servers that are virtual machines, from the install to the
  erase. Somebody starts it [by hand](#clusters-in-qemu), before a release for
  example.

- **The packages** (`make package-test`, `packaging/test.sh`): a
  pre-release and its release of this tree, in containers of Debian 12 and
  13, Ubuntu 24.04 and 26.04, Fedora 43 and Rocky Linux 9 and 10
  (`PACKAGE_TEST_IMAGES`): the files with their modes and owners, an
  upgrade with data in the database, removal and purge
  (`packaging/test/files.sh`). In containers that run systemd
  (`SERVICE_TEST_IMAGES`, by default Debian 13 only) the service too: the
  first start and the token right after it, a backup and its restore, an
  upgrade of a meshi that runs and of one that is stopped, a crash, a wrong
  flag, sign-in for people, removal (`packaging/test/service.sh`). These
  containers have no network. And on four machines with systemd
  (`POSTGRES_TEST_IMAGES`, Debian or Ubuntu) two meshis with a PostgreSQL server
  and a balancer (`packaging/test/postgres.sh`): it takes the lines to type and
  the files from [the guide](install.md#with-postgresql) itself, from the role to
  the restore, a new key, the update and a lost key. So a change of the guide is tested too, and a
  block more or less in it changes the numbers in the test.
- **Docker Compose** (`make compose-test`, `deploy/compose/test.sh`):
  `compose.yaml` and `compose.https.yaml` with the image of this tree, on
  free ports, from the first start to a restored backup, and the sign-in
  of the first administrator over HTTPS with Caddy's own certificate.

Both use the commands of [the installation](install.md#without-kubernetes),
and remove the containers, volumes and images that they make.

### Three stores

meshi keeps its objects in Kubernetes, or with `--database` in [a store
in SQLite](design.md#the-store-in-sqlite) or on a PostgreSQL server. The tests
that need a store run on each. `MESHI_TEST_STORE` selects it; only the tests read that
variable:

| `MESHI_TEST_STORE` | The store | Needs |
|---|---|---|
| `envtest`, or not set | a real kube-apiserver and etcd | `KUBEBUILDER_ASSETS`, which the `make` targets set to `bin/k8s/<version>` |
| `sqlite` | a new database for each environment | nothing |
| `postgres` | the same on a PostgreSQL server | `MESHI_TEST_POSTGRES`, the URL of the server with a superuser |

To run one test yourself:

```console
$ MESHI_TEST_STORE=sqlite go test ./internal/controller/ -run TestRobotAccountSync -v
$ make envtest
$ KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.34.1 go test ./internal/controller/ -run TestRobotAccountSync -v
```

The server for `postgres` can be any one of version 15 or newer, such as

```console
$ docker run --rm -d -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=meshi-test postgres:19
$ export MESHI_TEST_POSTGRES=postgres://postgres:meshi-test@127.0.0.1:5432/postgres
$ MESHI_TEST_STORE=postgres go test ./internal/sqlstore/...
```

Each environment makes a database and a role with a random name
(`meshi_test_...`) and drops them at its end (`internal/testpostgres`). Two
tests of the store also set `synchronous_standby_names` for some seconds, and
another one lets the server crash, so do not take a server that others use.
The crash ends every connection to the server, those of other tests too. So
that test runs only with `MESHI_TEST_POSTGRES_ALONE=true`, which `make
test-postgres-store` sets.

Some tests of the store start further processes, from their own test program,
and stop, kill or cut off one of them in the middle of a write. Those take up
to a minute, as they wait for the time-outs of the server, and run beside each
other. `TestPostgresCutOff` puts its process into a network namespace on the
bridge of the server's container. So it needs Linux, a server in a container
on the same machine, and `sudo` without a password. Without them it is
skipped, but not where `CI` is set: there it fails.
`TestKeyFileOfAnotherUser`, which gives a file to another user, needs such a
`sudo` too, and does the same without it.

Other tests of the store let a server stop, start again, or lose its place to a
standby. They start servers of their own (`testpostgres.StartOwn`), with the
programs of the one that `MESHI_TEST_POSTGRES` names. So that one has to run on
the same machine, or in a container of it on Linux, where they use `docker
exec`. Otherwise they are skipped too, and fail where `CI` is set.

The tests of the leader (`internal/manager/failover_test.go`) start whole
meshis as processes of their own test program (`TestMeshiProcess`), several of
them for one database, with the times of the election divided by ten. The ISP and
its server are the test's. They wait most of the time, so many run at once.

With none of the variables set the suites that need a store are skipped,
and with `-short` they are on any store. With `MESHI_TEST_STORE=envtest`,
as `make test-envtest` sets it, they fail without `KUBEBUILDER_ASSETS`, and
with `postgres` without `MESHI_TEST_POSTGRES`, so that a run without tests
does not pass for a good one. The store's own tests (`internal/sqlstore`, and
its contract on the database) need no envtest and run with `-short` too,
except what starts a second process or a server: the crash test, a part of the
test of the lock, and those tests on PostgreSQL. They are for
SQLite unless `MESHI_TEST_STORE` is `postgres`: `fileOptions` skips a test
about the file then, and `postgresOptions` one about PostgreSQL otherwise. A
value that names no store fails the suites.

The suites write the database's errors to standard error, with their
causes, which the answers to requests leave out.

`TestWaitingWalks` (`internal/controller`) takes servers that [waited in the
rescue system](hosts.md#a-server-that-waits-in-the-rescue-system) through
random events, with an install at the end, and compares after each what the
server runs, and how its own system ended, with what the host and the
operation's message say. Among them are systems that ignore the request to shut
down, or are slow to: none may be cut off unless a person allowed that, or its
disks were empty. Meanwhile somebody turns the account's setting on and off that
its servers wait there, and the host's phase and its condition `InRescue` have to
follow. In half of the walks somebody also resets the server, cuts its power or
starts it at the provider while an operation runs. In `TestWaitingWalksKeep` the data is
[to be kept](hosts.md#keep-on-waiting). `TestWaitingWalksOfNewServers` does the
same with servers that come to an account which has meshi [move its new
ones](accounts.md#new-servers-by-themselves): among them are some that were there before, that
somebody uses, or that are not what they seem, and meshi may touch none of those. In some
walks somebody decides to keep the data of a new one. Each walk is made from a seed.
A usual run takes a few fixed ones; `MESHI_TEST_WALKS=300` takes the seeds 1 to
300, some 20 minutes with the race detector. A failure lists the events, and the
command that walks them again.

A test that needs a store starts a `testenv.Environment`
(`internal/testenv`), not envtest itself. What differs between the
stores is there too: `CreateNamespace` (a database has none to create),
`Unreachable` and `Forbidden` (clients whose requests fail), and
`KubernetesOnly`, which skips a test about Kubernetes itself on a database,
with the reason. Use it only where the database has nothing to test:
installing CRDs while meshi runs is the one case today.

A test that starts meshi on a port of its own takes the address from
`testport.Addr` (`internal/testport`). A port that the system chose for a
listener and that was closed again can be another program's by the time
meshi listens on it.

After a change of the types or their markers, `TestObjectVersion` in
`internal/sqlstore` fails until you have decided whether [the version of
the objects](design.md#versions) goes up; its message says what to do. A
merge that conflicts in `formats` (`internal/sqlstore/version.go`) means
that somebody else has changed the CRDs, or that a release came in between:
take the lines of `main`, and run the test again.

### No real accounts

No test talks to a real ISP or uses real credentials, server names,
IDs or addresses: the documentation ranges (192.0.2.0/24,
198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32) and made-up names only.

## The image

The `Dockerfile` builds in three stages: the UI with Node
(`npm ci`, `npm run build`), the binary with Go (`CGO_ENABLED=0`,
`-trimpath`, the version stamped with `-ldflags`), cross-compiled for
`TARGETOS`/`TARGETARCH` on the build machine's platform, and the final
image on `gcr.io/distroless/static:nonroot` as user 65532. Multi-arch:

```console
$ docker buildx build --platform linux/amd64,linux/arm64 -t <registry>/meshi:dev .
```

While `go.mod` replaces ump with `../ump`, `make docker-build` refuses
to build (a release image builds against a published ump); `make
docker-build-dev` passes `--build-context ump=../ump`, which fills the
Dockerfile's otherwise empty stage `ump`.

For [Docker Compose](install.md#with-docker-compose) it has an empty
directory `/var/lib/meshi` of mode `0700` that belongs to that user: a new
volume takes both from it. On Kubernetes nothing uses the directory.

The base images (`node:22-alpine`, `golang:1.26`,
`gcr.io/distroless/static:nonroot`) are pinned by the digest of their
multi-arch index, so a build uses the same images until the `Dockerfile`
changes. Dependabot (`.github/dependabot.yml`) opens monthly pull requests
with new digests, and with updates of the proxy in `deploy/compose`, the
actions, the Go modules and the UI's npm packages. A new Go or Node.js
version is updated by hand, and so is the `toolchain` line of `go.mod`
after a new digest of `golang` ([before tagging](#releasing)). Dependabot
cannot resolve the Go modules while `go.mod` replaces ump with `../ump`.

## The packages

`hack/build.sh` builds the binary for all: `make build`, the image, the
packages and the archives have the same flags (`CGO_ENABLED=0`,
`-trimpath`, the version). `packaging/main.go` makes the rest, which `make
packages` and `make dist` run:

- `packaging/nfpm.yaml` says what is in the deb and the rpm package, and
  `packaging/scripts` what happens before and after;
  `packaging/meshi.service` is the service and `packaging/meshi.env` its
  settings ([why they are so](design.md#the-service)).
- **The UI has to be in the binary.** Both targets build it first, and
  the program refuses a `ui/dist` without it.
- **The version** is a tag, or a build after one as `git describe` names
  it. The packages sort as they should: `v0.2.0-rc.1` is `0.2.0~rc.1` in
  them, which comes before `0.2.0`, and 3 commits after `v0.2.0` are
  `0.2.0+3.g<commit>`, which come after it. The names of the files have
  `0.2.0-rc.1`, as GitHub does not keep a `~`. A tree with changes that
  are not committed is refused without `FORCE=1`.
- **Two builds of one commit give the same files**, as they take their
  time from the commit.
- `THIRD_PARTY_LICENSES` is written with each build: the licences of the
  Go modules and the npm packages that are in the binary.
- The files for Docker Compose are those of `deploy/compose` with the
  image of the version in the place of `ghcr.io/ofzhur/meshi:dev`.

## CI

CI is kept small, because every run costs minutes.

`.github/workflows/ci.yml` runs on pull requests, in jobs that run side
by side:

| Job | What |
|---|---|
| Check | gofmt, `go vet`, the generated files (`make generate` must change nothing: run it after you change the types or their markers, and commit what it writes), `TestChartValueSets`, which needs helm, the UI (`npm ci`, lint, type-check, tests, build), `make build`, and the chart with Helm 4 (`make chart-check`, the chart's README up to date, `make release-manifests` validated with kubeconform) |
| Go tests (envtest) | `make test-envtest`: all Go tests, with Helm 4 for those of the chart in `hack/authconfig`; in twelve parts, "Go test part 1 of 12 (envtest)" and so on |
| Go tests (sqlite) | `make test-sqlite`: those that need a store, on SQLite; in twelve parts as well |
| Go tests (postgres) | `make test-postgres`: the same on PostgreSQL 19, the newest version that the store is for; in twelve parts as well |
| Go tests of the store (PostgreSQL 15) | `make test-postgres-store` on the oldest version |
| Packages | the deb and rpm packages, built, and tested on Debian 13 with the service |

In Check each group of checks runs even when an earlier one failed, so
one run reports every failure. The Go tests take longest, 10 to 25 minutes
for a part. The workflow does not run:

- for a draft pull request; it runs once the draft is marked ready, so
  open one as a draft while you still push to it;
- for a pull request that changes only documentation: files under
  `docs/`, Markdown files and `LICENSE` (a change to the chart's README,
  which `make chart-docs` writes, still runs it);
- on pushes to `main`. Each pull request was checked against `main` as
  it was at its last push, so two that pass alone can still break `main`
  together; the next pull request's checks, or the full checks run on
  `main` after a series of merges, show it.

`.github/workflows/full.yml`, the full checks, runs these jobs, with the
packages on every distribution, and the rest:

| Job | What |
|---|---|
| CI | the jobs Check and Go tests above |
| Helm (v3.22.2) | `make chart-check` and the clusterctl components with Helm 3 |
| Fuzz | each fuzz target for 30 seconds; failing inputs kept |
| Install into kind | `make kind-test` |
| A first Talos cluster | `make cluster-test`: both ways of installing meshi, with the real Cluster API; the logs are kept on failure |
| Image | the image for linux/amd64 and linux/arm64, not pushed; left out in a release, which builds it right after |
| Packages | `make package-test` on every distribution, with the service on Rocky Linux 9, Debian 13 and Ubuntu 26.04 |
| Docker Compose | `make compose-test` |
| UI end to end | the inventory suite in Chromium, with meshi on SQLite and on Kubernetes (`DEV_STORE`), the report kept on failure |
| UI sign-in end to end | `E2E_SUITE=auth make ui-e2e`, once each in Chromium, Firefox and WebKit with meshi on SQLite, and in Chromium with meshi on Kubernetes |

They run on request, on any branch: in the Actions tab, "Full checks",
"Run workflow", or

```console
$ gh workflow run full.yml --ref <branch>
```

Run them on a pull request that changes the UI's flows, sign-in, the
chart's installation, the `Dockerfile`, the packages, the files for Docker
Compose, or the workflows and the actions they use (Dependabot's updates
of the actions included), before it merges. A release runs them before it
publishes anything ([releasing](#releasing)); the actions only a release
uses run only there, so a pre-release tag (`vX.Y.Z-rc.N`) tries them
first.

The caches of Go modules and builds and of npm packages that a run on
`main` saves serve every pull request; those a pull request saves serve
only that pull request. Running the full checks on `main` now and then,
after a dependency update for example, keeps CI fast.

Every job has a timeout (5 to 45 minutes), so that a job that hangs does
not run for GitHub's default of six hours. Actions are pinned to commit
SHAs, and the images of PostgreSQL to digests. Dependabot does not update
those: take new ones when you change the versions. The workflows' token may
only read the repository (`permissions: contents: read`; the release jobs
that publish may also write packages and releases), and checkouts do not
keep it (`persist-credentials: false`), so a later step cannot push with it.

### Clusters in QEMU

`.github/workflows/cluster-qemu.yml` shows that servers become a cluster and
come back empty. Nothing in it is made up but the provider:

- **The management cluster** is kind with cert-manager, Cluster API, Talos's
  two providers and meshi with its chart.
- **The servers** are three virtual machines of a made-up Hetzner Robot account
  (`hack/qemurobot`). Its API switches them on and off, resets them, and starts
  them into a small Debian that stands in for Hetzner's rescue system.
- **Everything else is as published**: ump's rescue system, its installer and
  Talos's images come from where they always come from.
- **The cluster's files** are those of [the guide](cluster-api.md#the-files),
  read from the document. Only the address of the control plane is another one.

Nothing starts it by itself. Start it before a release, and after a change of
what claims, installs, erases or gives back a server:

```console
$ gh workflow run cluster-qemu.yml --ref <branch>
$ gh workflow run cluster-qemu.yml --ref <branch> -f parts="cluster delete"
```

The first line runs all parts, in two jobs side by side. The second runs the parts
that it names:

| Part | What it shows |
|---|---|
| `cluster` | one control plane server and one worker become `Ready`, with the provider IDs that meshi reports, and a workload runs on them |
| `upgrade` | Talos is upgraded in place with `talosctl`, and starts again when the plug is pulled after it. The GUIDs of the partition tables stay: by them meshi knows at the end that the disks are the cluster's |
| `scale` | a second worker |
| `replace` | a worker's machine is deleted while no server is free: the same server is erased, and comes back as another machine |
| `delete` | the cluster is deleted. The disks are read from outside the servers: no secret of the cluster is on them, and no byte that is not zero. The same search finds secrets on each of them before, also on a worker's second disk, where a workload wrote some. The control plane's disk says of every discard that it did it, and keeps everything: only reading back and overwriting empty it. A disk that somebody added to a worker later is the same, byte for byte |
| `second` | the same servers become another cluster, with the Talos version before, which is then upgraded |
| `stop` | meshi is killed in the middle of an install, and in the middle of an erase: both go on |
| `other` | the system disk of a worker gets another partition table and somebody's files, as after a restore. Its machine is deleted: nothing is erased, and the host is `Held` |
| `keep` | a server is given back with `disksOnReturn: Keep`: it is switched off, and its disks are as they were |

A part that needs a cluster makes one first. The job with `cluster` takes about
35 minutes, the one with `stop` about 25. Both begin with about six minutes for
the image, the management cluster and the servers' first start.

Where something is not as it should be, the run stops there and writes what it
saw: the servers, the machines, the last errors of meshi. The artifact
`cluster-qemu-...` has more, also of a run that went through: meshi's log and
those of Cluster API, conditions, events, and the console and the screen of
every server. Before it is stored, the run looks for the clusters' secrets in
all of it. Where it finds one, it takes the file out, and fails.

Which patch release of Talos a server gets is the one that ump's storage has. The
run reads it there. Only a new minor version in the guide needs a change, at the
head of the script: it stops and says so.

**What it does not show:** how real servers behave.

- The disks are files. How long a hard disk takes is not to be seen, nor what real
  disks do with a discard. Here those of one server do it, that of another says so
  and does nothing, and those of the third know none.
- A pulled plug is the end of QEMU. What a system wrote until then is in the file,
  also where it never asked the disk to keep it. So no write is ever lost, and a
  missing flush would not show.
- No install fails here after it began to write. What the next attempt does then is
  tested with servers that are played (`internal/controller`).
- After an erase meshi looks at the disks once more by itself. That look finds them
  empty here each time, so the run would also go through without it.
- No server has NVMe disks: with UEFI, QEMU's now and then do not start.
- The servers have one network card, no IPv6 and no RAID.
- The provider never refuses a request, and its rescue system is not Hetzner's.
- There is one control plane server. Three of them with a balancer in front are
  not part of it.
- The Talos that is upgraded is the same version again in `upgrade`, and the one
  before in `second`.

On a Linux machine of your own (amd64) it runs with `make cluster-qemu
PARTS="cluster" THROWAWAY=1`. It needs KVM, `sudo`, 4 cores, 16 GB of memory and
40 GB of disk, and these tools:

- Go, Docker, kubectl, curl, Python 3, OpenSSL, `ssh-keygen`, `ip`, `iptables`,
  `sfdisk` and `mkfs.ext4`, which GitHub's machines have;
- kind, and the packages `qemu-system-x86`, `ovmf`, `zstd`, `cpio` and `jq`, which
  the workflow installs.

It makes a bridge and changes the firewall, which is why it asks for
`THROWAWAY=1`: take a machine that you can throw away. At the end it takes down what
it made. Docker's images stay, `/dev/kvm` and `/dev/net/tun` stay open to everybody,
and the machine goes on passing packets between networks (`net.ipv4.ip_forward`).
`KEEP=1` leaves the servers and the clusters running, for a look around; their
disks and keys are in `~/cluster-qemu`. No other run starts until this has taken
them away:

```console
$ THROWAWAY=1 hack/cluster-qemu.sh clear
```

### The parts of the Go tests

Each store's tests run in twelve jobs side by side. "Go tests (envtest)",
"Go tests (sqlite)" and "Go tests (postgres)" test nothing themselves: each
is green only when all parts of its store are. To run a part that failed on your machine:

```console
$ make test-sqlite PART=2/5
```

One test alone runs as [on any store](#three-stores).

No list says which test is in which part. Each part goes through all
packages and takes their tests by turns, in the order in which `go test
-list` names them (`hack/test-part.sh`), so a new test or package is in a
part by itself. It moves the tests after it to other parts: run a part on
the sources that it failed on. No test may count on another one that ran
before it. The script asks each package's test program for its list with
`-test.short`, and the package fails in every part when it gets anything
else than names, or nothing: a `TestMain` prints nothing to the standard
output and always calls `m.Run`.

When a part gets near `TEST_TIMEOUT`, add the next number to the list
`part:` of its store in `ci.yml`; how many parts there are follows from the
list. `go test` ends a package after `TEST_TIMEOUT` (`Makefile`) and says
which test hangs, and the jobs may take longer than that.

## Releasing

A release is a tag `vX.Y.Z` (or `vX.Y.Z-rc.N`, a pre-release) on
`main`. `.github/workflows/release.yml` then:

1. checks that `go.mod` requires a published ump, and runs the [full
   checks](#ci) on the tag; nothing is published unless both pass;
2. builds and pushes the image `ghcr.io/ofzhur/meshi` for linux/amd64
   and linux/arm64, tagged `vX.Y.Z`, `X.Y.Z` and `X.Y`, with provenance
   and an SBOM;
3. packages the chart with version and appVersion `X.Y.Z` and pushes it
   to `oci://ghcr.io/ofzhur/charts/meshi`;
4. builds what runs meshi without Kubernetes (`make dist`);
5. renders clusterctl's `infrastructure-components.yaml` and copies
   `metadata.yaml` (`make release-manifests`);
6. creates the GitHub release with the files below, and notes generated
   from the pull requests.

| File of a release | What |
|---|---|
| `infrastructure-components.yaml`, `metadata.yaml` | for clusterctl |
| `meshi-<version>.tgz` | the chart's package |
| `meshi_<version>_linux_<arch>.tar.gz`, `meshi_<version>_darwin_<arch>.tar.gz` | the binary with the UI in it, the licence and the notices; for Linux also the service and its settings |
| `meshi_<version>_<arch>.deb`, `meshi-<version>-1.<arch>.rpm` | the packages |
| `compose.yaml`, `compose.https.yaml`, `Caddyfile` | Docker Compose, with the image of this release |
| `SHA256SUMS` | the checksums of the archives, the packages and the files for Docker Compose |

`<arch>` is `amd64` or `arm64`, and for rpm `x86_64` or `aarch64`. There
are none for Windows, which is no server that meshi supports.

Before tagging:

- **ump is released and required.** `go.mod` must not replace ump (the
  release workflow refuses it):

  ```console
  $ go mod edit -dropreplace=github.com/ofzhur/ump
  $ go get github.com/ofzhur/ump@vA.B.C
  $ go mod tidy && make test
  ```

- **The [clusters in QEMU](#clusters-in-qemu) went through** on the commit to
  tag, where anything of installs or clusters changed since the last release.
  The release workflow does not run them.
- **`metadata.yaml` has the release series.** A new minor version
  (`v0.2.0`) needs its series (`major: 0, minor: 2`) and the Cluster
  API contract it implements; clusterctl refuses a version whose series
  is missing.
- **The chart's `version` and `appVersion`** in `Chart.yaml` may stay as
  they are: the workflow sets both from the tag. Bump them in the
  repository after a release so that `main` renders the next version.
- **Go is as new as in the image.** The packages and the archives are
  built with the Go of the line `toolchain` in `go.mod`, and the image
  with that of the `golang` digest in the `Dockerfile`, which Dependabot
  renews. This says which one that is:

  ```console
  $ docker run --rm "$(awk '/ AS build$/ {print $3}' Dockerfile)" go version
  ```

  When it is newer than the line, set the line to it, here to 1.26.12, or
  the packages lack the security fixes that the image has:

  ```console
  $ go mod edit -toolchain=go1.26.12 && go mod tidy
  ```

- **Generated files are current**: `make generate chart-docs` changes
  nothing.
- **The format of the database has the release's name.** In
  `internal/sqlstore/version.go`, write the tag into the first line of
  `formats`, whose last value is empty: `"v0.2.0"`. When the first line has
  the name of the last release already, nothing has changed since then: put
  a copy of it before it, whose last two values are the last release and the
  new one. Then run `go test -run TestFormats ./internal/sqlstore`. It
  prints the line for `internal/sqlstore/testdata/releases.txt`: put it
  before the others there. From then on, the next change of the CRDs takes a
  new line ([versions](design.md#versions)). The tests that run for the tag
  fail without the name, and nothing is published.
- **The documents speak of this release.** While there are only
  pre-releases, README.md ("Which release?") and
  [install.md](install.md) ("What is in a release") name the newest one,
  as Helm takes a pre-release only by its version. With the first final
  release, take that out.

Then:

```console
$ git tag -a v0.1.0 -m "meshi v0.1.0"
$ git push origin v0.1.0
```

To try the release steps locally: `make chart-package release-manifests
VERSION=v0.1.0` writes the chart package and the clusterctl files into
`out/`, and `make dist VERSION=v0.1.0` the other files into `dist/`.

### clusterctl's local repository

For Cluster API's tilt setup or `clusterctl` against unreleased
components, `clusterctl-settings.json` describes the provider
(`infrastructure-meshi`) for Cluster API's
`cmd/clusterctl/hack/create-local-repository.py`: run `make
release-manifests` first; the script builds `out/` (a kustomization of
`infrastructure-components.yaml`) and takes `metadata.yaml` from the
repository's root.
