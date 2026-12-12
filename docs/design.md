<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# CAPSHI design: the inventory (step 1)

CAPSHI is the Cluster API infrastructure provider **meshi**
(`clusterctl init --infrastructure meshi`). It provisions servers that
customers already rent from ISPs (Hetzner Robot dedicated servers,
Hetzner Cloud servers, later the other providers ump knows) into
clusters that Cluster API operates.

Step 1, this document, is the **inventory**: meshi learns which servers
the customers' ISP accounts hold and what hardware they have, keeps them
as Kubernetes objects, and serves an API and a web UI to see and operate
them. Step 2 adds `MeshiCluster`, `MeshiMachine` and
`MeshiMachineTemplate`: a machine claims an available host from the
inventory and ump installs it.

## Principles

- **Kubernetes is the database.** Accounts and hosts are custom
  resources in the management cluster, as Cluster API providers keep
  theirs (CAPH's `HetznerBareMetalHost`, Metal3's `BareMetalHost`). The
  provisioning controller of step 2 claims hosts with the API server's
  optimistic concurrency and owner references; `kubectl get mhost` is
  the table; GitOps can create accounts. No other database. One
  inventory serving several management clusters, possibly on dedicated
  storage, is a future feature: [multi-cluster
  inventory](multi-cluster-inventory.md).
- **ump does the talking to providers.** meshi imports
  `github.com/ofzhur/ump/pkg/provider` (ump's provider layer as a
  library) and never calls an ISP API itself. Supporting another of
  ump's providers is adding its type to `SupportedProviderTypes`.
- **One binary.** `meshi` is the controller manager, the inventory API
  and the UI (embedded) in one process; Helm deploys it.
- **Imperative actions are requests in objects.** The API (and kubectl)
  asks for an operation by annotating a host; the host controller,
  running in the leader only, runs it through ump and records the
  outcome in the host's status. Nothing that changes a server runs in
  an HTTP handler.
- **Nothing destructive by itself.** A server that disappears from a
  listing becomes `Missing`, it is not deleted; power is never switched
  by a sync; an SSH inspection only reads.

## Objects

API group `infrastructure.cluster.x-k8s.io`, version `v1alpha1`, both
namespaced, labeled `cluster.x-k8s.io/provider: infrastructure-meshi`
for clusterctl. Types: `api/v1alpha1`. Helpers every component shares
(label and annotation keys, host names, the operation request, the
phase) are in `api/v1alpha1/meta.go`; use them, do not repeat them.

### MeshiAccount (`macct`)

An ISP account: `spec.type` (`hetzner-robot`, `hetzner-cloud`;
immutable), `spec.credentialsRef` (a Secret in the same namespace whose
data keys are ump's settings of the type: `login` and `password` for
Robot, `token` for Cloud, optional `url`), `syncInterval` (default 15m),
`paused`, `description`, `hostLabels`, and optional `inspection` (an
SSH key Secret, user, port, `auto`).

Status: conditions `Ready` (credentials read, provider built) and
`Synced` (last listing went through), `lastSyncTime`,
`lastSyncAttempt`, `lastSyncError`, `lastSyncRequest`, `hosts`,
`capabilities` (what ump says the provider can do).

### MeshiHost (`mhost`)

One server of an account. Name: `HostName(account, serverID)`, e.g.
`robot-main-2345678`. Owner reference to its account (controller:
true), so deleting an account deletes its hosts.

