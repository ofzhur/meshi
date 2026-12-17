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
have, keeps them in an inventory in your management cluster, and lets
you see and operate them from a web UI, a REST API or `kubectl`. Talking
to the ISPs is [ump](https://github.com/ofzhur/ump)'s job: meshi uses
ump's provider layer as a library, so every provider ump supports can
become a meshi provider.

You do not need Cluster API to use meshi. The inventory, the web UI and
the operations work in any Kubernetes cluster, also for servers that
will never join one: see the [quick start](#quick-start).

> **Status: step 1, the inventory.** meshi keeps the inventory and
> operates hosts (refresh, hardware inspection, power, reverse DNS). Provisioning
> hosts into clusters (`MeshiCluster`, `MeshiMachine`,
> `MeshiMachineTemplate`) is step 2: until then Cluster API installs
> meshi, but cannot create workload clusters on its hosts. See
> [Cluster API](docs/cluster-api.md) and the [roadmap](docs/roadmap.md).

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
  meshi makes for the account, or a key or a password you give
  (read-only commands).
- **Shows what is on the disks.** When it logs in, meshi also looks at
  the partitions, volumes and file systems and says in one sentence
  whether there is data, an old system only, whether they look empty, or
  that it cannot tell. It writes nothing.
- **Looks before it says `Available`.** With an account's acquisition
  on, meshi logs in to each new server, checks its disks and its memory
  against what the provider says, and keeps the host out until it
  passes or somebody accepts it. A server it cannot log in to it looks
  at in the ISP's rescue system, when somebody asks for that.
- **Leaves servers alone.** Mark a server that is in use, with a note
  that says why: its host is `Held`, and no cluster can claim it, until
  somebody with the permission releases it.
- **Operates hosts.** Refresh, inspect, acquire, power on, power off,
  reboot, reset and set the reverse DNS of a server's addresses, from
  the UI, the API or a `kubectl annotate`. Every operation is recorded
  on the host with who asked, when, and how it went.
- **Is Kubernetes-native.** Accounts, hosts and your own OS profiles are
  custom resources: `kubectl get mhost` is the inventory table, labels
  select hosts, GitOps creates accounts, RBAC and audit logs apply. There
  is no other database to run.
- **Has a UI.** A fast, simple web UI to search, filter and sort hosts,
  see their hardware and provider details, label them, put them in
  maintenance and run operations; light and dark.
- **Signs people in, when you want it to.** Out of the box two API
  tokens, `admin` and `viewer`, open the UI and the API. Set a public
  URL and people sign in with your identity provider (Google, GitHub,
  Microsoft Entra ID, GitLab, Okta, Keycloak, Auth0 or any OIDC
  provider) or as local users with two-factor authentication; role
  bindings give them `viewer`, `operator` or `admin` per namespace, and
  an audit log records who did what. See
  [authentication](docs/authentication.md).
- **Installs with Helm** (or clusterctl), as one small deployment.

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
  subgraph mgmt["Management cluster"]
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
reverse DNS) are requested by annotating its host; the host controller runs them
through ump and records the outcome. The API and the UI are a view of
these objects. It is all one binary, one Deployment: the controllers
run in the leader, the API and the UI in every replica.
[Design](docs/design.md) has the details, [the REST API](docs/api.md)
the contract the UI and your scripts use.

## Quick start

First the choice: what is meshi for?

| | A fleet to see and operate | Servers for Cluster API |
|---|---|---|
| For | anyone with rented servers who wants one place to see them, search them and switch them on and off | a management cluster whose clusters are to run on these servers |
| Where it runs | any Kubernetes cluster, 1.31 or later; one machine with [k3s](https://k3s.io/) is enough | your Cluster API management cluster |
| Needs Cluster API | no | yes, clusterctl 1.11 or later |
| Install | [with Helm](#with-helm) | [with clusterctl](#with-clusterctl), or with Helm |
| Works today | the inventory and the operations | the same; creating clusters on the hosts is [step 2](docs/roadmap.md#step-2-provisioning) |

It is the same meshi both ways, with the same inventory, UI and API, so
the choice is not final: Cluster API can come into the cluster later
([how](docs/cluster-api.md#helm-instead-of-clusterctl)).

No Kubernetes at all, or no access to its API for meshi? That is
planned: meshi [on a database of its
own](docs/roadmap.md#soon-a-database-instead-of-kubernetes). If you build
meshi from source, you can run it on one machine [without
Kubernetes](docs/install.md#without-kubernetes) today.

### With Helm

Install the chart:

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

or from a checkout of this repository:

```console
$ helm install meshi charts/meshi --namespace meshi-system --create-namespace
```

### With clusterctl

Add meshi to clusterctl's configuration, `~/.cluster-api/clusterctl.yaml`:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Then initialise the management cluster (Cluster API's core and kubeadm
providers come with it if they are not there yet) and give meshi its
API tokens, which a published release cannot carry:

```console
$ clusterctl init --infrastructure meshi
$ kubectl -n meshi-system create secret generic meshi-api-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

[Cluster API](docs/cluster-api.md) walks through it: clusterctl 1.11
or later, what `init` installs, upgrades, and how clusters on meshi's
hosts will work in step 2.

### Sign in and add accounts

Get the admin token and open the UI:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080>, paste the token, and add an account
under **Accounts → Add account**. Or declare it, a Secret with the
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

The hosts of an account added in the UI stay `Pending` until meshi
could log in to their servers: put the account's public key on them, or
see the [other ways](docs/accounts.md#from-a-new-account-to-available-hosts).

[Getting started](docs/getting-started.md) walks through this step by
step; [Cluster API](docs/cluster-api.md) does the same with clusterctl
and says what Cluster API can do with meshi today;
[installation](docs/install.md) covers the chart's options, exposing
the UI and upgrades; [the chart](docs/helm.md) explains what it
installs and how it fits GitOps.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | install, first account, first hosts |
| [Concepts](docs/concepts.md) | accounts, hosts, phases, syncs, operations, hardware sources |
| [Cluster API](docs/cluster-api.md) | a management cluster with `clusterctl init --infrastructure meshi`, what works today, clusters from the inventory (step 2) |
| [Installation](docs/install.md) | Helm, upgrades, clusterctl, exposing the UI, sign-in for people in production, without Kubernetes (from source) |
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
| [Development](docs/development.md) | building, testing, the local dev stack, releasing |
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
