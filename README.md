<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# meshi

**CAPSHI** is the Cluster API infrastructure provider `meshi`. It turns
servers you already rent from ISPs into machines that
[Cluster API](https://cluster-api.sigs.k8s.io/) operates:

```console
$ clusterctl init --infrastructure meshi
```

meshi finds the servers in your ISP accounts, learns what hardware they
have, keeps them in an inventory, in your management cluster or in a
database of its own, and lets you see and operate them from a web UI, a
REST API or `kubectl`. Talking to the ISPs is
[ump](https://github.com/ofzhur/ump)'s job: meshi uses ump's provider
layer as a library, so every provider ump supports can become a meshi
provider.

You do not need Cluster API to use meshi, and no Kubernetes either. The
inventory, the web UI and the operations work in any Kubernetes cluster,
also for servers that will never join one, and on one machine without any
cluster: as a package with a service, or with Docker Compose. The [quick
start](#quick-start) begins with the choice.

> **Status: step 1, the inventory.** meshi keeps the inventory and
> operates hosts (refresh, hardware inspection, power, reverse DNS, OS installs). Provisioning
> hosts into clusters is step 2, and under way: in the namespaces that you
> list, the machines of a cluster take free hosts, get Talos installed, and
> give them back erased. That was tried on two servers of Hetzner Cloud, and on no
> dedicated one yet. [A first Talos cluster](docs/cluster-api.md#a-first-talos-cluster)
> is the way there, and the [roadmap](docs/roadmap.md) says what comes next.

## What it does

- **Finds your servers.** Add an ISP account once (a Hetzner Robot web
  service user, a Hetzner Cloud project token); meshi lists its servers
  in the background, every 15 minutes by default, and keeps one
  `MeshiHost` per server. New servers appear, servers that are gone are
  marked `Missing`, never deleted behind your back. Servers you give up
  go to an archive, with their record and history, counted nowhere.
- **Knows the hardware.** CPU, cores, memory and disks from the
  provider's API (Hetzner Cloud server types), from its product catalog
  (Hetzner Robot), or read from the server itself over SSH with a key
  meshi makes for the account, or a key or a password you give, for the
  account or for one server (read-only commands).
- **Shows what is on the disks.** When it logs in, meshi also looks at
  the partitions, volumes and file systems and says in one sentence
  whether there is data, an old system only, whether they look empty, or
  that it cannot tell. It writes nothing.
- **Asks a person what may happen to the disks.** A server with anything
  on its disks waits until somebody decides: keep the data and replace
  the system, choose disk by disk, erase everything, or leave it alone,
  seeing what is gone and what stays.
  The decision is stored and can be taken back; it starts nothing. Only
  for a new server that nobody has used may an account decide this ahead
  (below).
- **Installs an operating system** on a server outside any cluster,
  when a person asks for it on the host's page: Ubuntu, Debian, NixOS,
  Arch Linux or Talos. It erases only what the
  decision about the disks lists, checks once more in the rescue system
  before it writes, and holds the server afterwards until someone
  releases it. Where the data is kept, the new system takes the old
  one's place, and the volumes stay as they are.
- **Looks before it says `Available`.** With an account's acquisition
  on, meshi logs in to each new server, checks its disks and its memory
  against what the provider says, and keeps the host out until it
  passes or somebody accepts it. The servers an account has when you add
  it are yours to look at first: meshi logs in to none of them before
  somebody asks for it. A server it cannot log in to it looks
  at in the ISP's rescue system, when somebody asks for that. An account
  can want more, and one that you add in the UI does unless you untick it:
  its hosts are `Available` only while their servers wait in that rescue
  system, ready for an install. meshi moves a server back there that restarts.
  Unless you untick that too, meshi also restarts new servers into it by
  itself: those that you order with the account's key, with a fresh system
  that nobody has used and nothing else on their disks. That system may be
  erased then. With this last part all of it is built. It was tried on a
  server of Hetzner Cloud; one ordered at Hetzner Robot [is still to
  come](docs/roadmap.md#acquisition-before-available).
- **Leaves servers alone.** Mark a server that is in use, with a note
  that says why: its host is `Held`, and no cluster can claim it, until
  somebody with the permission releases it.
- **Operates hosts.** Refresh, inspect, acquire, power on, power off,
  reboot, reset and set the reverse DNS of a server's addresses, from
  the UI, the API or a `kubectl annotate`. Every operation is recorded
  on the host with who asked, when, and how it went.
- **Opens a shell on a server**, in the browser, for administrators with a
  second factor, and to a host key that one of them confirmed. Off until
  somebody [turns it on](docs/install.md#terminals-on-hosts).
- **Is Kubernetes-native, where there is Kubernetes.** Accounts, hosts
  and your own OS profiles are custom resources: `kubectl get mhost` is
  the inventory table, labels select hosts, GitOps creates accounts, RBAC
  and audit logs apply. There is no other database to run.
- **Runs without Kubernetes as well.** Then meshi is one program that
  keeps everything in one SQLite file, with the credentials encrypted. Or
  several of them, on several machines, share a database [on a PostgreSQL
  server](docs/install.md#with-postgresql), and nobody misses one that fails.
  Commands of its own do what `kubectl` does elsewhere: show a token,
  reset a password, back the database up, change its key.
- **Has a UI.** A fast, simple web UI to search, filter and sort hosts,
  see their hardware and provider details, label them, put them in
  maintenance and run operations; light and dark.
- **Signs people in.** A new meshi asks for a password and the code of an
  app, on Kubernetes and without it. Once it has an address of its own,
  people can also sign in with your identity provider (Google, GitHub,
  Microsoft Entra ID, GitLab, Okta, Keycloak, Auth0 or any OIDC provider).
  Role bindings give them `viewer`, `operator` or `admin` per namespace, and
  an audit log records who did what. Shared API tokens are for scripts, and
  you turn them on first. See [authentication](docs/authentication.md).
- **Installs the way you work**: with Helm or clusterctl, as one small
  deployment; as a deb or rpm package with a service; or with Docker
  Compose.

| Provider | Type | Servers | Hardware facts |
|---|---|---|---|
| Hetzner Robot | `hetzner-robot` | dedicated servers | product catalog, SSH inspection |
| Hetzner Cloud | `hetzner-cloud` | the servers of a project | server type, SSH inspection |

More of ump's providers (OVHcloud, DigitalOcean, Linode, Vultr, PXE) follow.

![The hosts page: summary cards and the table of a Hetzner Robot and a Hetzner Cloud account's servers](docs/images/hosts.png)

![A host's page: its hardware from the Robot catalog, its server facts and the last operation](docs/images/host.png)

The screenshots are of `make dev`: the fake Hetzner APIs' made-up servers.

## How it works

```mermaid
flowchart LR
  subgraph mgmt["Management cluster, or one machine with a database"]
    direction TB
    acct["MeshiAccount<br/>(ISP account + Secret)"]
    host["MeshiHost<br/>(one per server)"]
    subgraph pod["meshi (one binary)"]
      sync["sync worker"]
      ops["host operations"]
      api["REST API + UI"]
    end
  end
  isp[("ISP APIs<br/>Hetzner Robot, Cloud")]
  srv["servers"]
  user(("operator"))

  acct --> sync
  sync -- "list (ump)" --> isp
  sync -- "create, update" --> host
  ops -- "power, describe (ump)" --> isp
  ops -. "inspect, acquire (SSH)" .-> srv
  user -- "browser, curl" --> api
  user -- kubectl --> host
  api -- "read, annotate" --> host
  host -- "operation requests" --> ops
```

The sync worker lists each account's servers through ump and keeps the
`MeshiHost` objects current. Changes to a server (power, inspection,
reverse DNS) are requested by annotating its host; the host controller
runs them through ump and records the outcome. The API and the UI are a
view of these objects. It is all one binary. On Kubernetes it is one
Deployment: the controllers run in the leader, the API and the UI in every
replica. Without Kubernetes it is one process, or several on one PostgreSQL
database, with the same objects in the database, and the UI and the API take
the place of `kubectl`.
[Design](docs/design.md) has the details, [the REST API](docs/api.md) the
contract the UI and your scripts use.

## Quick start

First the choice: where is meshi to run?

| You have | Take | You get | You do without |
|---|---|---|---|
| a Kubernetes cluster, 1.31 or later | [Helm](#with-helm), or [clusterctl](#with-clusterctl) in a Cluster API management cluster | `kubectl`, GitOps and Kubernetes' own rights for all that meshi keeps; several replicas; [clusters with Cluster API](docs/cluster-api.md#a-first-talos-cluster) | nothing, but the cluster is yours to run |
| one Linux machine | [the package](#with-a-package), deb or rpm | one program, one file with everything in it, and a service | `kubectl`, GitOps, Cluster API, a second replica |
| several Linux machines, and a PostgreSQL server | [the package with PostgreSQL](docs/install.md#with-postgresql) | several meshis on one database: when one fails, the others go on | `kubectl`, GitOps, Cluster API |
| Docker | [Docker Compose](#with-docker-compose) | one container and one volume with everything in it; HTTPS with a second file | `kubectl`, GitOps, Cluster API, a second replica |
| a laptop, to look at it | [the binary](#with-the-binary), or [`make dev`](#development) with made-up servers | meshi in a terminal, gone when you delete its directory | the same, and a service that starts it |

It is the same meshi every way, with the same inventory, UI and API. For
a fleet without Cluster API, the package or Docker Compose is the
simpler choice: there is no cluster to run for it. Take Kubernetes when
you have a cluster anyway, when you want your accounts in git, or when
the servers are for Cluster API: [clusters on
them](docs/cluster-api.md#a-first-talos-cluster) need it.

Think of later, too. Nothing moves a meshi from a database into Kubernetes
yet, or back
([roadmap](docs/roadmap.md#soon-a-database-instead-of-kubernetes)). Who
changes adds the accounts again. meshi finds the servers again, but the
labels, the notes, the prices and the history of the hosts stay behind.

> **Which release?** The newest is v0.1.0-rc.7, a pre-release. A new meshi asks
> for a password and the code of an app from the start, since v0.1.0-rc.6. Its moves
> into the ISP's rescue system and its installs, those of Talos too, were tried on
> servers of Hetzner Cloud, but on none of Hetzner Robot yet: with Robot, begin with a
> server that nobody needs.
> The packages, the files for Docker Compose and the binaries are in the
> [releases](https://github.com/ofzhur/meshi/releases) from v0.1.0-rc.2 on;
> v0.1.0-rc.1 runs on Kubernetes only. Up to v0.1.0-rc.5 all of them begin
> with a shared token and no people: without Kubernetes `meshi token show
> admin` prints it, in the place of `meshi user initial-password`; after an
> install with Helm the notes show how to read it. Helm takes a pre-release
> only by its version: add `--version 0.1.0-rc.7` to the command below. You can also
> [build all of it yourself](docs/install.md#build-them-yourself).

### With Helm

Any cluster will do, and one machine with [k3s](https://k3s.io/) is one.
meshi needs nothing of Cluster API. Install the chart:

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

or from a checkout of this repository:

```console
$ helm install meshi charts/meshi --namespace meshi-system --create-namespace
```

Read the one-time password of `admin` and open the UI:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and sign in as `admin`: meshi has you set
up an authenticator app and choose a password of your own. Then [add an
account](#add-accounts). A script takes [a token](docs/install.md#a-token-for-scripts),
which you turn on first. Cluster API can come into the cluster later
([how](docs/cluster-api.md#helm-instead-of-clusterctl)).

### With clusterctl

This is for a Cluster API management cluster, with clusterctl 1.11 or
later. meshi does the same there as with Helm; [a first Talos
cluster](docs/cluster-api.md#a-first-talos-cluster) goes on from there to clusters on its
hosts. Add meshi to clusterctl's configuration, `~/.cluster-api/clusterctl.yaml`:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Then initialise the management cluster (Cluster API's core and kubeadm
providers come with it if they are not there yet) and tell meshi how people
sign in, which a published release cannot know:

```console
$ clusterctl init --infrastructure meshi
$ kubectl apply -f - <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata: {name: meshi-auth, namespace: meshi-system}
data:
  auth.yaml: |
    apiVersion: auth.meshi.zhurko.de/v1alpha1
    kind: AuthConfig
    publicURL: http://localhost:8080
    local: {enabled: true, bootstrap: {username: admin}}
EOF
```

Sign in as [with Helm](#with-helm), with the same two commands.
[Cluster API](docs/cluster-api.md) walks through it: what `init`
installs, upgrades, and how clusters on meshi's hosts will work in step
2.

### With a package

Take the package for your machine from the
[release](https://github.com/ofzhur/meshi/releases). On Debian 12 and 13
and Ubuntu 24.04 and 26.04, install the deb:

```console
$ sudo apt install ./meshi_*_amd64.deb
```

On Fedora, and on Rocky Linux or RHEL 9 and 10, the rpm:

```console
$ sudo dnf install ./meshi-*.x86_64.rpm
```

On arm64 the names end with `_arm64.deb` and `.aarch64.rpm`.

Start the service, now and at every boot, and print the one-time password
of the first administrator:

```console
$ sudo systemctl enable --now meshi
$ sudo meshi user initial-password
```

Browse to <http://127.0.0.1:8080> on that machine and sign in as `admin`
with it. meshi asks for an app on your phone that shows codes, and for a
password of your own ([the first
sign-in](docs/install.md#the-first-sign-in)). Then [add an
account](#add-accounts). meshi listens on that machine only. From
another one, open a tunnel first, and then the same address there:

```console
$ ssh -L 8080:127.0.0.1:8080 <machine>
```

Everything is in `/var/lib/meshi`, and no removal deletes it.
[Installation](docs/install.md#with-a-package) has the settings, the
backup and the update.

### With Docker Compose

Put `compose.yaml` of the
[release](https://github.com/ofzhur/meshi/releases) into a directory of
its own. In that directory:

```console
$ docker compose up -d
$ docker compose exec meshi /meshi user initial-password
```

The second line prints a one-time password. Browse to
<http://127.0.0.1:8080> on that machine, sign in as `admin` with it ([the
first sign-in](docs/install.md#the-first-sign-in)), and [add an
account](#add-accounts). Everything is in the volume `meshi_data`. For
people on other machines and a name of your own,
`compose.https.yaml` puts a proxy with a certificate in front.
[Installation](docs/install.md#with-docker-compose) has both, with the
backup and the update.

### With the binary

For Linux and macOS. Unpack the archive for your machine from the
[release](https://github.com/ofzhur/meshi/releases), here for a Mac with
an Apple chip, and start meshi with a database beside it:

```console
$ tar -xzf meshi_*_darwin_arm64.tar.gz && cd meshi_*_darwin_arm64/
$ mkdir -m 700 data
$ ./meshi --database "sqlite:$PWD/data/meshi.db"
```

In another terminal, in the same directory, print the one-time password of
the first administrator:

```console
$ ./meshi user initial-password --database "sqlite:$PWD/data/meshi.db"
```

Browse to <http://127.0.0.1:8080> and sign in as `admin` with it ([the
first sign-in](docs/install.md#the-first-sign-in)). Ctrl-C stops meshi, and
the same line starts it again where it was. To look at meshi without an
ISP account, `make dev` in a checkout runs it with
[made-up servers](#development).

### Add accounts

Every way of running meshi has the UI for it: **Accounts → Add account**.
On Kubernetes you can declare an account instead, with a Secret for the
credentials and the account that names it. A Hetzner Cloud project
(its API token):

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: cloud-main-credentials
  namespace: default
stringData:
  token: "<Hetzner Cloud API token>"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiAccount
metadata:
  name: cloud-main
  namespace: default
spec:
  type: hetzner-cloud
  credentialsRef:
    name: cloud-main-credentials
```

A Hetzner Robot account (a web service user, made in Robot under
**Settings → Web service and app settings**):

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-credentials
  namespace: default
stringData:
  login: "#ws+example"
  password: "<web service password>"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiAccount
metadata:
  name: robot-main
  namespace: default
spec:
  type: hetzner-robot
  credentialsRef:
    name: robot-main-credentials
  syncInterval: 30m
  hostLabels:
    env: prod
```

A minute later the accounts' servers are in the inventory:

```console
$ kubectl get mhost
NAME                 SERVER      ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER   PHASE       AGE
cloud-main-100001    web-01      cloud-main   203.0.113.11   cpx31       fsn1        4       8Gi      on      Available   1m
cloud-main-100002    worker-01   cloud-main   203.0.113.12   ccx33       nbg1        8       32Gi     on      Available   1m
robot-main-2345678   worker-07   robot-main   192.0.2.17     AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   1m
```

The hosts of an account added in the UI stay `Pending` until somebody made their
servers ready for an install: each one then waits in the ISP's rescue system, and its old
system is stopped. Leave the servers alone that are in use. meshi [does it by
itself](docs/accounts.md#new-servers-by-themselves) with the servers that you order later
with the account's key, unless you untick that. An account can also do
without all of it ([from a new account to Available
hosts](docs/accounts.md#from-a-new-account-to-available-hosts)).

[Getting started](docs/getting-started.md) walks through this step by
step; [Cluster API](docs/cluster-api.md) does the same with clusterctl
and says what Cluster API can do with meshi today;
[installation](docs/install.md) covers every way above, with exposing the
UI, sign-in for people, backups and upgrades; [the
chart](docs/helm.md) explains what it installs and how it fits GitOps.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | install, first account, first hosts, a first installed server |
| [Concepts](docs/concepts.md) | accounts, hosts, phases, syncs, operations, hardware sources |
| [Cluster API](docs/cluster-api.md) | a management cluster with `clusterctl init --infrastructure meshi`, what works today, [a first Talos cluster](docs/cluster-api.md#a-first-talos-cluster) on the servers of the inventory step by step |
| [Installation](docs/install.md) | the ways to run meshi; Helm, upgrades, clusterctl, exposing the UI, sign-in for people in production; without Kubernetes: the package, Docker Compose, the binary, backup and update |
| [Authentication](docs/authentication.md) | tokens, sign-in sessions, roles per namespace, role bindings, local users, identity providers |
| [The Helm chart](docs/helm.md) | what the chart installs, CRDs and tokens across upgrades, accounts from values, GitOps ([values](charts/meshi/README.md)) |
| [ISP accounts](docs/accounts.md) | Hetzner Robot and Cloud credentials, sync intervals, rate limits, SSH inspection, acquisition |
| [Hosts](docs/hosts.md) | the inventory, labels, maintenance, held hosts, operations, kubectl |
| [OS profiles](docs/profiles.md) | what servers are to become: ump's published profiles and your own |
| [Web UI](docs/ui.md) | a tour of the UI, sign-in and administration included |
| [REST API](docs/api.md) | the API the UI uses, for scripts and integrations |
| [Resource reference](docs/reference.md) | every field, flag, audit event, metric and error code |
| [Security](docs/security.md) | tokens, sessions, roles, the audit log, RBAC, secrets, SSH host keys |
| [Troubleshooting](docs/troubleshooting.md) | accounts that do not sync, missing hosts, failed operations, sign-in |
| [Design](docs/design.md) | architecture and decisions |
| [Development](docs/development.md) | building, testing, the local dev stack, packages, releasing |
| [Roadmap](docs/roadmap.md) | what comes after the inventory |

All of it is indexed in [docs/](docs/README.md).

## Repository

```
api/v1alpha1/        MeshiAccount, MeshiHost, MeshiHostDisks and MeshiOSProfile (CRD types)
api/auth/v1alpha1/   MeshiUser, MeshiRoleBinding and MeshiSession (CRD types)
cmd/meshi/           the binary: controllers, API, UI
internal/            controllers, ump adapter, SSH inspection, API server, sign-in
ui/                  the web UI (React, TypeScript), embedded into the binary
charts/meshi/        the Helm chart
packaging/           the deb and rpm packages, the service, a release's archives
deploy/compose/      the files for Docker Compose
config/              generated CRDs and RBAC
hack/                development tools: the local dev stack, chart checks, release scripts
docs/                documentation
```

## Development

```console
$ git clone https://github.com/ofzhur/meshi.git && cd meshi
$ make ui-deps ui-build   # the web UI, embedded into the binary
$ make test               # Go tests, on envtest and on SQLite
$ make dev                # meshi on your machine: an SQLite database and fake Hetzner APIs
$ make chart-check        # lint the chart and validate what it renders
```

[Development](docs/development.md) has the toolchain, every `make`
target, the UI's dev server, the tests (unit, envtest, SQLite,
Playwright, Helm, kind), the image and how releases are cut.

## The name

Meshi is the name of my dog, a Shiba Inu. I just didn't know what else
to call the project. The name has no special meaning and nothing to do
with any other project. That is what she is called at home; in the
pictures she goes by Benihime ([brand](docs/brand.md)).

## Contributing

Issues and pull requests are welcome; see
[CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities as
[SECURITY.md](SECURITY.md) says, not in issues.

## License

Apache License 2.0, see [LICENSE](LICENSE). Material from others that
meshi contains is listed, with its licence, in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