Spec (operators' intent): `accountRef`, `serverID` (both immutable, set
at creation by the sync worker), `maintenance`, `description`,
`consumerRef` (set by step 2's controller). Labels: the operators', plus
the **system labels** the sync worker sets and keeps
(`meshi.zhurko.de/account`, `/provider`, `/server-id`, `/kind`,
`/location`, `/product`, `/arch`) and the account's `hostLabels`.
Host selectors of step 2 match on these.

Status (observed): `phase`, `provider` (type, serverName, kind,
product, location, status, arch, labels), `addresses` (ipv4, ipv6),
`power`, `price` (decimal string), `hardware`, `details` (ump's describe
sections as text), `firstSeen`, `lastSeen`, `detailsUpdated`,
`lastOperation`, `inspection`, conditions `Listed`, `Described`,
`Inspected`.

Phase (`ComputePhase`): `Missing` when the last successful listing did
not have it (condition Listed=False), else `Claimed` (consumerRef),
`Maintenance`, `Pending` (details never read), `Available`.

Hardware precedence: `ssh` (inspection) > `api` (cloud server type) >
`catalog` (Robot product catalog). A refresh never replaces facts of a
higher source; an inspection replaces any.

## Components

```
cmd/meshi/              main: flags, manager, controllers, API server
api/v1alpha1/           CRD types and shared helpers (generated deepcopy)
internal/version/       the version, stamped at build time
internal/ispclient/     ump adapter: account + Secret -> ump provider (cached)
internal/controller/    MeshiAccount (sync worker) and MeshiHost (operations) reconcilers
internal/inspect/       SSH hardware inspection: run read-only commands, parse
internal/fakehetzner/   fake Hetzner Robot and Cloud APIs (tests, dev server)
internal/apiserver/     REST API (docs/api.md), auth, live events, the UI's files
ui/                     web UI (Vite, React, TypeScript), embedded with go:embed (ui/embed.go)
hack/devserver/         local stack: envtest API server + fakes + meshi, for `make dev` and e2e
charts/meshi/           Helm chart
config/crd/bases/       generated CRDs (controller-gen); copied into the chart
```

### ispclient

`ispclient.Cache` builds and caches one ump provider per account
(keyed by namespace/name, rebuilt when the account's generation or the
Secret's resourceVersion changes). It reads the Secret, maps its data
keys to the type's fields (`provider.Lookup(type).Fields`; unknown keys
are ignored, required ones missing is an error naming them), builds
with `provider.Build` and an `Options` with a logger. Only
`SupportedProviderTypes` are built. It also serializes calls per account
(a semaphore of 2) so a burst of operations does not hit an ISP's rate
limit at once.

### Sync worker (MeshiAccount reconciler)

On each reconcile (requeued after `syncInterval`, or at once when the
`sync-requested` annotation has a new value, or when spec changes):

1. Paused: set Synced=False/Paused, requeue nothing.
2. Build the provider (Ready condition); on error Ready=False with the
   message, requeue with backoff.
3. `List` the account's machines. On error: Synced=False,
   `lastSyncError`, requeue with backoff (5m for rate limits, HTTP 429
   or Robot's `RATE_LIMIT_EXCEEDED`); hosts are left as they are.
4. For every machine: create the MeshiHost if missing (spec, system
   labels, hostLabels, owner reference) and patch its status: provider
   info, addresses, power (from the machine's status: running -> on,
   off -> off, else unknown), price, lastSeen, firstSeen, Listed=True,
   phase. A host whose details were never read gets a `refresh`
   operation request (annotation) so the host controller reads them.
5. Every host of the account the listing did not have: Listed=False
   (reason NotListed), phase Missing. Never deleted.
6. Status: Synced=True, lastSyncTime, hosts, capabilities.

### Host controller (MeshiHost reconciler)

Runs operation requests (`meshi.zhurko.de/operation` annotation, an
`OperationRequest`), one per host at a time, several hosts at once
(`--max-concurrent-operations`, default 4):

- `refresh`: ump `Describe` -> `details`; ump `Hardware` -> `hardware`
  unless a higher source has it; `detailsUpdated`, Described condition.
  ErrHardwareUnknown is not an error.
- `inspect`: SSH inspection with the account's inspection settings ->
  `hardware` (source ssh), `inspection`, Inspected condition.
- `power-on`, `power-off` (ACPI), `power-off-hard`, `reboot` (ACPI),
  `reset` (hard): ump `Power`. Refused on a claimed host unless
  `force`. The host's power is read again after the action.

Flow: parse the request (bad request: Failed with the parse error,
annotation removed); if `status.lastOperation.id` is the request's and
its state is final, remove the annotation; else set Running (with
startedAt), run with a timeout (10 minutes), set Succeeded or Failed
with the message, then remove the annotation. A manager that restarts
mid-operation runs it again (the operations are idempotent). Paused
accounts: the request waits (requeue in 1 minute) with state Pending
and a message saying so.

Auto inspection: when the account's inspection has `auto` set, a host
that is on, has an IPv4 address, has no `ssh` hardware and whose last
inspection did not fail within the hour gets an `inspect` request.

Every reconcile also recomputes `status.phase` (the operators change
`maintenance`, step 2 sets `consumerRef`).

### Inspection

`inspect.Run(ctx, Target{Address, Port, User, Signer, KnownHostKey})`
dials with `golang.org/x/crypto/ssh`, checks the host key (the first
inspection records its SHA256 fingerprint in
`status.inspection.hostKey`; a different key later is refused with an
error saying so, never accepted), runs one POSIX shell script of
read-only commands and parses its sections: `uname -m`,
`/proc/cpuinfo`, `nproc`, `lscpu -J` where present, `/proc/meminfo`,
`lsblk -J -b -d -o NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL`,
`/sys/class/net/*/{address,speed}`. Disks: type nvme (TRAN nvme or
name nvme*), ssd (ROTA 0), hdd (ROTA 1); loop, ram, rom and zram devices
are left out. Timeout 60s. Parsers are pure functions, tested on
recorded outputs.

### API server

Described in [api.md](api.md). Runs in every replica (not leader
elected), reads through the manager's cache, writes through the client.
Auth by bearer tokens (`admin`, `viewer`), files in `--tokens-dir`
re-read when they change; `--auth-mode none` only behind an
authenticating proxy. Serves the UI's files with an SPA fallback and
strict security headers.

### UI

A single-page app: hosts table (search, filters, sort, column choice,
bulk actions), host page (hardware, addresses, provider details,
labels, operations, conditions), accounts (add with the type's fields,
sync now, pause, edit, delete), summary cards (hosts by phase, cores,
memory, monthly cost). Live through the API's event stream, falling
back to polling. Light and dark theme. The token is kept in
sessionStorage.

## Flags (`meshi`)

| Flag | Default | |
|---|---|---|
| `--api-bind-address` | `:8080` | API and UI |
| `--health-probe-bind-address` | `:8081` | `/healthz`, `/readyz` |
| `--metrics-bind-address` | `:8082` | Prometheus metrics; `0` turns off |
| `--leader-elect` | false | leader election (the Helm chart turns it on) |
| `--leader-election-namespace` | | where the lease is; in-cluster: the pod's namespace |
| `--watch-namespaces` | all | comma-separated namespaces to watch |
| `--default-namespace` | `default` | the UI's namespace for new accounts |
| `--default-sync-interval` | `15m` | an account's syncInterval when it sets none |
| `--max-concurrent-operations` | `4` | host operations at once |
| `--auth-mode` | `token` | `token` or `none` |
| `--tokens-dir` | `/etc/meshi/tokens` | files `admin` and `viewer` |
| `--ui-dir` | | serve the UI from a directory instead of the embedded files (development) |

Version: `internal/version.Version`, stamped with `-ldflags -X`.

## Testing

- Unit tests next to the code: conversions, names, phase, parsers,
  handlers (controller-runtime's fake client), auth.
- Integration tests with envtest (a real kube-apiserver and etcd;
  `make test` downloads them with setup-envtest) and the fake Hetzner
  APIs: an account syncs, hosts appear with hardware, a server that
  goes is Missing, operations run.
- UI: Vitest and Testing Library for components; Playwright end to end
  against `hack/devserver`.
- Helm: `helm lint`, `helm template` against kubeconform, and an
  install into kind.

No real credentials, server names, addresses or IDs anywhere: the
documentation ranges (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24,
2001:db8::/32) and made-up names.

## Conventions

Every source file starts with the header

```
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
```

in the file's comment syntax (JSON files have none). Go code is
`gofmt`ed and `go vet` clean; errors say what failed and on what.
