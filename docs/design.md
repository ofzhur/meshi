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
them. Step 2 has a machine of Cluster API claim an available host from the
inventory, and ump installs it. Its kinds, `MeshiCluster`, `MeshiMachine` and
`MeshiMachineTemplate`, are there, with [controllers](#clusters) that do so
with Talos. [Authentication](#authentication) says
how people sign in and what they may do.

## Principles

- **Kubernetes or a database of its own.** Accounts, hosts and OS
  profiles are custom resources in the management cluster, as Cluster
  API providers keep theirs (CAPH's `HetznerBareMetalHost`, Metal3's
  `BareMetalHost`). The machines of step 2 claim hosts
  with the API server's optimistic concurrency;
  `kubectl get mhost` is the table; GitOps can create accounts. Where
  there is no Kubernetes, `--database` keeps the same objects in [an
  SQLite database](#the-store-in-sqlite), and meshi's code does not know
  the difference. Cluster API needs the first. One inventory serving
  several management clusters, possibly on dedicated storage, is a
  future feature: [multi-cluster inventory](multi-cluster-inventory.md).
- **ump does the talking to providers.** meshi imports
  `github.com/ofzhur/ump/pkg/provider` (ump's provider layer as a
  library) and never calls an ISP API itself. Supporting another of
  ump's providers is adding its type to `SupportedProviderTypes`, and
  its ISP, product and mark to the UI's registry
  (`ui/src/lib/providers.ts`; `ui/providers_test.go` checks).
- **One binary.** `meshi` is the controller manager, the inventory API
  and the UI (embedded) in one process. Helm deploys it; with
  `--database` it needs nothing else, and runs as a service from a deb or
  rpm package, or in one container. It stays one binary, but its parts
  are kept separable, so that a later flag can run them as [roles in
  processes of their own](roadmap.md#roles-of-one-binary): the API and
  the controllers share nothing but the store, and a controller learns
  of a request only from an object, never from a call or a channel in
  the process.
- **Imperative actions are requests in objects.** The API (and kubectl)
  asks for an operation by annotating a host; the host controller,
  running in the leader only, runs it through ump and records the
  outcome in the host's status. Nothing that changes a server runs in
  an HTTP handler.
- **Nothing destructive by itself.** A server that disappears from a
  listing becomes `Missing`; meshi never deletes it, and only a person
  archives or deletes it. Power is never switched by a sync, which
  changes no server and adds at most the account's public key at the ISP
  ([the key at the ISP](#the-key-at-the-isp)); an SSH
  inspection only reads; a server boots into a rescue system only when a
  person asked for that, or in an account that has its servers wait there: when
  it had waited there and restarted ([back after a
  restart](#back-after-a-restart)), or, where the account says so, when it is new,
  holds nothing but a fresh system, and nobody has used it ([new
  servers](#new-servers)). The machines of a cluster are the one exception, and only in
  the namespaces that somebody listed for them: they take servers whose disks somebody
  freed, and have them erased [when Cluster API deletes them](#when-a-machine-goes).

## Objects

API group `infrastructure.cluster.x-k8s.io`, version `v1alpha1`, all
namespaced, labeled `cluster.x-k8s.io/provider: infrastructure-meshi`
for clusterctl. Types: `api/v1alpha1`. Helpers every component shares
(label and annotation keys, host names, the operation request, the
phase) are in `api/v1alpha1/meta.go`; use them, do not repeat them.

### MeshiAccount (`macct`)

An ISP account: `spec.type` (`hetzner-robot`, `hetzner-cloud`;
immutable), `spec.credentialsRef` (a Secret in the same namespace whose
data keys are ump's settings of the type: `login` and `password` for
Robot, `token` for Cloud, optional `url`, an absolute http or https URL
that only the Secret sets: the API refuses ump's hidden settings),
`syncInterval` (default 15m; a Go duration of at least 1m, which the CRD
enforces), `paused`, `description`, `hostLabels` (at most 64; the CRD
refuses keys under `meshi.zhurko.de`), and optional `inspection` (an SSH
key Secret, a password Secret or both, `passwordToNewHostKey`, user,
port, `auto`, `registerKey`) and `acquisition` (`enabled`: the hosts are
acquired before they are `Available`, [below](#acquisition); `rescue`,
with `required`: they are `Available` only while their servers [wait in
the rescue system](#available-means-waits-in-the-rescue-system), which CEL
refuses without `enabled`, with `newServers`: meshi moves [new
servers](#new-servers) there by itself, which CEL refuses without
`required`, and with `trustFirstHostKey`). Both CRDs require `spec`.

Status: conditions `Ready` (credentials read, provider built, and the
provider took the credentials: a listing refused with HTTP 401 makes it
False) and `Synced` (last listing went through), `observedGeneration`
(the generation the last sync worked from), `lastSyncTime`,
`lastSyncAttempt`, `lastSyncError` (at most 4096 bytes),
`lastSyncRequest`, `hosts`, `capabilities` (what ump says the provider
can do), `ssh` (the public half of the key `sshKeyRef` names, its
fingerprints, whether meshi made it, or why meshi cannot use it; never
the private half; and `atISP`, what the last sync found of this key at
the ISP), `acquisition.enabledSince` (when a sync first brought
every listed host in line with `spec.acquisition`),
`acquisition.known` (the servers that the account ever had, in an account that has
meshi move its [new](#new-servers) ones), `keysAtISP` (the
public keys meshi registered at the ISP, the last `MaxKeysAtISP` = 16;
the sync worker and the host controller write it). The annotation
`meshi.zhurko.de/ssh-key` (`generated SHA256:...` or `given
SHA256:...`), which the API writes with each key it puts into
`<account>-ssh`, says who made that key. The condition reasons are
constants in `internal/ispclient` (why a provider could not be built)
and `internal/controller` (`convert.go`);
[reference](reference.md#meshiaccount-conditions) lists them.

### MeshiHost (`mhost`)

One server of an account. Name: `HostName(account, serverID)`, e.g.
`robot-main-2345678`; it never changes. The server's name at the ISP,
`status.provider.serverName`, is read at every sync and is what the UI
titles the host with, the SERVER printer column right after NAME and a
selectable field. Owner reference to its account (controller:
true), so deleting an account deletes its hosts; an archived host has
none and stays.

Spec (operators' intent): `accountRef`, `serverID` (both immutable, set
at creation by the sync worker), `maintenance`, `description`, `price`
(`PriceSpec`: Price's fields, validated: amount a decimal string,
currency three capitals, period month or hour) and `since` (a date),
which meshi never writes and which win over `status.price` and the date
of `status.firstSeen` (`EffectivePrice`, `Since` in `api/v1alpha1`),
`consumerRef` (set by [the machines' controller](#how-a-machine-takes-a-host)), `giveBack` (`HostGiveBack`: disks, by, at,
provisioned, thenHold, giveUp; only beside `consumerRef`, and it goes only with that;
[below](#giving-a-claimed-host-back)), `archive` (`HostArchive`:
reason, archivedBy, archivedAt, and the effective price and date then,
`NewArchive`; CEL refuses it together with `consumerRef`), `hold`
(`HostHold`: reason, operationID, by, at, note; CEL refuses it together
with `archive`, any reason but `Install` beside `consumerRef`, and a new
`consumerRef` beside any hold; [below](#holds)), `login`
(`HostLogin`: user, port, auth, hostKey; CEL refuses a password without a
host key; [below](#a-hosts-own-login)). Labels: the
operators', plus the **system labels** the sync worker sets and keeps
(`meshi.zhurko.de/account`, `/provider`, `/server-id`, `/kind`,
`/location`, `/product`, `/arch`; the host controller also sets a
missing `/arch` when an operation finds the architecture) and the
account's `hostLabels`, whose keys the sync worker records in the
annotation `meshi.zhurko.de/host-labels` (`AnnotationHostLabels`) so
that it can remove those the account drops or gives an invalid value.
Host selectors of step 2 match on these.

Status (observed): `phase`, `provider` (type, serverName, kind, product,
location, status, arch, labels), `addresses` (ipv4, ipv6), `reverseDNS`
(`PTRRecord`: address, name; at most `MaxReverseDNS` = 256; written by
the host controller only, so the sync, which rewrites `addresses`, never
drops it), `power`, `price` (decimal string), `hardware`, `details`
(ump's describe sections as text), `firstSeen`, `lastSeen`,
`detailsUpdated`, `lastOperation`, `inspection`, `acquisition` (the
record of the host's acquisitions, [below](#acquisition)), `waiting`
(whether the server waits in the rescue system,
[below](#a-server-that-waits-there)), `giveBack` (how a claimed host is given back, or how
that ended), conditions
`Listed`, `Described`, `Inspected`, `Acquired`, `DisksFree`, `InRescue`,
`Deleting` (only on a deleted host that is claimed), and `history`
(`HistoryEntry`, at most `MaxHistory` = 100, `AppendHistory` drops the
oldest; written by the controllers, and by the API for
[a terminal](#terminals-on-hosts); the type is a pattern, not an
enum, so later types need no CRD change). The account's listings keep
`power` and `provider.status` current, except while a power operation of
the host has just read the power (it is newer); one recorded as
`Running` for longer than the operation timeout does not hold them.

Phase (`ComputePhase`), the first that applies: `Archived`
(spec.archive), `Missing` (the last successful listing did not have it,
condition Listed=False), `Claimed` (consumerRef), `Held` (spec.hold),
`Maintenance`, `Pending` (details never read, condition
Acquired=False, or disks that wait for a decision), `Available`. A host
without the condition `Acquired` counts as one whose account's acquisition
is off. A host with the condition `InRescue` is `Available` only while that
is True as well ([below](#available-means-waits-in-the-rescue-system)). The
phase reads the host alone, never its account.

History: `setPhase` (in `internal/controller`) recomputes the phase
inside a status patch's mutate and appends an `Archived`, `Restored` or
`Phase` entry for a change (none for a first phase, none to or from
`Missing`, which the sync's `Missing` and `Listed` entries tell). The
mutate decides from the object it gets: after a conflict it runs again
on a fresh copy (`patchStatus` reads it into a new object), so an entry
is never added twice. Operations that end add an `Operation` entry,
except meshi's own successful `refresh` and `inspect`, its own `acquire`
that was no longer due, and a failure of meshi's own `refresh`,
`inspect` or `acquire` right after a failure of the same action asked by
meshi, whatever its message (a server that never lets meshi in would
fill the history), and but for a try to give a host back that failed right after another. A history from an older meshi is seeded with
`Discovered` (and `Missing`) at the controllers' first status write
(every host is reconciled at start).

Hardware precedence: `ssh` (inspection, acquisition) > `api` (cloud
server type) > `catalog` (Robot product catalog). A refresh never
replaces facts of a higher source; an inspection or an acquisition
replaces any.

### MeshiHostDisks (`mdisks`)

What meshi saw on the disks of a host's server
([below](#what-is-on-the-disks)). One for each host that a look went
through on, with the host's name and the host as its controller owner;
the API makes one with a decision without a look, for a host that has
none. `spec.decision` is a person's decision about the disks
([hosts](hosts.md#what-happens-to-a-servers-disks)), or that of the account's rule
for [new servers](#new-servers): `text`, ump's
decision as JSON, at most 64 KiB, its `hash`, the `survey` hash it was
made from, `free`, `source` (`Person`, `Same`, `Policy` or `Release`),
`like`, `policy`, `by`, `at`, `expires`, `note` and `usedBy`.
`status.survey` has `format`, `at`, `from` (`Running` or `Rescue`),
`operationID`, `hash` and `text`, the survey of ump's `pkg/disks` as
JSON, at most 256 KiB. It is text and not schema, as its shape is ump's:
a format that this meshi's ump does not know, or a text that it cannot
read, counts as not looked at. `status.lastCheck` is the last look
compared with the decision, or with the look before: `operationID`,
`at`, `result` (`Same`, `Different` or `Refused`), the hashes of the
decision and the survey, up to 32 `differences`, and with the way `keep`
the installer's `plan`, ump's JSON of at most 128 KiB. `status.written`
is what an install that took the decision may write to (`operationID`,
`at`, the `disks` by their identities, the partition `tables`, with the
way `keep` the `places` it formats), as ump's checkpoint names them;
meshi adds each disk's key and model from the decision's disk with an
identity in common, or the only one of the same size and use. Its `run`
is how far an install that keeps the data came, where it wrote and did
not go through.
`status.afterwards` is the look after an install (`operationID`, `at`,
`result` `Passed`, `Failed` or `NotLooked`, and what is `missing`)
([OS installs](#os-installs)). `status.claimed` is what a cluster's installs took
([below](#installs-for-the-machine-that-claimed-the-host)), and its `erase` how far the
erase of that is ([below](#giving-a-claimed-host-back)).

It is a kind of its own because of its size: every list, watch and write
of a host would carry it otherwise. The host has the summary for those,
`status.disks`: `word`, `sentence`, `count`, `size`, `at`, `from`,
`shape` and `reason`, and of the decision `decision`, `way`, `by`,
`decidedAt` and the `gate`; and the condition `DisksFree`.

### MeshiOSProfile (`mosp`)

An OS profile of your own ([profiles.md](profiles.md)): `spec.yaml` is
one ump profile as ump writes it, at most 65536 bytes, and the
object's name is the profile's. The spec is the YAML, not its fields: the
format is ump's, with comments people keep, and a field ump adds needs no
new CRD. `status` has the condition `Valid`, the OS, its family and
architectures and the first line of the description. The status is for
display: whatever installs a profile has to load and resolve it again.
A profile belongs to a namespace and is for the hosts there. The
published profiles are not copied into objects; every replica reads them
from ump's storage.

### MeshiCluster, MeshiMachineTemplate, MeshiMachine

The kinds for Cluster API ([reference](reference.md#meshicluster)). They live
in the namespaces of clusters, not in the inventory's, and only on
Kubernetes. Their CRDs carry two more labels: which of their versions is for
which contract of Cluster API, and the one by which clusterctl knows the
objects of a cluster.

## Components

```
cmd/meshi/              main: flags, then internal/manager, or internal/command
api/v1alpha1/           CRD types and shared helpers (generated deepcopy)
api/auth/v1alpha1/      MeshiUser, MeshiRoleBinding, MeshiSession (auth.meshi.zhurko.de)
internal/manager/       the manager: controllers, API server, audit log, the sign-in stack
internal/command/       meshi's commands for a database of its own, and the socket to a running meshi
internal/version/       the version, stamped at build time
internal/ispclient/     ump adapter: account + Secret -> ump provider (cached)
internal/controller/    MeshiAccount (sync worker), MeshiHost (operations) and MeshiOSProfile (checks) reconcilers
internal/osprofile/     OS profiles: ump's storage (cached), the profiles meshi offers, key references, checks
internal/inspect/       SSH hardware inspection: run read-only commands, parse; ump's look at the disks
internal/hostdisks/     what is on a server's disks, between ump's survey and what meshi keeps of it
internal/clusters/      MeshiCluster and MeshiMachine reconcilers, for Cluster API
internal/sshkey/        account SSH keys: generate, describe (public line, fingerprints), load from the Secret
internal/sshlogin/      what meshi logs in to a server with: whose login, with which key or password; the shell of a terminal
internal/fakehetzner/   fake Hetzner Robot and Cloud APIs (tests, dev server)
internal/apiserver/     REST API (docs/api.md), the request pipeline, permissions, live events, the UI's files
internal/auth/          sign-in: principals and permissions, tokens, sessions, providers, local users, audit
internal/secrets/       the secret store seam: references, Store, the kubernetes and memory backends
internal/authtest/      end-to-end tests of sign-in: the real manager on each store, several replicas
internal/sqlstore/      meshi's objects in SQLite, behind the Kubernetes client (--database)
internal/inprocess/     a Kubernetes client configuration whose requests a handler in this process answers
internal/leader/        which of several meshis on one database runs the controllers
internal/sdnotify/      tells systemd that meshi is ready, or stops
internal/testenv/       the store of the tests: envtest, SQLite or PostgreSQL
internal/testpostgres/  databases for the tests on a PostgreSQL server
internal/testport/      ports for the programs that tests start
ui/                     web UI (Vite, React, TypeScript), embedded with go:embed (ui/embed.go)
hack/devserver/         local stack: a database or an envtest API server + fakes + meshi, for `make dev` and e2e
hack/authconfig/        checks the auth.yaml the chart renders with meshi's own loader
charts/meshi/           Helm chart
packaging/              the deb and rpm packages, the service, the archives of a release, and their tests
deploy/compose/         the files for Docker Compose, and their test
config/crd/bases/       generated CRDs (controller-gen); copied into the chart, embedded for internal/sqlstore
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
`sync-requested` annotation has a new value, or when spec changes; at
most two accounts sync at once, `MaxConcurrentSyncs`, which has no
flag):

First `status.ssh`: with `inspection.sshKeyRef`,
the reconciler loads the key with `sshkey.Load` through the API reader
(no cache, no Secret watch, no new RBAC) and describes it; a problem
with the Secret becomes `status.ssh.message`, an error reading it
leaves `status.ssh` as it was. Without `sshKeyRef`, `status.ssh` goes.
`status.ssh.atISP` stays while the key has the same SHA256 fingerprint
and `registerKey` is on, and goes in every other case.
It is patched only when it changed, before the paused and not-due
checks (a paused account's in its Paused patch), and touches no sync
field. A change to the account's ssh-key annotation wakes the
reconciler, so a new key from the API shows at once. Then:

1. Paused: set Synced=False/Paused, requeue nothing.
2. Build the provider (Ready condition); on error Ready=False with the
   reason and message, Synced=False/ProviderNotReady, requeue with
   backoff (10s doubling up to the interval).
3. `List` the account's machines. On error: Synced=False,
   `lastSyncError`, requeue with backoff (5m for rate limits, HTTP 429
   or Robot's `RATE_LIMIT_EXCEEDED`); HTTP 401 also sets
   Ready=False/AuthenticationFailed; hosts are left as they are.
4. With `inspection.registerKey`, keep the account's key at the ISP
   ([below](#the-key-at-the-isp)).
5. For every machine: create the MeshiHost if missing (spec, system
   labels, hostLabels, owner reference) and patch its status: provider
   info, addresses, power (from the machine's status: running -> on,
   off -> off, else unknown), price, lastSeen, firstSeen, Listed=True,
   Acquired ([acquisition](#acquisition)), phase.
   hostLabels keys that are meshi's or invalid, and values that
   are not valid label values, are not applied (and removed where an
   earlier sync applied them). A host whose details were never read
   gets a `refresh` operation request (annotation) so the host
   controller reads them; with `inspection.auto`, a host that is due
   gets an `inspect` request ([auto inspection](#host-controller-meshihost-reconciler)).
   Once all hosts are written, those whose acquisition is due get an
   `acquire` request, as many as [the queue](#the-queue) admits.
   A host an operator deletes during the sync does not fail it; the
   next sync creates it again. An archived host gets its status
   (provider info, addresses, power, lastSeen, Listed=True) but no
   owner reference, refresh or inspect. A host without an owner is
   adopted with a patch locked to its resourceVersion, so one archived
   during the sync is not owned again.
6. Every host of the account the listing did not have: Listed=False
   (reason NotListed), phase Missing (an archived host stays Archived,
   with no NotListed event, and is not counted in HostsMissing). meshi
   never deletes it. A listing that says it left kinds of servers out
   (ump's `Partial`) makes none Missing.
7. Status: Synced=True, lastSyncTime, hosts, capabilities,
   `acquisition.enabledSince` (only once every host update went
   through), and `observedGeneration` the generation the sync started
   from: a spec that changed during the sync is synced again at once.

An account that is deleted during its sync ends it: there is no status
to write, no error in the log and no other sync. The account's status is
written only to the account that was synced (`patchAccount` compares the
UID): one that somebody made anew under the same name meanwhile begins
with a sync of its own.

#### The key at the ISP

`syncKey` (`internal/controller/account_key.go`) runs in every sync whose
listing went through, for an account with `registerKey`, `sshKeyRef` and
a key that meshi can read, before the hosts are written: a host that
cannot be updated does not keep the key from the ISP. One look in each
sync costs one request, and needs no rule about when a look is due and no
record of the last answer. A failed try, new credentials, a key that
somebody removed and a restart of meshi all heal at the next sync.

- All of it runs in `ispclient.Account.Change`, as a rescue boot arms with
  it: two of one account at once would both find the key missing.
- It reads the account once more past the cache, and stops when the
  setting is off by now or the account is paused, deleted or another one
  of the same name: the listing, and the wait for another change of the
  account, may have taken minutes.
- It loads the key with `sshkey.Load`, not from `status.ssh`, and calls
  ump's `provider.KeyRegistrar`. ump looks for the key by its fingerprint
  and adds it when it is not there. When the ISP answers that the key, or
  its name, is there already (HTTP 409), another account or another meshi
  has just added the same key: a second call finds it.
- The name is `keyName(account, md5)`: `meshi-<namespace>-<account>-` and
  the first 8 digits of the MD5 fingerprint, which both ISPs show. So two
  keys have two names, also after an account was deleted and added again
  under its name. Rescue boots and installs use the same function. A key
  that is there under another name keeps it.
- One status patch, locked to the resourceVersion and with a context that
  outlives the sync, writes `keysAtISP` (a key that this call added, or
  one that has exactly meshi's name for it, as after a stop of meshi
  before the write) and `ssh.atISP`, the latter only while `status.ssh`
  still has this key and the setting is on.
- A failure is `atISP.message`, the event `KeyNotRegistered` and a log
  line, each only when the message is new. It never changes `Synced`,
  never ends the sync and never moves the next one. The name of an
  earlier look stays when the ISP did not say anything about the key: a
  rate limit, a 5xx, no answer. Without an earlier look, the setting
  having just been turned on, it is the one in `keysAtISP`. When the
  sync's own context ended and no key was added, nothing is written.
- A key that was added is the event `KeyRegistered` and the audit event
  `account.key.registered`, recorded before the status is written.

"New key…" changes the Secret and an annotation, not the generation. So
after a sync that went through, `nextSync` is now when `registerKey` is
on, `status.ssh` has a key and `atISP` is absent. This does not loop: a
reconcile follows a change of the spec or the annotations, or the
interval, never a status patch. The API writes `sync-requested` with new
credentials, as a changed Secret wakes nobody.

### Host controller (MeshiHost reconciler)

Runs operation requests (`meshi.zhurko.de/operation` annotation, an
`OperationRequest`), one per host at a time, several hosts at once
(`--max-concurrent-operations`, default 4: the reconcile workers, so
the number of operation steps that run at once).

The actions are a table in `api/v1alpha1` (`LookupAction`): each
action's permission of the API (`hosts.operate`, or `hosts.update` for
one that changes a setting at the ISP, takes a host as it is or leaves a
server alone, or `hosts.install` for one that frees a held host), its
provider capabilities and the parameters it takes, each with a check
that may normalize the value, whether a request of the API must name the
host (`Confirm`) and whether it never runs on a claimed host
(`Unclaimed`; an `install` does [for its
machine](#installs-for-the-machine-that-claimed-the-host)), and its steps (`Steps`, each with a name and a time
limit), cleanup steps (`CleanupSteps`) and, for several steps, a
`Deadline`; `Queued` marks an action whose requests by meshi itself are
counted ([the queue](#the-queue)), `HostOnly` one that changes only the
MeshiHost ([holds](#holds)), and `SparesHeld` one that never runs on a
server that somebody left alone. `acquire-rescue` and `install` have
steps of their own ([acquisition through the rescue
system](#acquisition-through-the-rescue-system), [OS
installs](#os-installs)). Every other action has one
step named after it, with the limit of 10 minutes (`inspect`: 2 minutes
15 seconds, `acquire`: 4 minutes 15 seconds, 75 seconds of each for the
[look at the disks](#what-is-on-the-disks); `accept`, `hold` and
`release`: 1 minute). `ActionInfo.Check` holds the rules: step names of
`^[a-z][a-z0-9-]*$`, at most 32 steps and 16 cleanup steps, a deadline
exactly when there are several steps, one step and no capability with
`HostOnly`. An
`OperationRequest` has `params`, a map of non-secret strings
(`CheckParams`: at most `MaxParams` = 16, names
`^[a-z][a-zA-Z0-9]{0,31}$`, values of at most 256 bytes of text, only
those the action takes, the required ones present);
`ParseOperationRequest` refuses a request whose parameters fail, so the
API and the host controller check alike. The API checks the route's
`hosts.operate`, then the parameters, then the action's own permission
and `hosts.force` for `force` (`403`), and answers a problem with the
parameters (`422`) only after those; its `api.write` event records the
`action`, `force` and the checked `params`, also for a `403` of the
action's permissions.

- `refresh`: ump `Describe` -> `details`; ump `Hardware` -> `hardware`
  unless a higher source has it; `detailsUpdated`, Described condition.
  ErrHardwareUnknown is not an error. Where the provider has the `rdns`
  capability, ump `ReverseDNS.PTRs` -> `reverseDNS`; a failure of
  that read leaves the entries as they were and is noted in the
  message, not an error.
- `inspect`: SSH inspection with the [host's own
  login](#a-hosts-own-login), or else with the account's inspection
  settings -> `hardware` (source ssh), `inspection`, Inspected condition.
  With the account's settings, the key
  first, then the password (password and keyboard-interactive) in one
  connection; the password only to the recorded host key unless
  `passwordToNewHostKey` (else, with a password only, `HostKeyUnknown`
  and no connection; with a key as well, the key alone); a refused
  login is `LoginRefused`, and so is one whose password the server wants
  changed first. A `passwordRef` that an account of the namespace names
  as `credentialsRef` is `SecretNotAllowed`. For an
  account with a password, an error holds the server's words only from
  a connection in which the password went to the server, and not when
  they hold it; an answer that holds the password, in any letter case,
  is refused: the script's sections as sent and the facts as recorded
  (`inspect.Run`). A server that was left in the rescue system is read
  there while it runs it ([below](#a-server-that-waits-there)); so it is
  with `acquire`.
- `acquire`: the login of `inspect`, with the script's acquisition
  mode; `hardware`, `inspection` and the Inspected condition as
  `inspect` writes them, then the checks, the record and the Acquired
  condition ([acquisition](#acquisition)).
- `acquire-rescue`: the same in the provider's rescue system
  ([below](#acquisition-through-the-rescue-system)).
- `accept` (param `note`): Acquired=True/Overridden and the record's
  `override`; asks neither the server nor the provider anything.
- `power-on`, `power-off` (ACPI), `power-off-hard`, `reboot` (ACPI),
  `reset` (hard): ump `Power`. Refused on a claimed host unless
  `force`. The host's power is read again after the action. On a server
  that waits in the rescue system the write of `Running` says that it
  leaves it ([below](#a-server-that-waits-there)).
- `set-rdns` (params `ip`, `name`): checks that `ip` is one of the
  host's public addresses (`HasAddress`: the IPv4, inside the IPv6
  prefix, or an address `reverseDNS` lists), then ump
  `ReverseDNS.SetPTR` (an empty name removes the entry), then reads
  the entries again until the change shows, every 2 seconds for at
  most 20 (Hetzner Cloud applies it in an action ump does not wait
  for; after a removal, only no name, or Hetzner Cloud's default name
  of an IPv4 address, counts as shown: any other name is the one the
  address had, whatever `reverseDNS` recorded), and records them in
  `reverseDNS`. A failed
  read after the change is noted in the message; the operation
  succeeded. Robot's provider keeps the account's list of entries once
  read, so the change and the reads of that list are kept apart
  (`ispclient.Account.Change` and `Read`, a lock per account shared by
  the providers built for it): a read that overlapped the change could
  keep the list from before it. Robot's list is read again once only;
  when it does not show the change, the account's provider is built
  again (`Cache.Rebuild`), so the next refresh reads the list afresh.

An operation that finds the architecture (a refresh's hardware, an
inspection, an acquisition) sets the `meshi.zhurko.de/arch` label when
the host has none.

Flow: parse the request (bad request: Failed with the parse error,
annotation removed); if `status.lastOperation.id` is the request's and
its state is final, remove the annotation; else set Running (with
startedAt), run with a timeout (10 minutes), set Succeeded or Failed
with the message, then remove the annotation. Waits keep the request
and set state Pending with a message saying why:

- Paused accounts: the request waits (requeue in 1 minute) until the
  account is resumed, unless it is a `hold` or a `release`
  ([holds](#holds)). An `acquire` of meshi's own ends instead, with
  `skipped: the account is paused`: waiting, it would hold a place in
  [the queue](#the-queue) that all accounts share.
- Rate limits: a `refresh`, power or `set-rdns` operation the provider
  refuses for its rate limit (HTTP 429, Robot's `RATE_LIMIT_EXCEEDED`),
  or an `acquire` that has to ask it for the hardware, goes back to
  Pending (`... hit the provider's rate limit (...): the operation runs
  again in 5m0s`) and runs again after 5 minutes. An action the
  provider accepted, where only waiting for it to finish failed
  (`provider.ErrActionAccepted`), is never sent again: it ends Failed
  and asks the operator to check the power first.

A manager that stops mid-operation (a rolling upgrade, a lost leader
lease, a crash), or cannot record the outcome, leaves the request and a
`Running` lastOperation. When the request is taken up again (by the next
leader, or after the failed write), the actions of an explicit allowlist
(`repeatableActions`: `refresh`, `inspect`, `acquire`, `accept`,
`power-on`, `power-off`, `power-off-hard`, `set-rdns`, `hold`,
`release`) run again (a second run does no harm). Every other action, a
`reboot`, a `reset` and any action added later unless it is put on the
list, may have reached the provider already and is not sent again: it is
recorded as Failed (`interrupted: meshi stopped or lost its connection
to the API server while the reboot ran, ...`; startedAt kept) and
removes the annotation.

A request whose annotation is removed before it finished is closed:
a Pending lastOperation becomes Failed (`cancelled: the request was
removed before the operation ran`), so removing the annotation
withdraws a request waiting on a paused account or a rate limit; a
Running one left by a stopped manager becomes Failed (`interrupted:
the request was removed while the operation ran and meshi was stopped;
how it went is unknown`). Both record an OperationFailed warning
event. The controller writes `Running` only while the request it read
is still in the annotation (the write is locked to the host it read):
a request removed or replaced at that moment does not run. An
operation of one step that is running in this process runs to its
end.

Operations of several steps (an action whose table entry has more than
one step: `acquire-rescue`, `install` and `give-back`; a test action `test-steps` registered only
in the controller package's `TestMain` exercises what it does not). The
code of each step is in `internal/controller/steps.go` (`stepsTable`; a
unit test checks it against the action table): its run, its resume rule,
and for a cleanup step what it leaves when it cannot finish.
`lookupAction` is a variable there, as in the API, so that tests can add
actions.

- **The record.** `startSteps` writes `Running`, `startedAt`, the first
  `step`, `params` and `force` in one patch. Before a step does
  something at the ISP that must not go out twice, it calls `record`: a
  fresh read and a patch locked to its resourceVersion that sets
  `stepStartedAt` once, appends the step to `started`, and writes the
  `checkpoint` (at most 64 KiB) and `progress` (at most 1024
  characters). A step that only reads, or may simply run again, need not,
  and is then missing from `started`. A step that waits long writes a
  progress line of its own in between (`progress`), which records
  nothing. The record gives up when the operation is no longer at that
  step, when [another process](#two-processes-at-one-operation) is at it,
  or (forward steps only) its request was removed or replaced or
  the host archived meanwhile; the step then does nothing. When the API
  server does not take the record, the step does nothing either and
  fails, and the cleanup is chosen from the record that is there.
- **The outcome.** A step answers next (the next step, with its
  checkpoint and progress), done (`Succeeded`), look again after a
  while (the step and its `stepStartedAt` stay, so its next run resumes
  it by its rule; a reconcile that comes earlier, after an annotation
  change, does not shorten the wait), or an error (`Failed` and
  cleanup). Every decision reads the host past the cache first.
- **Resume rules.** A step that finds `stepStartedAt` set after a
  restart did not see itself end. `Repeat`: it runs again. `Check`: a
  check says done (next step), not done (it runs again), or cannot tell
  (`Interrupted`, cleanup). `Own`: the step's run reads its own
  checkpoint and decides. `None`: `interrupted: meshi stopped during
  <step> of <action>, after it may have reached the ISP`, cleanup.
  Cleanup steps are never `None`.
- **Limits.** Each step runs with its own time limit (default 2
  minutes); over it, the operation times out (`TimedOut`). The
  operation's `Deadline` counts from `startedAt`, also while a step
  waits. A rate limit (`isRateLimited` without `ErrActionAccepted`)
  keeps the operation `Running`, clears `stepStartedAt`, writes the
  progress, records an `OperationWaiting` event and runs the step again
  after 5 minutes.
- **Cleanup.** A failure, a time-out, a cancel (the request removed, or
  replaced by another ID), an archived host or an interruption ends the
  forward steps: the action's `cleanup` chooses the cleanup steps from
  the record (`started` and the `checkpoint`), and
  `lastOperation.cleanup` records the reason, the message (at most 3
  KiB, so that how the cleanup went fits behind it), the steps and
  `startedAt`. Each cleanup step runs as a
  forward step does; one that fails runs again each minute
  (`CleanupRetry`), or as much later as it says, until `CleanupTimeout` (30
  minutes). An action may say of
  its record that the server is owed a start (`owes`): then until `StartTimeout`
  (6 hours), every 5 minutes after the first 30, and for `CleanupTimeout` at
  least from when a meshi that was stopped goes on with it (`outOfTime`): the
  server may have gone off meanwhile, and nobody asked for its start yet. Since
  when this meshi runs a cleanup it holds in memory only. The operation
  then ends `Failed` with the forward message and `; cleanup: done`, or
  `; cleanup did not finish at <step> (<why>): <what it leaves>; see
  troubleshooting` (also when the account is gone: `meshiaccount ...
  does not exist`). A cleanup is not cancelled: the annotation is not
  read during it, and a new request waits until it ended (the
  controller requeues itself when the annotation holds another
  request).
- **The worker rule.** A reconcile runs one step and returns; the
  operation is requeued (after a second, or the wait of a look again,
  a rate limit or a cleanup retry), so a worker of
  `--max-concurrent-operations` is held only while a step runs.
- **Pause and archive.** A paused account holds back operations that
  have not started, but `hold` and `release`; one of several steps that
  has started goes on to its end or its cleanup. An archived host
  starts none; one of several steps under way when its host was archived
  runs only its cleanup.
- **Cancel.** The API's `DELETE
  /api/v1/hosts/{namespace}/{name}/actions/{id}` removes the request
  with a JSON patch locked to the host it read, after the action's
  permission and, on a claimed host, `hosts.force` (`cancellable`, asked
  again on every fresh copy); `409` for a cleanup and for a running operation of one
  step, and for some requests [after a failover](#after-a-failover) of
  PostgreSQL. The removal triggers a reconcile (`AnnotationChangedPredicate`).
- **`StepsActive` and `OperationActive`.** `StepsActive(h)`:
  `lastOperation` is `Running` with a `step`, an operation of several
  steps under way, forward or cleanup, whose request may be gone.
  `OperationActive(h)`: a request in the annotation, or `StepsActive`.
  The API's action and archive checks, the sync's `requestOperation`,
  `inspectionDue` and the refresh of new hosts, the host controller and
  the delete checks use them: while a host cleans up after a cancel,
  the API refuses new requests and archiving (`409 ... is cleaning up
  after <action>; wait for it`), and refuses to delete the host or its
  account while an operation of several steps is under way or
  requested.

#### Two processes at one operation

One process of meshi runs the operations. But for a moment two may believe
that they do: one that was paused, or cut off from the API server, goes on
where it was, while another one has taken over. Both must not send the same
reboot, or start the same installer twice. So everything that restarts a
server or writes to it is sent only after a write of `lastOperation` that says
so, and that write goes only over the record this process knows
(`internal/controller/taken.go`):

- An operation of one step begins, or is taken up again, only over the
  `lastOperation` it was decided on. Its end and its waits are written only
  over the `Running` that this process wrote.
- Before a move of meshi's own begins, meshi logs in to the server once more
  ([new servers](#new-servers)). What that finds, and why a move does not begin, is
  written only over the `lastOperation` that the move was decided on (`over`). The
  login takes a while, and another process may have begun the move meanwhile, or ended
  it.
- A run of a step writes only over the `stepStartedAt` and the `checkpoint` it
  found, or over those it wrote itself. This is true of its records, its
  progress lines and its end. A write that failed counts as its own, until a
  later one is stored: only the answer may be lost.
- Before a step, the phase of the host may have to be written (`keepPhase`). Where
  that write finds another record than the one this process has read, no step runs.
- A `MeshiHostDisks` does not say who runs the operation. So an operation reads
  the host again before it writes there, and writes only while the operation is
  its own, and only over the copy it read before that. Otherwise a process that
  wakes up late could mark a decision as used, and disks as written to, for an
  install that was cancelled. The next install would then not compare them with
  the decision.
- A command that does no harm twice, but does where it comes late, has no write
  before it: the host is only read again, past the cache (`still`). There are two.
  One makes the disks of a server that waits writable again
  ([keeping the data from there](#keeping-the-data-from-there)). The other turns
  password logins off in the rescue system that a new server was handed over in.

Where another record is there, this process stands aside. It sends nothing,
writes nothing and tells nobody of a failure; the operation goes on in the
other process. It looks at the host again after a minute, for an operation of
one step after as long as that may run, and later while the record moves. When
nothing moved by then, nobody runs the operation any more, and it is taken up
as after a restart.

One process alone never stands aside for its own writes: it decides on a copy
read past the cache, so that a late cache changes nothing.

This does not catch everything. A request that was on its way when its process
was paused cannot be called back. And a process that reads the host after
another one recorded the start of a step cannot tell that one from a process
that crashed: it goes on by the step's resume rule. Two that go on with the same
step at the same time are caught only where their records differ.

Auto inspection: when the account's inspection has `auto` set, the sync
worker, at each sync, asks for an `inspect` of every host that is
listed, on, has an IPv4 address, has had its details read, has no `ssh`
hardware, is not archived, claimed or held, has no operation request,
whose Acquired condition is not False (its acquisition reads the
hardware too), whose server was not [there
before](#servers-that-were-there-before) (a person looks at that one
first), and whose last inspection did not fail within the hour.
It checks that on the copy the request is written to. A host that is
held after that (with kubectl, while the request waits for a worker or
for a paused account) is not inspected: before meshi's own `inspect`
runs, the host controller looks on the host's fresh copy for a hold and
for the mark of a server that was there before, and the operation ends
Succeeded with `skipped: <why>`, without a login and without a history
entry.

Every reconcile also recomputes `status.phase` (the operators change
`maintenance`, `archive` and, with kubectl, `hold`, a machine sets
`consumerRef`), records the Archived or Restored event, removes the
account's owner reference and the login from an archived host (one
archived with kubectl), says anew what a host waits for that waits for its
acquisition, and deletes the Secret of a login that is gone (`tidyLogin`).
That comes last, so that a Secret meshi may not delete holds up nothing
else. An operation request on an archived host ends Failed (`the
host is archived: ...`) without running.

### Holds

`spec.hold` keeps a host as it is. Whatever installs on a host or claims
one has to ask `IsHeld` first; today that is the queue of acquisitions
(`notDue`), `inspectionDue` and the start of an inspection meshi asked
for before the hold (`inspectionWaits`), and the CRD's rules stop a claim.
`acquire-rescue` and `install` restart the server, so nobody runs them on
one that is left alone (`SparesHeld`): the API and the controller ask
`LeftAlone`, which is true for every reason but `Install`, where meshi
knows what runs. The host controller writes it for the actions `hold` and
`release`, only for a person's request (`internal/controller/hold.go`);
meshi asks for neither by itself. An `install` takes a hold of its own
in its first step, reason `Install`, keeps the one before in its record,
and its cleanup puts that back or removes its own. That of an install for a
claimed host's machine goes once it went through
([below](#installs-for-the-machine-that-claimed-the-host)).

- **`hold`** (param `note`, optional) sets the reason `InUse`, the
  request's ID, who asked and when, with a merge patch locked to the
  `resourceVersion` it checked (`HoldProblem`: not claimed, not held) and
  with strict field validation: a CRD without `spec.hold` fails the
  operation instead of dropping the field. A claim made meanwhile is a
  conflict, and the check runs again on a fresh copy. A second run after
  a restart finds its own operation ID in the hold and changes nothing.
- **`release`** removes `spec.hold`, whatever its reason. A host that is
  not held any more when it runs is released: the operation ends
  `Succeeded`, so a second run does too. On a claimed host it is refused
  (`ClaimedRefusal`), held or not: before it writes the decision about the
  disks, and on the copy of the host that it writes to. The claim and the
  decision stand on two objects, so the host is read past the cache right
  before each write of the decision, by the API too, and by the rule for
  new servers. What a release wrote before the claim came stays: it ends
  `Failed` then, and so does its second run after a restart, with the hold
  gone or the decision written.
- **`HostOnly`.** Both ask neither the server, the provider nor the
  account anything, so the controller does not read the account: they run
  while it is paused or gone, and on a `Missing` host. They run as any
  operation otherwise, one per host at a time, with a history entry, an
  event and a `lastOperation`. The API refuses them while any operation
  of the host is requested or under way, and names who asked for it.
- **Reasons.** A reason is a word the CRD checks by its form, not a
  list, so a later release can add one without a CRD change and an older
  meshi still treats such a host as held. `install` writes `Install`, and a
  give-back that did not erase everything `GivenBack`.
- **The sentences** that say who holds a host, since when and why
  (`HeldText`, `HeldRefusal`, `HoldProblem` in `api/v1alpha1/hold.go`)
  are shared by the API's refusals and the controller's; the UI has the
  same words for the hosts it shows (`ui/src/lib/hold.ts`).
- **Deleting.** The API refuses to delete a held host and its account, in
  the same checks that refuse a claimed host. A delete of a held host with kubectl is
  not held back; only a claimed one has a finalizer.

### A host's own login

`spec.login` is how meshi logs in to one server's own system, instead of
the account's `inspection` ([hosts](hosts.md#a-server-with-a-login-of-its-own)).
`api/v1alpha1/login.go` has what every part asks for: who logs in and on
which port (`LoginUser`, `LoginPort`: the host's login, else the
administrator of a system meshi installed, else the account's), which host
key it must see (`KnownHostKey`), and whether there is anything to log in
with (`NoLogin`). `internal/sshlogin` puts that together with the keys and
passwords for a login (`Logins.Target`), and `inspect.LogIn` logs in with
it: it refuses another host key before anything is sent, and leaves out of
its errors what may hold a password.

- **As a whole.** A login does not take its missing parts from the account.
  With the account's password and only a port or a host key of the host,
  whoever may change hosts would choose where the password goes that opens
  every server of the account.
- **The Secret** `<host>-login` has the password or the private key
  (`internal/hostlogin`). Its name is fixed, and its key `login` says which
  login it is for (`LoginText`: kind, user, port, host key). `Load` gives
  what is in it to no other login, so that a change of the host alone cannot
  redirect it. The API writes the host first and the Secret right after it;
  `Load` therefore reads one that is missing or for another login a second
  time after 2 seconds.
- **Two recorded host keys.** What a login of the host's own saw goes into
  `status.inspection.loginHostKey`, never into `hostKey`: the account's
  password goes to that one. A login of the account's that goes through
  writes `hostKey` and clears the other. Neither field takes the key of a
  system that runs from memory ([inspection](#inspection)).
- **Passwords that it does not send.** The server may know the account's
  password too. `Target.OtherPasswords` names those: with a login of the
  host's own the account's, and in the look before an install that keeps the
  data both. `inspect` then shows none of the server's words, and refuses an
  answer that holds one of them. One that cannot be read ends the login
  before it begins (`sshlogin.UnknownPassword`), since nothing the server says could
  be recorded.
- **Which keys say what.** `HostKeys` are all the keys known of the
  server's own system: the confirmed one, `loginHostKey` and `hostKey`. A
  system that shows one of them is the server's own, and no rescue system.
  `SeenHostKeys` are the two that a login saw. Only they may prove that a
  system is *not* the server's own, or that it is the one to shut down: a
  key that a person confirmed may be wrong.
- **What removes it.** `finishSteps` removes the login in a write of its
  own before it writes the end of an operation, when the action says that
  the old system is gone (`actionEnds.systemGone`; of an install
  `oldSystemGone`: the new system answered, or the disks may have been
  written and nothing says that the old system runs: neither `OldSystem`,
  nor a start from the disks before the installer was done). The archive
  removes it in the same write, through the API; for a host that was
  archived with kubectl, `tidyLogin` does. That runs only while no
  operation is under way, so an operation keeps the login to its end. Its
  port tells the old system: a last step that runs again without it would
  take a server that runs for one that does not answer, and reset it. The
  Secret goes after that, and only one that meshi made for this very host
  (`hostlogin.Managed`: its labels, and the host's UID as owner).

### Inspection

`inspect.Run(ctx, Target{Address, Port, User, Signer, KnownHostKey, Mode})`
dials with `golang.org/x/crypto/ssh`, checks the host key (the first
inspection records its SHA256 fingerprint in
`status.inspection.hostKey`, or in `loginHostKey` with the host's own
login, for a host certificate the fingerprint of
the certificate's key, so a renewed certificate is the same server; a
different key later is refused with an error saying so, never
accepted), runs one POSIX shell script of read-only commands
(`inspect.Script`, sent to `sh -s` on its standard input, in the C
locale) and parses its sections: `id -u` (root or not), `uname -m`,
`nproc` (or `getconf _NPROCESSORS_ONLN` where nproc is missing),
`lscpu -J` where present, `/proc/cpuinfo`, `/proc/meminfo`, `lsmem -b
--summary=only` (the memory installed; MemTotal of /proc/meminfo where
lsmem is missing), `lsblk -J -b -d -o
NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL,WWN,REV` (the same without
`WWN,REV` where lsblk refuses them), `dmi` (a `name=value` line per
file of `/sys/class/dmi/id`: sys_vendor, product_name, product_serial,
product_uuid, board_vendor, board_name, board_serial, bios_vendor,
bios_version, bios_date; an unreadable file, such as the serials and
the UUID for a user other than root, gives an empty value),
`firmware` (`uefi` when `/sys/firmware/efi` exists, else `bios`), `root`
(`memory` or `disk`, or `unsure` where the system cannot tell), and
`/sys/class/net/*/{address,speed}` of the interfaces that have a
`device` (physical ones). Disks: lsblk's type disk; nvme (TRAN nvme or
name nvme*), ssd (ROTA 0), hdd (ROTA 1); loop, ram, zram, nbd, sr, fd,
md and dm- devices and empty ones are left out. DMI values are trimmed,
cut to 256 bytes, the makers' placeholders and all-zero or all-F UUIDs
left out; the UUID is lower-cased and kept only in its usual form
(8-4-4-4-12 hex digits). Timeout 60s, for the login and this script;
then comes the [look at the disks](#what-is-on-the-disks) with its own
time (`inspect.Timeout` is both). Parsers are pure functions,
tested on recorded outputs (`internal/inspect/inspecttest/recordings`).
The host controller refuses an answer whose facts take more than
`MaxHardware` (256 KiB) as JSON: with more, the host's object could grow
past what Kubernetes stores, and no write of its status would go
through.

The script has two modes. `ModeInspect`, the zero value and what
`inspect` runs, sends `sh -s`. `ModeAcquire` sends `sh -s -- acquire`
(the same script, within 3 minutes from dial to its end;
`inspect.AcquireTimeout` has the look at the disks too) and adds two
sections, run only when `id -u` is 0: `bmc`
(present `yes` for an SMBIOS type 38 entry or an IPMI device, `no`
when `/sys/firmware/dmi/entries` lists neither and there is no device,
else `unknown`; `ipmitool lan print` only where a device exists, cut
to its `MAC Address` and `IP Address` lines) and `health` (for each
whole disk `lsblk -d` lists, at most `MaxHealthDisks` (64), none
started after `HealthBudget` (60s) of health checks: `smartctl -n
standby -H -A`, else `nvme smart-log` for an NVMe disk; its output cut
to the overall-health, `SMART Health Status`, `Critical Warning` and
`Device is in` lines, then the exit status). Every `ipmitool`,
`smartctl` and `nvme` call runs under `timeout -s KILL` with
`CallLimit` (10s) and `</dev/null`, and none runs where `timeout` or
`date +%s` is missing. No module is loaded, nothing installed, no
self-test started, no disk woken from standby. A disk's health is
`ok` (PASSED or OK, and an NVMe critical warning of 0), `failed`
(FAILED, `smartctl`'s exit status bit 3, or a non-zero NVMe critical
warning, whose bits the message names) or `unknown` with the reason.
A FAILED line or an NVMe critical warning counts whatever the exit
status. Otherwise 124 (GNU `timeout`'s status for a call it ended) and
137 (128+9, where its KILL ended `timeout` too) read `timed out`. Bit 3
counts only in a status `smartctl` gives itself: below 124 and without
bits 0 and 1; the other statuses of 125 and up are `timeout`'s own
failures, a command that cannot start, or a signal, and read
`no answer`. The
BMC's MAC and IPv4 address are kept only as parsed values, never as
the lines. `Result.Readings` says what the facts were read from:
`Root`, `MemoryFrom` (`lsmem`, `meminfo` or `""`), `DisksRead` (an
`lsblk -J` section was parsed), `InMemory` and `InMemoryUnknown` (the
section `root` says `memory` or `unsure`). Only inspections (source `ssh`) fill
the new facts. The host controller's `inspect` runs `ModeInspect`, its
`acquire` `ModeAcquire`.

**Rescue systems that meshi did not start.** The section `root` asks what
`/` is on, with ump's function `root_on` (`internal/inspect/root.go`),
from `/proc/self/mountinfo` and `/etc/ump-rescue-version`. It is a copy:
ump's library asks over a connection of its own (`install.AskRoot`), and
the answer has to come from the login whose host key is at stake. A test
compares it with the one in the ump that meshi is built with. A system
that runs from memory is a rescue system, or as good as one: its host key
ends with the next restart. With `InMemory`, `logIn` leaves the recorded
host keys as they are, and the operation's message says so (`memoryNote`).
Otherwise the next system would be refused with `HostKeyMismatch`. Where
the system cannot tell, its key is recorded, as that of any other: else a
server that never can tell would have none for good. An overlay hides where
it writes to, so a rescue system cannot tell as soon as somebody mounted a
disk there. Where that key is the first, the message says that it was
recorded (`unsureNote`). Everything else is as in any system that runs:
`via` is `running`, and the look at the disks starts nothing, as somebody
may be at work there.

**A server that breaks the protocol.** Every command of an inspection, the
look at the disks and the question for the age of a new server among them, goes
through `connection.run` (`internal/inspect/session.go`). It returns when its
context ends, whatever the server does, and the worker of the host controller is
free again. With `x/crypto/ssh` alone it would not:

- **Requests.** The library's `Session` reads nothing more that the server asks
  for after an exit status or an exit signal that it cannot read. 16 more requests,
  and the library reads nothing of the connection any more, also not that it was
  closed. So the session is opened through `listening`, which reads the requests as
  long as the session is there, and drops those that `Session` would not read.
  `Session` still says how a command ended.
- **New keys.** After 1 GiB (64 GiB with AES) the library asks for new keys. Where the
  server does not answer that, but has the library answer it 64 times more and then
  goes on sending, closing the connection ends nothing. So `ends` waits one second
  longer than the context, and then goes on without what waits there: that would stay
  until meshi restarts, a dozen goroutines and about 1 MiB. An inspection does not take
  so much, and the login of a terminal, which goes through `ends` too, neither.
- **Bounds.** `intake` counts what comes on the connection, as `sshlogin.Line` does
  for a [terminal](#terminals-on-hosts): 1 MiB until meshi is logged in, then 3 MiB
  beside the output that was read, and 512 MiB in all. Beyond that meshi reads no
  more, and the server waits until the time is over. 3 MiB from a server that sends
  its output in packets of one byte cost about 4.5 MiB of memory; the 2 MiB of text
  that SSH's window lets come would cost more than 90.
- **What stays.** The library reads its queue of 16 packets no further after a packet
  that breaks the protocol, or once it cannot send an answer. If the queue is full
  then, the goroutine that fills it waits for good, and closing the connection does not
  end it. So an inspection of such a server can leave four goroutines and up to 3 MiB
  behind until meshi restarts, and a login that the server refuses two and up to 1 MiB.
  meshi cannot end them from outside, so the bounds are what limits them. A terminal
  can leave the same four and about 5 MiB, as `Line` holds nothing back while the page
  reads.

A connection of ump's library does the same by itself, from v0.13.1 on: `ump/pkg/install`
logs in through a package of its own that reads a session's requests, waits no longer than
a second beyond the context, and bounds what comes (256 KiB until it is logged in, 512 KiB
in one try of a wait). So what meshi asks around a rescue system and during an install ends
in time, too: `install.AskRoot`, `inspect.Collect` and the look at the disks on an
`install.Client`, and what the library runs itself.

### What is on the disks

After the hardware, `inspect.LookAtDisks` runs ump's script
(`inspect.LookCommand`, with `disks.Script` on its standard input and a
marker made for this look) and has `disks.Parse` read the answer
([hosts](hosts.md#what-is-on-the-disks)). `LookCommand` is ump's
`disks.Command` in a `sh` of its own, as the login shell may be one that
does not read it as `sh` does. `inspect` and `acquire` do it
in a second session on the connection they have; `collect` of
`acquire-rescue` in the session of the rescue system, with
`Options.Rescue`. Only there the script starts arrays and volumes and
mounts file systems, read-only, as meshi booted that system itself and
nothing there uses the disks. The script has 60 seconds (3 minutes in
the rescue system), and meshi waits 15 seconds longer, as it takes back
what it mounted after its time ran out.

- **A look that fails fails nothing.** It returns a `Look` with a
  `Reason` instead of a survey, never an error: the hardware, the checks
  and the condition `Acquired` are as without it. The reasons are
  meshi's words and those of ump's parser, which names a section and a
  line; nothing of the answer is in them. An answer of more than
  `disks.MaxOutput` (1 MiB), one that holds the password meshi logged in
  with or another that the server may know (as for the
  [hardware](security.md#ssh-inspection); in the rescue system the account's
  and that of the host's own login), one that says it is
  from the other kind of system than meshi asked (`from`), and a look
  without root count as failed.
- **Where it is kept** (`internal/controller/disks.go`). First the
  survey goes to the `MeshiHostDisks`, which is made when it is missing,
  then the summary into the host, in the patch that writes the hardware.
  A meshi that stops in between leaves an older summary beside a newer
  survey. The next look puts that right, and nothing decides by the
  summary. The summary stays however the operation ends: `acquire-rescue`
  writes it with the end of `collect`, and an `acquire` that then waits
  for the provider's rate limit, or fails, keeps all that it read. When
  the survey cannot be stored, the operation goes on, and the reason says
  so.
- **What stays after a failed look.** The last survey and its summary,
  with the new `reason` beside them. Not across machines: when the DMI
  UUID that the same login read differs from the survey's, the survey is
  dropped, and the word is `NotLooked`.
- **One object per host, gone with it.** Its name is the host's, and
  before it is written meshi checks that this very host owns it: one left
  by a host of the same name that was deleted is deleted first. The host
  controller deletes the object when it finds its host gone. With
  Kubernetes the garbage collector does as much; the controller also
  catches an object that was made while its host went. An archived host
  keeps it.
- **Reading.** The cache holds the objects without the texts of the
  survey and of the decision (`withoutTexts` in `internal/manager`), so
  that a thousand servers do not fill the memory. Whoever needs them
  reads past the cache: the controller and
  `GET /api/v1/hosts/{namespace}/{name}/disks`. `internal/hostdisks` is
  the one place that writes and reads the stored form.
- **What reads it.** People, and the decision about the disks
  (docs/hosts.md, "What happens to a server's disks"): the host's
  condition `DisksFree` is judged from the survey and the decision, and
  a host whose acquisition set the gate, or an install that kept its
  data, is Pending while it is not True. A look that found empty disks
  counts as none once an install wrote to them (`status.installs` and
  `status.written` say so), and so does a decision that was made from it.
  Only the decision that this install wrote by holds as before: the next
  install goes on with it. `hostdisks.WrittenOver` says that in one place,
  for the API, the controller and the install.

### Acquisition

With `spec.acquisition.enabled` on its account, a host is `Available`
only once meshi looked at the server, or a person accepted it
([concepts](concepts.md#acquisition)). The gate is the condition
`Acquired`: `ComputePhase` keeps a host `Pending` while it is there and
False. A host without it computes as before meshi had acquisitions, so
an upgrade changes no phase. The code is in
`internal/controller/acquisition.go`, the types and the reasons in
`api/v1alpha1/acquisition.go`.

`status.acquisition` is the record: `expected` (the provider's memory
and disks, never merged with what a login found; every refresh that
reads the provider's hardware writes it), the last acquisition's
`result`, `message`, `operationID`, `by`, `via` (`rescue` through the
rescue system, `running` through the server's own) and `at`, its
`checks`, `acquiredAt`, `failedAt`, `grandfatheredAt` and `override`.
The condition says what holds now, the record what was found: turning
acquisition off changes the condition only.

#### Who writes the condition

Always in the status patch that also recomputes the phase (`setPhase`),
so nobody sees a host `Available` in between. Messages hold no times,
counts or places in the queue, so a host that keeps waiting for the same
thing is not written again.

- **The sync** (`syncAcquired`), for every listed host, archived ones
  too. Acquisition off: NotRequired. On, while the account has no
  `status.acquisition.enabledSince`: every host's server [was there
  before](#servers-that-were-there-before), and a host without an
  acquisition (no condition, or NotRequired) becomes Grandfathered when it
  computes `Available`, else Waiting. On since: such a host becomes Waiting, and
  a waiting host's message is kept current; every other reason stays.
  The sync writes `enabledSince` only when all its host updates went
  through, so one that stopped halfway is finished by the next, with
  the rule of the switch. It clears `enabledSince` before it writes the
  hosts when acquisition is off.
- **The first refresh** of a host, in the write that records
  `detailsUpdated`: Waiting, when the account has acquisition on.
- **`acquire`**: InProgress with the operation's Running, over a False
  condition only; an `Available` host stays so while a person's acquire
  runs. At its end it reads the account again. With acquisition on, it
  writes Acquired or RuledOut. With it off by then, it writes the record
  all the same, and NotRequired over a False condition only: were an
  `Available` host NotRequired before a sync saw acquisition off, it
  would wait once acquisition is on again. Every end without success (an error, the time
  limit, an interruption, a cancel) writes `failedAt`, and Failed over a
  False condition.
- **`acquire-rescue`**: as `acquire`, InProgress with its first step and
  the rest when the whole operation ended, its cleanup included. A sync
  in between leaves an InProgress of such an operation alone, whatever
  the account's setting is by then.
- **`accept`**: Overridden.
- **`inspect`** does not acquire, and gives a waiting host's condition its
  message anew, as it may say now that somebody has looked. It changes the
  reason in one case only, [below](#servers-that-were-there-before).

#### Servers that were there before

When an account's acquisition is turned on, something may run on its
servers that nobody told meshi of, so a person looks at each of them
first ([concepts](concepts.md#servers-that-were-there-before)). The code
is in `internal/controller/arrival.go`.

- **The mark.** `status.acquisition.arrival` is `Before` on every host of
  the account that is there while acquisition is on and the account has no
  `enabledSince`: the same moment that decides who is Grandfathered.
  `noteArrival` writes it with the host's status: in the sync, for the
  hosts it does not list (`markMissing`, and `markUnlisted` after a listing
  that left kinds of servers out) too, and in a first refresh that comes
  before the sync's write. `enabledSince` comes only after a sync that
  wrote every host, so none is left out: from then on a host that is new
  has no mark. Nothing takes the mark away, and nothing sets it later, but
  for acquisition turned off and on. An account that has meshi move its [new
  servers](#new-servers) marks each host: `New`, or `Before`.
- **An account that is deleted and made again** under the same name has
  its first sync while Kubernetes may still have hosts of the one before.
  They go a moment later, and hosts made after `enabledSince` would have
  no mark. So the sync leaves them out (`ofFormerAccount`: their owner has
  another UID), and fails for each listed server whose name one of them
  still takes. The next try makes the host anew, with the mark.
- **What it changes.** `waitsFor` is never "" for such a host
  (`beforeWaits`), so it is never due, whether it waits for its first
  acquisition or its last one failed. `inspectionDue` leaves it out until
  its hardware was read on the server (`LookedAt`), whether acquisition
  is on or off by then. meshi's own `inspect` and `acquire` check it once
  more when they start (`inspectionWaits`, `notDue`), as it may have come
  after the request. Until a sync has gone through, no host of the account
  is due at all (`switchedOn`), and an `inspect` that meshi asked for
  before acquisition was turned on is skipped. What a person asks for does
  not look at it.
- **After a failure.** Such a host whose acquisition failed is Waiting
  again once an `inspect` has gone through, or an `acquire-rescue` was
  cancelled and its cleanup is done (`waitAgain`): a person decides next,
  and meshi does not try again. `status.acquisition` keeps the record of
  the failed one.
- **An older CRD** would drop the field without a word, and meshi would
  log in by itself. So the writes that may set it use strict field
  validation, and the sync stops at the first host that the API server
  refuses for it (`errArrivalUnknown`). `enabledSince` stays unset, and so
  nothing is due.
- **Hosts from before the field** have none, and the accounts whose
  acquisition was on then have their `enabledSince`: they go on as they
  did.

#### The checks

Functions over what the login found, what it was read from
(`inspect.Readings`) and `expected` (`acquisitionChecks`); a further
check is a further function, and the record keeps checks by name. A host
is ruled out only by a check that failed; one that cannot tell is
`notChecked` and says why.

- `diskHealth`: a disk whose health is `failed` fails it. Not checked
  without root.
- `diskCount`: fewer disks than the provider names fail it, when the
  disks were read; more are fine.
- `memory`: less than 95% of the provider's fails it when `lsmem`
  counted it. `MemTotal` leaves out what the kernel keeps for itself,
  more than a twentieth on small servers, so too little there is
  `notChecked`.

An `acquire` asks the provider only when the host has no `expected` yet
(one call, after the login; a rate limit has it wait like a refresh).
Without hardware from the provider, the last two are `notChecked`.

#### The queue

meshi asks for acquisitions itself (`acquisitionQueue.admit` in
`internal/controller/acquisition_queue.go`), on hosts that are due
(`notDue`): Waiting, or Failed with `failedAt` an hour ago
(`AcquisitionRetry`), listed, on, with an IPv4 address and details read,
neither archived, claimed, held nor in maintenance, not one whose server
[was there before](#servers-that-were-there-before), no operation under
way, the account not paused, and something to log in to that host with:
its own login, or settings of the account. A power that is unknown does
not count as on, but for a host that the listing has as `ready`, where the
account has a key or the host a login of its own, and where the try gives
nothing away (`triesUnknownPower`): with a password beside the key,
`passwordToNewHostKey` on and no recorded host key, a server that refuses
the key would get the password. Only Hetzner Robot has that status: it
tells no power of servers without a reset, nor of those that a rate limit
cut off the listing. A login to one that is off fails, which says more than
a host that waits for a power that may never come. A host that is not admitted
carries no request: its place in the queue is nowhere but in the order
below, worked out from the hosts each time.

- **The bounds.** At most `--max-automatic-operations-per-account` hosts
  of an account have a request of meshi's for a `Queued` action, and at
  most one fewer than `--max-concurrent-operations` over all accounts,
  so that a person's request finds a worker, but at least one: with a
  single worker, a person's request can wait for an acquisition to end.
- **The order.** A free place goes to the account with the fewest hosts
  under way, then to the one whose last turn is longest ago, so that an
  account whose hosts all fail keeps no other out. Within an account,
  the hosts that wait for their first acquisition go first, the oldest
  `firstSeen` first, then the name; then those whose last one failed,
  the oldest `failedAt` first.
- **When.** The sync admits hosts after it wrote them all. The host
  controller does when an acquisition that meshi asked for ends
  (`admitNext`), and when the request of one was withdrawn or its host
  deleted (`admitLeft`). Each admits for every account, from the cache
  and without a call to the ISP. A request that cannot be written leaves
  its account out until the next time; the others go on.
- **One queue.** The syncs and the host controller's workers share one
  queue (`Options.queue`), which admits one at a time. The cache may lack
  what they have just written, so the queue keeps in memory the requests
  it wrote and the operations that ended. It drops an end once the cache
  shows it, and reads a host from the API server when the cache does not
  show the host's request, and when writing the request gave an error:
  it may be there, with only the answer lost. So the bounds hold
  whatever the cache shows. After a restart the requests on the hosts
  say what is under way; only the accounts' turns start over.

Before it runs, meshi's own `acquire` checks on the host's fresh copy
that it is still due; when it is not (claimed, held, in maintenance,
its server there before, acquisition off, its account paused), it ends
Succeeded with `skipped: <why>`, without a login and without a history
entry.

### Acquisition through the rescue system

`acquire-rescue` reads what `acquire` reads in the provider's rescue
system ([hosts](hosts.md#acquiring-through-the-rescue-system)). Its last
step starts the server from its disks again (`boot-back`), or leaves it
there with the parameter `then` `wait` ([`stay`](#a-server-that-waits-there)). A person
asks for it: no queue, sync or controller writes such a request. The way
into the rescue system and back is ump's `pkg/install` (`EnterRescue`,
`LeaveRescue`). `internal/controller/rescue.go` is meshi's part of that
way, for the steps of any action that takes it; `acquire_rescue.go` has
the steps of this one.

**The wrapper.** ump's library calls the provider itself.
`rescueProvider` (`rescueprovider.go`) is the account's provider as the
library sees it: each call takes one of the account's two slots
(`ispclient.Account.Do`). Arming goes through `Change`, as it may
register the account's key, and two arms of one account at once would
both find it missing. It passes on what the library asks a provider
about: whether it reports the rescue system's host keys, whether its
rescue system takes a key at all, whether arming it restarts the server,
and whether the server runs a rescue system that lies on a disk of the
provider's (`InDiskRescue`), which looks like the server's own system
from inside.

| Step | Limit of a run | After a restart of meshi |
|---|---|---|
| `check` | 1 minute | runs again: it only reads |
| `arm-rescue` | 2 minutes | by ump's checkpoint: an arm that may have gone out is not sent again |
| `shut-down` | 2 minutes, or 5 for a move that meshi began by itself, which may [have to prove something first](#new-servers); it looks again every 15 seconds until 15 minutes after the press, or 5 where the server may be reset | by its own record: the button is not pressed again |
| `enter-rescue` | 4 minutes; it looks again every 15 seconds until 15 minutes after the start, or until [the server's own system](#the-servers-own-system-answers) answers | by ump's checkpoint: what may have gone out is not sent again |
| `collect` | 6 minutes 30 seconds, of which the look at the disks has 3 minutes 15 seconds | runs again: it only reads |
| `leave-rescue` | 1 minute | runs again: it disarms what is still armed |
| `stay` (with `then` `wait`) | 30 seconds; it tries again every 15 seconds until 2 minutes after its start, while the server does not answer | runs again: what it changes is the same twice |
| `boot-back` (without) | 2 minutes; it looks again every 15 seconds | by its own record |

The whole operation has 60 minutes, its cleanup 30 more, or 6 hours where it
owes the server a start, and then 30 minutes at least after a stop of meshi.

**The checkpoint** (`rescueAcquisition`) holds the SHA256 fingerprint of
the account's key, the power the server had, when the start or the reset into
the
rescue system went out, the record of the shutdown (`shut`), ump's checkpoint
(the arm, the keys it
registered, both host keys), whether the system behind the rescue
system's key was asked what it runs from (`asked`), when it last
answered (`answered`), the host keys that the server showed last
(`shown`, `notAsked`), the server's own system where it answered instead
(`own`), what `status.waiting` said before of a server that waited in the
rescue system (`waited`), `boot-back`'s record, and what `collect` read.
It holds no secret. Every step that logs in reads the key again and fails when
it is another one: the rescue system lets only that key in that it was armed
with. Hardware that leaves the checkpoint less than 2 KiB fails
`collect`.

<a id="the-old-system-shuts-down-first"></a>
**The old system shuts down first** (`shutdown.go`). A reset cuts off a database
in the middle of a write, and an `acquire-rescue` is asked of servers whose
data is to live. So the way in is: arm, press, wait until the server is off,
start.

*The split.* The arm comes before the press, so that a refusal of the ISP (its
rate limit, a token that may only read, somebody else's rescue system) finds a
server that runs on. ump does both halves in one call. It records its
checkpoint between them, with the phase of the reset and nothing sent yet, and
ends with the error that the record returns. `arm` returns `errArmed` there;
the next call goes on from that checkpoint with the reset. ump does not promise
this: `TestRescueSplit` fails when it changes.

*The press* is the provider's soft power-off, an ACPI signal at Hetzner Cloud
and a short press at Robot. It needs no login, and `shut.pressedAt` is written
before it goes out. It goes out once; a second time only where the provider did
not say that it took the first, and the server answers or is on 90 seconds
later. An answer with a status of 5xx does not say that nothing happened: only a
refusal (4xx) takes `shut.pressedAt` back. The provider's last answer stays in
`shut.answer` for as long as it did not take the request, for the message at the
end (`notTaken`). Before the press, `lookRunning` reads the host keys that the
server shows, without a login, at port 22 and at the port of the server's own
system: they go into `shut.ownKeys`, and make the look above that system known
again. There is nothing to press where the provider says "off", where the key of
the rescue system answers that the server waited in, where the account's key
gets into a system that runs from memory, and where nothing answers on a server
whose disks were blank at the last look and on which meshi began no install since
(`emptyDisks`). In the last three `shut.reset` is
`nothing`, and `lookRunning` runs once more right before the reset (`toRescue`):
a server that waited may have restarted meanwhile, as while the provider's rate
limit held the reset up. Where a system of its own runs then, the operation goes
back to `shut-down`, and arms the rescue system again before the start. Where
the armed rescue system runs, by the host key that the provider reported, or by
one that was not there right before the arming, the server is not reset
(`shut.restarted`): a reset would start its disks. The operation counts as one
that restarted it from then on (`restarted`), so that its cleanup brings the
server back.

*Nobody knows which system runs* on a server whose `status.waiting` says so
(`runs` is `Unknown`). It counts as the server's own, which may have something to
lose: what lets nobody in, and what answers nothing, is asked to shut down as any
other, and is reset only where the operation may (`mayReset`). Its host keys may
be those of a rescue system all the same. `shut.unplaced` says so, unless the
server shows a key that meshi knows, says that it runs from a disk, or answers at
the port of its own login. Until that system went, the keys count for nothing: a
server that goes on showing them stays `Unknown`, and is not said to run its own
system. Once it went, they are those of the system on the disks, as each start of
a rescue system makes new ones.

*Down is only what the provider calls off.* While a host key is shown the server
is on, and the provider is asked nothing. Else it is asked for the power
(`lookDue`) every 30 seconds. Robot [counts the
requests](#the-queue-of-the-moves): there it is 6 times, and then every 5 minutes
since the press. Each of the limits below falls on such a look. The way back asks
as seldom (`offDue`), except right before it sends something. Silence never counts: the network goes before a database has
written everything. A key that is none of the server's own, on a system that runs
from memory, is the armed rescue system: the server restarted instead of
stopping, and that start used the arming up (`shut.restarted`).

*Who may be reset* (`mayReset`): with the parameter `hard`; or where a
decision of the way erase, made from the last look, holds now and leaves no
data on another disk, or one covers whatever is on the disks
(`hostdisks.NothingToLose`). It is read again right before the reset, as
people change their minds. One that would run out meanwhile holds on for a move
that leaves the server there (`hostdisks.Ends`). Such a server is reset 5 minutes
after the press.
Any other runs on: 15 minutes after the press the step ends the operation
with a sentence that says what a person can do. Where the provider does not
tell the power, or restarts a server as it arms, nobody could follow a
press; `check` refuses the server before the arm then, unless it may be
reset or nothing runs there (`mayShutDown`). Where the provider told the power at
`check` and does not at the press, it is asked again for 5 minutes
(`shut.unknownAt`): Hetzner Cloud has states between on and off.

*The start* (`toRescue`) reads the power once more. A server that is off is
switched on: `rescueProvider` has `off` set and calls `PowerOn` where ump asks
for the reset, as Robot's reset does nothing to a server that is off. One that
is on although it was off was started by somebody, with the arming: ump's
checkpoint gets `Started`, and it waits and sends nothing. ump calls what it
sends a reset; the progress says that the server is switched on where that is
what goes out (`startLine`). Where the provider answers the start with an error of
its own, nobody knows whether it went out. Where it goes on calling the server
off, the start is sent again 5 minutes later. Robot is asked for the power during
the first 2 minutes, and then only when the next start is due: 5 minutes after the
first, and 10 after each other (`startDue`, `startWait`). An operation that a meshi
before this began has no `shut`, and goes on as it began.

*Is it still armed?* (`armedStill`) A start that meshi did not see uses the
arming up, and somebody may disarm the rescue system. The server would shut down
for nothing then, and start its own system again. So right before the press, and
right before the start or the reset, the provider is asked whether it is armed
(`RescueEnabled`), where it was armed more than 5 minutes ago. One that is gone is
armed again, and one older than 45 minutes without asking, as Hetzner drops one
after an hour.

*How the old system ended* (`shut.clean`) is `true` where the provider called
the server off after the press, and `false` where meshi reset it, or cut its
power, while it ran, and the provider took that (`ended`). Nothing is there
where nobody knows the whole way since: the provider does not tell the power,
somebody else started the server, or it was off before the operation. The
history does not say how it went off then: somebody may have started it at the
provider since a `power-off`. What the host says in the end is `shutKeys`: of a
server that waited, or that was left in the rescue system once (`shut.before`),
the host keys that the first move wrote stay, unless this operation found a system
there; `clean` stays only where the server showed the pinned host key of the
rescue system that it waited in (`ranThere`). Where nobody could place the
system that was asked to shut down, only what holds of both is kept: it may be a
rescue system that a restart did not end.

*What the message says at the end.* While the cleanup watches a server that did
not shut down, the message says so (`stillRuns`). It ends with the operation:
`actionEnds.over` takes that sentence out of what the first step's failure said
(`watchOver`), and `leftText` says what holds then.

**The host key.** Robot reports the fingerprints of the rescue system's
host keys when it arms it, and ump holds the login to them. Hetzner
Cloud reports none; there the first key counts if the account trusts it
(`TrustsFirstHostKey`: `acquisition.rescue.trustFirstHostKey`, or the older
`passwordToNewHostKey`), and ump refuses the entry before the arm if not.
A server that also shows a key known of its own system
(`HostKeys`, and those that it showed before the press) started from its disks,
as it does when somebody disarmed
the rescue system before the reset: meshi asks for one key of each type,
once, before it trusts the first one (`notDisks`). And whatever key it is, ump
asks the system what its root file system is on before it keeps the key:
one on a disk is not the rescue system. The rescue system's key is in
the checkpoint as long as the operation runs. The keys in
`status.inspection` are those of the system on the disks and stay.

<a id="the-servers-own-system-answers"></a>
**The server's own system answers.** The firmware may start the disks
although the rescue system is armed. ump waits on in that case, for the
system that ran before may only be on its way down. meshi ends the step
sooner (`ownRuns`, `rescue_own.go`), as somebody may want that system
again. After each wait in vain it looks which system answers (`look`):
by its host key where that one is known, and else by what it says itself
(`asks`), which is one login with ump's question (`install.AskRoot`). A
provider whose rescue system runs from a disk of its own is asked
whether that one runs (`InDiskRescue`); where it does not say, nothing
is known. Where the look tells nothing, ump's own answer counts
(`ErrOwnSystem`). meshi counts what it sees from 90 seconds after the
reset on, or at once for a server that was off as it was started. The first look
that finds the server's own system records it (`own`), and the second one,
after another wait, ends the operation. From then on nothing goes out to
the server: `leave-rescue` disarms the rescue system, but not at a
provider that restarts the server for that, and `boot-back` leaves the
server as it runs, also one that was off before, which the message says.
A cancel in between changes nothing of this. `boot-back` looks once
more, though: somebody may have restarted the server into the armed
rescue system by then, and that one is left as below. Where the look
finds neither, it looks for 5 minutes and leaves the server.

A meshi before ump v0.13.0 did not ask, and may have kept the host key
of the server's own system as the rescue system's. So where `asked` is
not in the record, `collect`, ump's `LoadImage` and `boot-back` ask
first, and `collect` reads only where the answer is the rescue system.
`asked` is written with the key itself, and not for a key that was in
the record before.

**Few connections.** A system that refuses the account's key may shut
meshi out for that: OpenSSH since 9.8 drops the connections of an address
whose logins it refused too often, or that connects without a login
(`PerSourcePenalties`), and a firewall may take only so many in a while
(`ufw limit` refuses the sixth within 30 seconds). meshi would then no
longer see which system answers. So a run of the step that begins after
the reset tries half as often, every 10 seconds (`enter`). And as reading
a host key takes a connection for each type of key, meshi asks a system
once for each type (`hostKeys`), over several looks where it does not
take that many connections. It keeps the keys (`shown`) and knows the
system again by any one of them. A look then takes two connections: one
for a host key, and one login for the question what the system runs from.
In all that makes about 8 connections a minute.

**Back to the disks.** `boot-back` finds out which system the server
runs before it sends anything (`lookBack`). It reads the host key the
server shows, at the rescue system's port and at that of the server's
own system (`LoginPort`), and compares it with the rescue system's and
the known ones. A system on port 22 with a key that is none of them is
asked what it runs from (`stranger`).

| The server | `boot-back` |
|---|---|
| shows the rescue system | resets it |
| shows the system on its disks | is done |
| answers nothing | resets it once that has lasted for 5 minutes, or, in an `acquire-rescue`, switches it on where the provider says that it is off, and resets one that is on only where [nothing is cut off by that](#a-server-that-answers-nothing-after-the-start). Where it sent a reset or a start before and the provider took it, it is done: for an `install` 90 seconds after that, for an `acquire-rescue` after 5 minutes. An `acquire-rescue` switches a server on again that the provider calls off then, whether it took the reset or not |
| shows a system that nobody can ask, refuses the connection, or takes it and shows no host key; or meshi has no way there | looks for 5 minutes and leaves it then, and the message says so. But where the rescue system let meshi in and the server was on before, meshi waits for the way to come back |

A system that nobody can ask, as it refuses the account's key, counts as
unknown also where the server's own system is known to have another key:
a rescue system was given the account's key, and the reset may have
started another system from the disks than the one that ran before. One
exception: the account has another key by now, so that meshi has none to
ask with, and an install had started ump's rescue system from the
provider's. That one is reset.

The provider's rescue system that let meshi in, and said what it runs
from, may hang later: it refuses connections, or takes them and shows no
host key. The server's own system behind a firewall looks the same, and
runs there if the server restarted meanwhile. So the record has when the
rescue system last answered (`answered`). A look within 45 seconds after
that finds the same system still, and so does each one within 45 seconds
after a look that came to the same. The server is then reset 5 minutes
after the reset that started the rescue system. (Not where data on the
disks is to stay: that [needs proof](#installs-that-keep-the-data).) A
look that finds no way there from meshi's side says nothing, and is made
again; for a server that was on before, for as long as the cleanup may
take, as nobody else brings it back to its disks. In every other case the table above holds, and a server that shows no host key is
left: after a longer gap, as where meshi was away or a step took its
time; after a lost connection, a moment of silence or another host key,
which may be a restart; and once ump's rescue system may have been
started, since a jump that fails may end in a restart.

The 5 minutes are counted from look to look (`stretch`). A look is due 15
seconds after the one before. It comes later while all of meshi's workers
are busy with other hosts: with the default of four, by about ten seconds
for each host that waits for its server too. The server may have answered
in between, so of the time between two looks at most 75 seconds count,
and the wait takes longer: 12 minutes with looks 3 minutes apart.
After a gap of more than 4 minutes, as where meshi was away or waited for
the provider's rate limit, the count begins again. Where more than about
20 hosts wait at once, the 30 minutes of the cleanup may therefore end
first, and the message says that the server may still run the rescue
system.

What `boot-back` sends is recorded before it goes out. It is sent again
only when the provider did not say that it took it and the server shows
90 seconds later that it did nothing, or, in a cleanup, when the rescue
system still answers 5 minutes after the provider took it. A move at Robot asks
for the switch-off below again after 5 minutes only. Where the
provider did not say so, and for 5 minutes nothing shows which system the
server runs, the step fails: the rescue system may still run, and a
second reset could hit the server's own system. "It starts from its disks" is
said of a server only once it answered (`unanswered`). Where meshi never got
into the rescue system and the provider did not report the host key, a
system that runs from memory, or cannot tell what it runs from, is reset
too, but only once: a server that shows the same key 5 minutes after the
provider took that reset is left, and the message says so. The server's own
system is waited for no longer, as it may have none.

A server that was off is switched off instead, by the power the provider
tells. In the rescue system, which keeps nothing on the disks, its power
is cut, also where that system hangs as above, and at once then. A
server that shows its own system where meshi never got into the rescue
system is left on: the reset started it. So is one that shows for 5
minutes nothing that anybody can place (`leaveUnsure`). A server that
answers nothing for 5 minutes, or that somebody started from its disks
since, is asked to shut down, and its power is cut when it is still on 5
minutes later, also when the provider refused to ask it, unless its own
system answers then, or one that nobody can place, or, in an `acquire-rescue`,
nothing does and that may be its own (`mayCut`). So each look decides anew
(`switchOff`): the power is cut only where that look found the rescue system, or
`mayCut` allows it, also where an earlier switch-off had gone to the rescue
system. A refusal for the rate limit does not count: the system is asked again.
A server that was never pressed, started or reset is left as it is.

<a id="a-server-that-answers-nothing-after-the-start"></a>
**A server that answers nothing after the start** of an `acquire-rescue` may run
its own system: the firmware started the disks, or somebody disarmed the rescue
system, and a firewall drops what meshi sends. That the rescue system let meshi
in before says nothing: a power cut, or somebody at the provider, starts the
server from its disks. `wake` resets it only where the operation may (`mayCut`:
`mayReset`, or disks that were blank at the last look, with no install of
meshi's and no system that answered since). Else it presses the button once more
(`shut.silent`), and `watch` does the rest: it starts the server once the
provider says "off", and leaves it 30 minutes after that press. A rescue system
that hangs goes off by that too, as its kernel takes the signal, or is left for a
person to look at.
Where the provider does not tell the power, nothing is sent, and the server is
left after 10 minutes of silence. An `install` has no `shut`: a person decided
about the disks, and it resets.

A server that is left while it answers nothing gets the provider's word on its
power first (`dark`): on, off and unknown each have a message, and what a person
has to do differs. So it is for one that waited (`settled`), and for one that had
shown its own system (`leaveOwn`). That a server "was started from its disks" is
said only where the provider says that it is on, or a system refused the
connection: Robot takes a reset of a server that is off, and does nothing. One
that had not shut down within 5 minutes, and on which the reset did nothing, may
go off late: it is started again (`lateDown`).

**A server that was asked to shut down** and not started since is watched
(`watch`), until 30 minutes after the press: one that goes off late would stay
off, and nobody would know why. Once the provider says "off", `boot-back`
switches it on, which starts it from its disks, as `leave-rescue` disarmed the
rescue system before. One that is still on at the end is left. A start that the
provider refuses, or answers with an error while it goes on calling the server
off, is owed: the deadline of the operation still ends its forward
steps, but the cleanup goes on for 6 hours. It asks for the start again a minute
later, and at Robot every 5 minutes after that (`powerOn`), as each takes three
requests. A server that answers nothing after a
start is looked at for 5 minutes (`backLimit`) before the provider is asked for
its power. Its word may be older than the start, and at Robot a start is a press
of the button: a server that runs would shut down. If it says "off", the server is
started again; where it had taken the start before (`back.again`), up to twice
(`moreStarts`), with a wait of 10 and then 20 minutes, for a word that is older
still. A server that goes off each time, as with a broken power supply, is left off
then. `leave-rescue` does not hold
it up for longer than 65 minutes after the arm, when the arming is gone. A
server that was off before is not started, and one that waited in the rescue
system, or may have been there, neither: it stays off, and the host says so.

**Cleanup.** The steps are chosen from the checkpoint: none while no arm
of the operation may have gone out, so that somebody else's arm stays;
`leave-rescue` after the arm; `leave-rescue` and `boot-back` once the
press, the start or the reset may have gone out. An arm that was under way when
meshi stopped ends the operation and is disarmed.

**The key at the ISP.** ump registers the account's key where the ISP
does not have it, also for an account without
[`registerKey`](#the-key-at-the-isp), and by the same name. After every
run that arms, also one that failed or was stopped, the keys ump
registered are added to the account's `status.keysAtISP`. meshi removes
none. The API refuses to change the
account's key while an `acquire-rescue` of one of its hosts is requested
or under way (`checkKeyInUse`), and without `force` while a server of the
account is in a rescue system that lets the old key in
(`checkOldKeyOpens`). A server that was started with the new key does not
count (`status.waiting.key`), so a key that comes back needs no `force`.

**The connections.** Every SSH connection of the host controller goes
through `Options.Dial` (nil: a `net.Dialer`): inspections, acquisitions,
the rescue entry and the host key look-ups. Tests put servers of their
own behind it.

### A server that waits there

A server can stay in the rescue system, ready for an install
([hosts](hosts.md#a-server-that-waits-in-the-rescue-system)):
`acquire-rescue` with `then` `wait`, which a person asks for.
`status.waiting` (`HostWaiting`) has what meshi knows of it: the state
(`Ready`, `NoAnswer` or `NotThere`), the message, who moved it, whether a
server that is `NotThere` may run a rescue system all the same (`runs`, for
the UI, the API and the controller alike; nothing decides by the message, but
that one which says that the server is off goes once it is on, `saysOff`),
and the address, the pinned host key and the key's fingerprint, by which meshi
knows that system again. `ownKeys` and `clean` are what the record of the
shutdown says of the server's own system: the fingerprints of its host keys, and
how it ended. The move of a server that waits, and shows no system of its own,
leaves both as they were. `clean` goes once that system may have run, or the server
was off (`ranSince`, `powerSays`): a look finds another system than the rescue
system, somebody asks to restart the server or to switch it off, or the provider
says that it is off. `wentOff` marks a server that went off in the rescue system,
so that nothing has to read that in the message, and goes once the provider says
that it is on.
Whoever may write it decides which host key meshi takes for the rescue system's
([security](security.md#servers-that-wait-in-the-rescue-system)). It
stays after the server left. `ComputePhase` does not read it: where the
account wants its servers there, the condition `InRescue` is made from it
([below](#available-means-waits-in-the-rescue-system)).

**The step `stay`** (`stay.go`) runs after `leave-rescue`, so that
nothing is armed any more. It logs in with the pinned key, asks what the
system runs from (`install.AskRoot`) and goes on only for one that runs
from memory; so what follows cannot touch a disk. Then it sends a script
that turns password logins off in the SSH server there: a file whose name
comes before those of the provider, as the first value that `sshd` reads
counts; `sshd -t`; a reload; `sshd -T`, which has to say no for both ways
that take a password; and `*` for `root`'s password hash, which leaves
logins with a key alone. The configuration says what the service will do,
and only the service what it does. So the step logs in once more, and
looks at the ways to log in that the service offers before it does
(`offers`), for up to 10 seconds, as a reload takes a moment. It tries no
password itself. When a password is still taken, or the script failed, the
operation fails, and its cleanup takes the server back.

The last write of the operation has the end of it, `status.waiting` and
the entry in the history in one, with strict field validation
(`outcome.strict`), as `hold` has it: a CRD from before `status.waiting`
would drop the field without a word, and a server would wait there of
which nobody knows. Where the API server refuses the field, nothing is
written, and the cleanup starts the server from its disks. A provider
that restarts a server as its rescue system is disarmed cannot have it
wait there; `check` refuses that before anything happens (`staysThere`).

**One look** (`lookWaiting`, `waiting.go`) is a login at port 22 as
`root` with the account's key only and to the pinned host key only, and
the end of the connection. No password goes anywhere, and nothing is asked
of the ISP. It has 15 seconds. A server that shows another key is asked
for one of each type, without a login, to tell its own system
(`HostKeys` and `ownKeys`) from an unknown one; where nothing answers on port
22, or an unknown one does, the
port of the server's own system is tried as well. An unknown one is asked
what it runs from (`askUnseen`) where the server is `NotThere` and may run a
rescue system that no operation saw. There are three answers: it runs from
memory (`Rescue`), it runs from a disk (`runs` goes), and nobody could ask
it, as it refuses the login or gives no answer (`foundUnasked`: `Unknown`).
After a power action that asked for the server's own system it counts as that
one, but only once a restart is over: before, it may be the rescue system,
and no password is to go there. `Leaving` after an operation of several steps
does not end so, as the server may never have left the rescue system; the
history's entry of the operation says which it was (`askedFor`). Only an
operation that somebody asked for gets there: the loop logs in to no server
that is `NotThere`, but at the host key that is pinned. A look that nothing answers ends `Leaving` after such a
power action once the restart is over (`backLimit`, 5 minutes), as the rescue
system would answer by then; it leaves everything else as it is. Until then a look that finds
the rescue system does not end `Leaving` either, and changes the message
only: that system answers until it goes down. After a `power-on` it counts
at once: a server that was off does not show it again. A failure on meshi's
own side (no free port, no network, a cancelled context), or a Secret that
could not be read, says nothing about the server (`foundNothing`).

**The loop** (`waitingLoop`) runs in the leader beside the reconcilers,
with four workers of its own: a server that does not answer keeps none of
the operations from running, nor an operation the loop. It reads the
hosts from the cache once a minute and holds their turns in memory. Each
server has its turn every 10 minutes, at a second that its name gives
(`waitingSlot`), so that many are spread; as meshi starts all are due.
Three looks in a row without an answer, a minute apart and within 5
minutes, make a server `NoAnswer`, and so does one that lost the account's
key three times `NotThere`; a server with such tries goes first. The
loop does not look at a host that is archived or `Missing`, that has an
operation, or whose account is paused, and drops what it found where an
operation began meanwhile, which says itself what becomes of the server.
After `NotThere` it logs in no more. It goes on with a server that may run a
rescue system which lets in another key than the account's now
(`OpenToOldKey`), as only a restart ends that and nobody tells meshi of one:
it reads the host key (`lookAt`), and writes only that the server left. It
goes on as well where a look said that only the account's key is missing
(`lacksKey`, by the message): with the Secret's key of that moment it logs in
at the pinned host key only, once that is the key that the rescue system lets
in, and `Ready` is back. A refused login ends that. What an operation says of a
server that it left there stays. The
write is locked as every status write, and there is none while nothing
changed, but for `readyAt` each half an hour. A change of the state adds an entry to the history
(`changeWaiting`) and records an event (`tellWaiting`); the same entry is
not added twice within a day, so that a bad network does not fill the
history.

A host that nobody ever left there has no `status.waiting`, and costs the
loop a glance at the cache, and every operation nothing: no request, no
login, no write.

**An inspection and an acquisition** of a host with `status.waiting` begin
with a look (`readServer`, `waiting_inspect.go`). Where the rescue system
is there, that same login reads the server, as `collect` does. The host's
own login and its password, the account's password and the recorded host
keys are for the server's own system, and neither used nor changed. The
rescue system may be one that an operation left the server in and nobody
made ready (it has no `readyAt`): it is read as well, and the server stays
`NotThere`, as only `stay` turns the passwords off. Where
another system runs, they read that as ever. Where the look saw nothing on
a server that may be in the rescue system (`MayBeInRescue`), and no host key
of its own system is known, they end there: a login would take the first
host key that it sees for the server's own. That of a server that is
`Leaving` goes on, but the key of a system that says that it runs from
memory, or does not say, is not recorded. As long as the server may run a
rescue system (`mayRunThere`), the account's password is held back from a
new host key (`PasswordHeld`). Either way the look's result goes into the
same write as the operation's end.

**A power action writes first.** The write that sets the operation to
`Running` also says that the server leaves the rescue system, and who
asked (`powerTakesOut`), and sets `arrival` to `Before`: the system that
starts then may be in somebody's use
([above](#servers-that-were-there-before)). So an answer that gets lost
leaves no server that looks as if it waited. It does so on every server
that may run a rescue system (`mayRunThere`): one that waits, and one that
is `NotThere` with `runs`. A restart sets `Leaving`, a switch-off `Unknown`,
as nobody asked for the server's own system with that. A `power-on` of a server
that is on does nothing, and writes nothing (`onAlready`). The end of the action
says what became of it (`powerTookOut`): the ISP's word that the server is
off ends `Unknown`, and nothing but a look, or the next operation, ends
`Leaving`. A server that the ISP said was off lost the rescue system with
its power: a `power-on` starts it from its disks, and nothing is open. That
holds for one that is `Ready` too, so `stay` writes that the server is on:
the last listing may be from before.

**Taking it out by a reset.** An `acquire-rescue`, and an `install` that
does not [go on from there](#installs-on-a-server-that-waits), look
first whether the server is there (`lookWaited`), and record what
`status.waiting` said (`Waited`). The record that goes before the reset, or
before the press where the server's own system runs again, or may, says
`NotThere` in the same write (`takesOut`). The pinned key is then
one more key that the fresh rescue system must not have (`notDisks`): a
server that still shows it was not restarted. The key that the server
showed right before the reset (ump's `HostKeys.Running`) proves the
server's own system elsewhere, but not here, until this operation saw its
rescue system: it may be the key of a rescue system that let nobody in. So
`look` asks that system what it runs from, and the server stays `Unknown`
where that gives no answer. A cleanup never starts such
a server from its disks: the old system stopped when the server was moved
there first, and nobody asked for it since. That holds for the second
operation in a row that fails as well, as `lookWaited` goes by
`MayBeInRescue`: `Rescue` and `Unknown` count, `Leaving` does not, unless
the look finds the rescue system there. The cleanup has only `leave-rescue`,
which waits for up to 5 minutes until the server shows which system it runs
before it disarms the rescue system (`settled`): a server that still
starts, and finds it disarmed, would start from its disks. The end says
how the server was left (`endWaited`), and restores `status.waiting`
where no reset went out or none restarted the server. Where the server may
be in the fresh rescue system, or in ump's, the address, the host key and
the account's key of that one take the place of the old ones, without
`readyAt`.

A server that does not wait any more is brought back (`boot-back`), and
`status.waiting` stays as it was. But where the cleanup ends with a system
that nobody knows, or does not end (`leftOpen`), `endWaited` writes
`NotThere` with the operation's sentence: a rescue system may run there,
which lets the account's key in. So it is for a server that never waited
(`mayBeLeftThere`), as nothing else would say so after the key was changed.
`runs` is `Unknown` for a server that was off, so that no later cleanup
starts it, and `Leaving` for one that was in use, which the next one brings
back.

An `install` [goes on there](#installs-on-a-server-that-waits), one that keeps
the data [only where the old system shut down
before](#keeping-the-data-from-there): else the API refuses it, and `check` again
(`WaitingKeepProblem`). On a server that is `Unknown` or `Leaving` it is not
refused by guess: `check` ends it where the rescue system still shows its host key,
and else it logs in to the system that runs before anything restarts
(`lookToKeep`), and ends there where that shows that key after all, or runs from
memory. The latter holds on every server, as somebody may have started a rescue
system at the ISP, unless an earlier install left the disks half-written. Once that login saw the system on the disks, the server is one like any
other, and a cleanup starts that again.

### Available means: waits in the rescue system

An account can say that a host is `Available` only while its server waits
in the rescue system, ready for an install
([accounts](accounts.md#servers-that-wait-in-the-rescue-system)):
`spec.acquisition.rescue.required`. The phase stays a function of the host
alone. What the account wants is in a condition of the host, `InRescue`,
as `Acquired` has it for the acquisition. The code is in
`api/v1alpha1/inrescue.go` and `internal/controller/inrescue.go`.

- **The condition** is there only on hosts of an account that wants it
  (`RescueRequired`). `RescueState` makes it from the host:
  `status.waiting`, and the move that is asked for or under way. It is True
  with the reason `Ready`, and False with `Moving`, `NoAnswer` or
  `NotThere`. The API's `rescue`, its filter, the counts and the metric go
  by the same function.
- **The phase.** Without the condition it is what it was before there was
  the setting (`PhaseWithoutRescue`), so an upgrade changes none. With it,
  a host is `Available` while it is True and somebody decided about its
  disks, or they look empty (`installableFrom`). A decision for an
  installation of one's own is enough there, as it says what an install
  does. One that keeps the data is enough where that install can start there
  (`KeepsThere`): with `clean` true.
- **Who writes it.** Every write that says what a host's phase is, in one
  patch with it (`phaseWriter`): it reads the account from the cache
  before each try, so a write that lost against another goes by the setting
  as it is then. Where the account cannot be read the write fails. An
  account that is gone leaves the condition as it is.
- **When the setting changes**, every host of the account is reconciled
  (`hostsOf`), also where the account is paused or its syncs fail. That
  writes the condition and the phase, and nothing else: no operation, no
  login, no request to the ISP. A host that is in line is not written.
- **The history** has the change of the phase, as any other. When a bad
  network makes a server come and go, neither its phase nor its waiting is
  told twice within a day (`repeatsWaiting`).
- **The decision about the disks** does not run out while meshi sees the
  server ready there (`hostdisks.Ends`): nothing writes to the disks. It
  goes by what meshi saw, never by what somebody asked for, nor by silence.
  `lastEnd` is 30 days after `readyAt`, or the decision's own end where that
  is later. `readyFrom` is since when meshi has seen the server there again
  and again: the first counts only where the decision held then, so that one
  which ran out never comes back. A move under way that began before the end
  holds the decision until it ends. An older meshi left no `readyFrom`:
  until the first look the decision's own end counts. An install that jumped
  and finds the server in the rescue system that it was ready in puts both
  back (`endWaited`). Where an operation that did not write leaves the
  server in another one, nobody made that ready: both stay empty, and the
  decision's own end counts. This holds in every account.
- **Ready means looked at.** meshi does not look at the server of a host
  that is archived or `Missing`. So the write that says that the host is one
  also takes `Ready` from `status.waiting` (`notLookedAt`), and so does the
  one after a restore where it is there still: the loop looks first
  (`loopLooks`), and no such host is `Available` by what meshi saw before.
- **An install** takes a host that is `Pending` for this reason alone: it
  goes through the rescue system itself. On a server that waits it starts
  there. The condition stays `Ready` until it jumps, and is `NotThere` after
  that. The host is `Held` while the install runs and after it went through,
  and `Pending` after the release, as the server runs its new system. It is
  no move: it takes no turn in the queue below, and `Moving` never speaks of
  it.
- **Nobody answered.** `required` is a pointer: absent, false and true are
  three things. The UI asks where it is absent, and no controller ever writes
  it, so an object in git stays what it is.
- **New accounts have it.** The API turns it on for a new account that does not
  say, where its acquisition is on and it has a key (`requiredByDefault`,
  `rescueForNewAccounts`), and the UI's dialog starts with it
  (`RESCUE_FOR_NEW_ACCOUNTS`). So `Available` has one meaning for the accounts
  that are added from now on. The trust in the first host key that Hetzner Cloud
  needs is never assumed: the UI sends it, and says so in the dialog, and the API
  answers what is missing (`problem`).
- **What an account lacks** is not in the CRD, but for `enabled`: the key,
  the ISP's capabilities and the trust in the first host key are checked by
  the API (`RescueSettingProblem`), which also refuses to take them away.
  Written otherwise, such an account has no host that becomes `Available`,
  and its answer says why (`problem`).
- **An older CRD** would drop the setting without a word. So the API checks
  a write that has it with a dry run and strict field validation, and
  answers `500` (`checkRescueSetting`).

### Back after a restart

A server that waits and restarts runs its old system. Where the account requires that
its servers wait, meshi moves it back ([hosts](hosts.md#when-a-server-that-waits-restarts)).
Besides that of a [new server](#new-servers) it is the only restart that nobody asks for,
so its rules go before its comfort: where
anything is open, the server runs on. The code is in `internal/controller/returns.go`, and
what a move back is (`IsReturn`), how often it may be (`MaxReturns`) and which of them
count in `api/v1alpha1/returns.go`.

- **The move is an `acquire-rescue` with `then=wait`**, asked for in the annotation as
  everybody's, with `requestedBy` `meshi` and the `reason` `restarted`. So it has the
  clean shutdown, the queue, the checkpoint after a restart of meshi, the cancel and the
  history of any move. There is no state of its own: `NotThere` is written first, with
  what runs, and `Moving` follows from the request (`RescueState`).
- **Whose system it is.** `status.waiting.ownKeys` are the host keys that the system
  showed right before it was shut down. The look says whether one of them answers
  (`waitingLook.old`); a system that only shows a key which a login recorded is the
  server's own too, but not moved.
- **What this process saw.** `status.waiting.readyAt` says when the server was last
  found waiting, but a restored database, a copy of one, a cluster or a machine set
  back to a snapshot say so too, and mean what was. So `returnNotes` keeps in memory
  which servers this meshi found waiting itself, and when. A server that it has not
  seen, or not within 2 hours by both, is left to a person. The price: one that
  restarts while meshi is restarted is not moved back.
- **What takes a server out of meshi's hands** also takes it out of these notes: its host
  held, claimed, archived, not listed, in maintenance or deleted, its data to be kept,
  its account paused, gone or without the setting, every operation that somebody asked
  for and that does something to the server, and every look that finds it out of the
  rescue system for something else than its old system, or not ready there (`mindLeft`).
  When that is over, meshi has to find the server waiting once more. So the reason on the host is in
  the past: it is what was so when meshi decided.
- **Undecided.** Whatever finds the restart writes `it restarted: its own system runs
  again` alone. For 2 hours that means that nobody has decided yet (`ReturnOpen`), and
  the loop looks at the server within about a minute: it asks for the move, or writes
  why it does not after these words. The API says so as `rescue.undecided`.
- **The same server twice.** Right before the start `twin` looks for another account of
  the namespace with the same ISP and the same server, and ends the move where there is
  one. Accounts of other namespaces are not compared: their people may not learn of each
  other.
- **The rules are asked four times** (`notBack`, `ownMoveStays`): in the look that
  finds the restart; on the copy of the host that the request is written to; on the copy that the move's
  start is written to, read from the API server and not from the cache; and with every
  record until the server was asked to shut down (`ownGuard`). After that only
  somebody who takes the server stops it, until it starts into the rescue system. Each
  is a write that is locked to the version it read: who was first wins, and meshi reads
  again.
- **The data is to be kept.** The system runs again whose data somebody wants. An
  install that keeps it starts from there as it is, and shuts it down itself, so
  nothing is won by a move, and somebody may be at work there. What the
  host says of its disks does not follow the decision while a move waits or runs
  (`noteDisks`). So `kept` reads the decision itself, before the move's turn and with
  every record until the server starts into the rescue system. A person may move it.
- **`clean` is written as by any other move.** Somebody may decide to keep the data
  of a server that meshi moved back, and `clean` says then whether an install can
  [start there](#keeping-the-data-from-there): the system that ran since the restart
  was shut down, or a decision to erase let meshi reset it.
- **Right before the shutdown, and before a reset**, the server has to show one of the
  old keys (`returnsTo`, `mayCutOld`). One that answers nothing, or anything else, is
  neither pressed nor reset, and one that is off is not started: somebody may have
  switched it off. The cleanup goes by the same, also a day later, by another meshi or
  after a restore: a server that is on and answers nothing is left as it is (`wake`),
  and so is one in a rescue system that may be somebody else's (`somebodysRescue`).
  Other moves reset such a server where a decision allows it, as a person asked for
  them.
- **How often.** `status.waiting.returns` has the starts of the last three, written with
  the start itself, so that no restart, failure or cancel loses one; the notes count
  them too, for a clock that is set. A database [that lost its last
  changes](#after-a-failover) may lack some: no move back begins for 24 hours after
  that. A person's move empties the list. A CRD that is older than meshi drops it
  without a word: the move ends then, before it touches anything.
- **It ends once.** A move back that is refused, fails or is cancelled is not asked for
  again: the host says why, and a person decides. The cleanup starts a server that this
  move had shut down from its disks again, as for one that did not wait: it is never left
  off.
- **A request of meshi's stands in nobody's way** until it has its turn: the API writes a
  person's move, power action, install or hold over it, and archives the host
  (`takesReturnsPlace`), locked to the request that it replaces. In the queue it comes
  behind all of theirs, and one of the three moves at a time is meshi's at most
  (`MaxReturnsAtOnce`). One whose server answers nothing at its turn gives the turn away
  (`putOff`): it looks once a minute without one, no other waits for it, and it asks for a
  turn again once the server answers. One that waited for more than the 2 hours ends.
- **A restored database.** `meshi database restore` empties `readyAt`
  (`Restored.Unseen`), so that no server counts as seen by its word. `readyFrom` stays, so
  that the first look makes the host `Ready` again where the server waits.
- **The walks** (`returns_walks_test.go`) have servers restart at any moment, taken away,
  given back and moved, and meshi restarted in between, and compare what the ISP was asked
  for with these rules.

### New servers

An account can have meshi move its new servers into the rescue system by itself
(`rescue.newServers`, [accounts](accounts.md#new-servers-by-themselves)). As with a move
back, nobody asks for the restart, so a server runs on wherever anything is open. Here
the old system is not one that meshi knows: somebody may use it whom nobody told of meshi.
So being new is something to prove, in two steps, and each answer but the one is `Before`
for good. The code is in `internal/controller/known_servers.go` (which server may be new),
`new_servers.go` (the proof, the rule, the move), `internal/inspect/age.go` (the question to
the system) and `api/v1alpha1/newservers.go` (the limits).

- **The list.** `status.acquisition.known` has the ISP's numbers of all servers that the
  account ever had since the setting is on, `ids`, and the `secret` that it was listed with
  (UID and version). `syncKnown` brings it in line with each listing before any host hears
  of that listing: a meshi that stopped in between would take a server for new again that
  somebody removed since. The list is read from the API server, not the cache. Numbers are
  only added. While it is open, `listing` is a hash of what the last complete listing had,
  and `seenAt` when that came first; `closes` closes it at the second one in a row,
  `KnownClosesAfter` later. A listing with no server, or one that left some out, begins the
  row anew. It is begun anew with other credentials, as another token may be another
  project's, and goes with the setting.
- **Its size.** At most `MaxKnownServers` (2000) numbers of `MaxKnownID` (32) bytes, so at
  most about 70 KB in the account's status. An account that ever had more has no new servers any more
  (`message`): what is left out of the list could not be told from a new one.
- **What this process saw.** The list says which numbers are known, but not that it still
  means anything: a restored database or cluster knows nothing of the servers that came
  since. So `newcomers` keeps in memory when this meshi last listed an account in full, and
  which servers it then saw come. Without that note no server is new, and a new one that
  another meshi saw come is left to a person at the next sync, unless it was asked to shut
  down already. The price: a server that comes while meshi is restarted or updated waits
  for a person.
- **Two processes** may list an account at the same time, and one of them may be late
  ([above](#two-processes-at-one-operation)). A sync writes the list only over the one that
  it read, and only for an account that still has the setting and the credentials that it was
  listed with. Else the sync ends there, tells no host of its listing, and comes again after a
  minute (`errListMoved`). Before it makes the host of a server that may be new, it looks
  whether another sync ended since its own listing began, also one that failed at some other
  host, or went through since this process saw the server come (`notFirst`). That one may
  have made the host already, and somebody may have removed it since: the server is `Before`
  then. A sync that stopped halfway, or is not over yet, does not show there. The rule's
  decision, and that a server is left to a person, are written only while no operation began or
  ended since they were made.
- **A request without an answer.** meshi asks for its own moves with a write to the host. Where
  that gets no answer, it looks whether the request is there (`requestWhile`), and then goes
  on with it. It asks once more only where nobody has written to the host since. Else somebody
  may have withdrawn the request already, and meshi does not ask again.
- **Which one may be new** (`notFresh`): the list is closed, the listing is complete, at most
  `MaxNewServers` (25) unknown servers came with it, no more than 7 days passed since the
  last sync that went through, and the clock did not go back. Its number had no host yet,
  and no other account of this meshi with the same ISP has it, in any namespace (the reason
  on the host names neither). `mark` writes `arrival` `New` with the first write of the host, and `Before` with `arrivalMessage` for one that came and is not.
  Hosts of such an account without a mark get `Before`. For 24 hours after a database lost
  its last changes [no server is new](#after-a-failover).
- **The question** (`Target.Age`) is asked by the acquisition, in a session of its own on
  the same connection, so that it is the same server that is looked at. It reads the times
  at which the SSH host keys and `/etc/machine-id` were written, the uptime and the clock,
  the fingerprints of the host keys, ump's record of an install, and what shows that
  somebody used the system: the log of the logins, a shell's history, cloud-init user data, a
  TCP port on which something else than SSH answers. On the disks a history counts whatever its age,
  as a copy of another server's disks has one. In a system that runs from memory only one
  that was written since the start does: Hetzner's rescue system comes with one of examples. The script says of each port whether the
  SSH service that let meshi in holds it (`sshd=` for `port=`). A second one of those is a
  change that somebody or an image made, so it counts on the disks; it does not in a system
  that runs from memory, as Hetzner Cloud's rescue system listens on port 222 too. Ages are worked out by the server's own
  clock, which may differ from meshi's by 10 minutes. Whatever is missing or not as
  expected proves nothing.
- **Who logged in.** `who` and `last` know of terminals only, and an Ansible or a `scp` has
  none; some systems have neither any more. So the question reads systemd's journal: each
  `Accepted` of sshd, and each session of `login` at the console. The journal has to begin
  before the host keys were made, or with the system's first start (below), and to have the
  very login that asks, by the address and
  port in `SSH_CONNECTION`: a log that knows of that one would know of others. `newcomers`
  keeps how many logins meshi has judged and their hash (`Age.Others`). So the next login has
  to find exactly those and its own. One more, one less or another one is somebody's, and so is
  one of meshi's own that broke off before it had read the log. No address, name or key that
  the log has is kept. A log in memory begins at the last start: it proves nothing after a
  restart. In a rescue system the log has to begin with its start (`Age.Tells`).
- **A system that an installer made** (`fromFirstStart`). Hetzner Robot's installer unpacks the
  system in the rescue system and makes its host keys and its machine-id there, some seconds or
  minutes before the first start. So the journal begins after them. That alone proves nothing: a
  journal in memory begins so after every restart. But nobody logs in to a system before it runs
  for the first time, and two folders tell of that start. journald keeps its log on the disks
  where `/var/log/journal` is, in a folder of the machine-id's name, which it makes as it first
  writes there. So the first has to be older than the host keys: every start of this system
  wrote to it. The second has to be from the start that the journal begins with, within
  `logTakes` (2 minutes) of its first line: no start was before that one. Between the keys and that line
  is at most `installTakes` (1 hour). When a folder was made is asked of the file system (`stat`,
  `%W`); one that does not know it proves nothing. The same holds after a later restart, so a
  move back can ask it again. What it does not tell is who ran the installer: the ISP, or
  somebody by hand in the rescue system.
- **The proof** (`provesNew`): the account's key alone let meshi in, as root, on a system
  that runs from a disk; the host key of the connection is one of its files; and the oldest
  of these files, and its last start, are younger than the last listing without the server,
  and than `closedAt`. That is stricter than the closing of the list alone: a server that
  was moved here from another account, or rebuilt long after the list was closed, was not
  made while meshi was watching. The disks' word has to be `OldSystem`, and the
  acquisition's checks have to pass.
- **The rule's decision** (`decideByRule`) is made with ump from that very look, as a
  person's with the way `erase` and the depth `listed`, with `source` `Policy`, `policy`
  `newServers` and `by` `meshi`. It is only written where there is none, and where the host, read
  past the cache right before, is nobody's (`hostForbids`: no claim, no hold). It has no end, but
  counts only while the server is `New` (`hostdisks.Void`), and frees nothing that a later look
  finds. `dropRule` takes it away once the server is none, unless an install took it. For an
  install that a person asks for it counts only while the server waits, or did when it last
  answered (`hostdisks.Elsewhere`): nobody uses the old system then. Outside the rescue
  system only a move of meshi's own has that proved again. The host may not know yet that the
  server restarted. So the install's record says that the rule decided (`installRecord.Rule`),
  and the install ends as it finds the old system there: at the check, and again before it
  arms a fresh rescue system for a server that did not answer at first.
- **The move** is an `acquire-rescue` with `then=wait`, `requestedBy` `meshi` and the reason
  `new server`, with the queue, the cancel, the cleanup and the history of any other. It has
  its turn behind the moves of people and the moves back, one of meshi's own at a time.
- **One function says whether it may be** (`ownMoveStays`), for this move and [the one
  back](#back-after-a-restart): on the copy of the host that the request is written to, on
  the one that the start is written to, and with each record until the server was asked to
  shut down (`ownGuard`). It asks for the account (the setting, the pause), the host (hold,
  maintenance, claim, archive, listed), what this process saw, and the decision itself. After
  the shutdown went out the setting, the pause, maintenance and everybody who takes the server
  still stop it, until the start into the rescue system goes out: the cleanup starts the
  server from its disks.
- **Right before the start** (`beginNew`) meshi logs in once more: the same proof, the same
  host keys, another look at the disks, which is written and compared with the decision, and
  the same server in no other account. One that answers nothing is asked again each minute
  for 2 hours, and gives its turn away meanwhile.
- **Right before the shutdown** (`provesStill`) it does all of that again. An ISP that refuses
  requests for their number keeps a move at this step for up to an hour, and somebody may have
  begun to use the server by then. Every run of the step that would press the power button asks
  first, also the second press for a server that did not take the first one. Before that the
  server has to show one of the proven host keys, without a login (`stillNew`). The press may
  have to wait for one of the account's requests that go out at the same time, meshi may stand
  still, and its store may be slow. So the age of the answer is looked at once more as the turn
  of the press comes (`AskOff`). It counts from right before the question went out
  (`Age.Asked`), not from when meshi had read or stored the answer. Where it is more than
  `proofHolds` (10 seconds), the button is not pressed, and the step begins anew. Two clocks
  have to agree on that (`provenNow`): the one that measures stands still while a machine is
  suspended, and the time of day may be set back. What is left is that time and the request
  itself, which at Hetzner Robot is two: ump reads first whether the server can be shut down.
  A virtual machine that is paused may have both clocks stand still, and cannot tell.
- **Moved back.** A new server that waited and restarted runs its old system, which somebody
  may use. The rule freed it because nobody had. So the move back asks the same question as the
  first one, at both places (`beginNewAgain`); only the age is not asked again.
  `status.waiting.ownLogins` has what `newcomers` had: the logins of that log as the system was
  shut down. It is on the host, as a server may wait for weeks. A server that proves nothing
  is a person's.
- **No reset.** The decision covers what was on the disks, but not that nobody works on the
  server by now, and a system that ignores the power button may be busy with exactly that. So
  `hostdisks.NothingToLose` does not count the rule's decision, and a server that does not
  shut down within 15 minutes runs on. One that is off, or whose power the ISP does not
  tell, is not touched.
- **When it ends** (`arrivalOver`). Every write of a host's status asks it: a person who asks for
  anything that uses the server, holds, claims or archives it, gives it a login of its own or
  decides about its disks; maintenance, the pause, the setting; an operation of its own that
  failed; an install that begins to write; 24 hours. Of a server that waits in the rescue
  system the setting and the pause take nothing: its old system was shut down, and the rule
  freed its disks. It ends there when it leaves the rescue system for good, and when a person
  has it moved again after its old system may have run (`ranInBetween`, in the write of
  `stay`): such a move asks no log.
- **After a failure** the cleanup starts the server's fresh system again, the server is left
  to a person, and the account's next move of a new server waits for an hour
  (`newPause`), as what stood in the way may stand in the way of all of them. A cancel
  counts as one, a move that never began does not.
- **Handed over in the rescue system.** A server that runs from memory is asked the same
  question, of which only the signs of use count: its `/etc/machine-id` is as old as the ISP's
  image of that system, and so is the shell history that it comes with. With empty disks `waitsAlready` does what the
  step `stay` does for a server that was moved: password logins go off, the host key is
  pinned, and the host is `Ready`. The host is read again right before the first of these.
  It restarts nothing, so `status.waiting.clean` says nothing.
- **An older CRD** would drop the list without a word, and each server would be unknown at
  each sync. So it is written with strict field validation, and the sync ends there
  (`errKnownUnknown`), before a host is written.
- **The walks** (`new_servers_walks_test.go`) have servers come, be used, rebuilt, taken and
  given back at any moment, listings that fail or lie, and meshi restarted in between, and
  compare what the ISP was asked for with these rules. Those that wait then go through what
  the other walks do with a server there, and in some somebody decides that its data is to be
  kept.

### The queue of the moves

An `acquire-rescue` restarts a server and takes 14 to 16 requests at the
ISP, or up to 28 where the server is slow to go down and answers nothing. One whose
start or switch-off the ISP refuses, or never answers, takes up to about 50 in an
hour.
Somebody who asks for it on forty hosts wants forty of them at once, so they
start one after another (`moveQueue` in `internal/controller/move_queue.go`;
the numbers in `api/v1alpha1/moves.go`):

- **At most three of an account at a time** (`MaxMovesAtOnce`). A move has
  its place from its start to its end, so also for the 15 minutes that a
  server has to shut down, and while the cleanup brings it back, or asks for
  the start that the provider refuses: it would refuse that of the others too.
  Only a cleanup that watches a server which did not shut down has none
  (`onlyWatched`): that server runs on, and forty of them would hold the
  queue up for hours.
- **On Hetzner Robot, as many an hour as the limit leaves room for**
  (`MovesAnHour`): 200 requests less 40 in reserve and less what the syncs
  take, divided by 20 (`RequestsAMove`), and 1 where that is less. It is 0 where
  the syncs leave fewer than 30 (`slowMove`): meshi would shut a server down, and
  Robot would refuse its start. So something is left
  for what people do also where each of these servers is slow, and where Robot
  refuses to start three of them: `TestRequestsOfAMove` counts the requests.
  Robot counts for each account and shuts out all requests above that for a
  while, so the queue is there in every account, and for moves with
  `then=back` too.
- **A move that waits** is an operation in state `Pending`, as one that
  waits for a rate limit: it holds no worker, it can be withdrawn, and it
  asks again after 15 seconds when it is among the next three, after a
  minute otherwise. Its message says how many are before it and what it waits
  for: which servers are being moved, or, with the limit of an hour, when the
  next move can start. It is written where it changed. The API works out a
  move's place anew for each answer (`MovesInLine`), and does not wait for
  that.
- **The order** is that in which people asked, then the name; the moves that
  meshi asked for come after all of them, first those [back after a
  restart](#back-after-a-restart), then those of [new servers](#new-servers), of which
  none starts within an hour after one failed. It is worked
  out from the hosts each time, and nowhere stored.
- **What counts.** The queue remembers the moves that this process started
  within the hour, as the cache may lack them for a moment. Those before it
  are read from the hosts, from the last operation and the history, by when
  they began (`startedAt`), so that a restart of meshi starts no more than it
  may. One that began before that hour counts as long as it has a place
  (`onlyWatched` has none): it goes on asking the ISP. One that never began asked
  nothing of the ISP and does not count: it was withdrawn as it waited, or refused. An entry of an older meshi says
  only when the move ended, and counts by that where it went through.
- **A move that cannot work** (`RescueProblem`) asks for no turn, and its
  first step says why.

### OS installs

`install` installs an operating system on a server
([hosts](hosts.md#installing-an-operating-system)). A person asks for it,
for one host: no queue, sync or controller writes such a request. The
installation is ump's `pkg/install`: an `Installation` with the
account's provider (the wrapper below), the machine, the resolved
profile with the hostname set, the storage of `--ump-storage`, the
rescue image of `--ump-rescue-version` (`DefaultRescueVersion` without
it), the account's key as the signer, the decision about the disks
(`Disks`, and `Half` after a half-written install), and the settings
meshi holds to: `RequireProvedImage` (ump's rescue system must show the
word it was loaded with), `DetachedOnly` (the installer runs detached,
which the image's runner allows), and the waits. Every step loads the
key and resolves the profile again; a key or a profile that changed
midway fails the step. `internal/controller/install.go` has the steps,
`install_disks.go` the looks and the decision, `install_keep.go` what is
otherwise [where the data is kept](#installs-that-keep-the-data), and
`install_talos.go` what is otherwise [for Talos](#installs-of-talos).

| Step | Limit of a run | After a restart of meshi |
|---|---|---|
| `hold` | 30 seconds | checks first: its own operation ID in the hold |
| `check` | 1 minute; ump's storage is asked again after a minute, 3 times | runs again: it only reads, and writes a decision only where there is none |
| `look` | 90 seconds | runs again: it only reads |
| `enter-provider-rescue` | 4 minutes; it looks again every 10 seconds, for 15 minutes from the start of its wait | by ump's checkpoint |
| `load-image` | 10 minutes; one at a time in the process | by ump's checkpoint |
| `wait-image` | 2 minutes; as `enter-provider-rescue` | by ump's checkpoint |
| `check-disks` | 4 minutes | runs again: it only reads |
| `take-decision` | 30 seconds | checks first: `usedBy` and `status.written` name the operation |
| `run-installer` | 2 minutes, of which one call follows the installer for 45 seconds; it looks again after 15 seconds | follows the run ump's checkpoint names; never a second one |
| `boot-from-disks`, `reboot`, `verify` | 1, 3 and 2 minutes; `verify` waits as `enter-provider-rescue` | by ump's checkpoint |
| `look-after` | 90 seconds | ends with `status.afterwards` of the operation where a run before kept it, and looks no second time; else runs again: it only reads |

The whole operation has 90 minutes. Where ump's checkpoint is already
past meshi's step after a restart, the step goes on at ump's.

**The checkpoint** (`installRecord`) holds the fingerprint of the
account's key, the hashes of the resolved profile and of the decision,
the decision's way and what it loses, ump's checkpoint, the hold before the operation, `boot-back`'s
record and the provider's warnings; after a half-written install, that
install's `usedBy` and `status.written` (disk identities and sizes, no
contents); for an install that keeps the data, the SSH port and the host
keys of the system that is shut down; for Talos the SHA-256 of the machine
configuration and the certificates of its authorities, in ump's
checkpoint. It never holds a survey or a
decision's text, nor a secret; of the new system's facts only the image
version.

**The decision.** `check` reads the `MeshiHostDisks` from the API
reader, not the cache: the request's hash must be the stored decision's,
which holds and is used by no running operation. A server whose disks
look empty, with no decision and none asked for, gets one in `check`:
ump's `Blind` with way `erase`, allow `ifBlank`, `source: Person`, `by`
the requester. `look` and `check-disks` compare the disks with it, and
write `status.survey` and `status.lastCheck` before they pass or fail.
`take-decision` writes `spec.decision.usedBy` once, locked to the
resourceVersion of a fresh copy whose hash is the checkpoint's, and then
`status.written` from ump's `Checkpoint.Disks`. From there the API
refuses to change or take back the decision (`checkDecisionTaken`).
`look-after` keeps the look and `status.afterwards`, then removes
`status.written` and the decision it used. The install has succeeded
once the new system answered: a look that cannot be made or kept says
so in the message and fails nothing.

**Cleanup**, by the record: without a hold of the operation nothing;
without an arm `restore-hold`; an arm without a reset `leave-rescue`,
`restore-hold`; a reset where ump's `MayHaveWritten` is false (and the
record says nothing was written) `leave-rescue`, `boot-back`,
`restore-hold`, which also takes away `usedBy` and `status.written` of
the operation. Where it may have written only `leave-rescue`: the server
stays in ump's rescue system, the hold, `usedBy` and `status.written`
stay, and the message adds `the disks may be half-written: install
again, or release`. Once the new system answered (ump's checkpoint at
its end with the system), nothing: the install's entry says it is
installed also where the operation is cancelled or runs out of time in
`look-after`. `boot-back` takes ump's rescue system for a rescue
system, also where its host key was never proved; leave-rescue keeps
where ump's checkpoint was (`leftFrom`), which it moves to its end.
The steps are chosen by the copy of the host that the last step had. Where
the store took the record of the installer's start and only its answer was
lost, they are those of an install that wrote nothing. `boot-back` and
`restore-hold` read the record again: the first starts nothing then, and
the second leaves the hold, `usedBy` and `status.written` as they are.

**After a half-written install.** `check` marks the record `earlier`
where the `MeshiHostDisks` has `status.written` of another operation
whose entry in `status.installs` did not succeed. The server may still run the
rescue system that it was left in, from memory. Where meshi does not know the
host key of the server's own system, a login takes that one for it, as one that
uses all disks; and by ump's rules nothing on a disk in use is what an install
left there. So `look` leaves it out of what it compares and keeps
(`withoutRescue`), and an inspection in between out of what it compares. A
partition that is mounted there ends the install in `look`: `check-disks` comes
after a restart, and would take it for the earlier install's.
Such an install never runs `boot-back`, also where it writes nothing,
and its message adds the same note. The one exception is an install that
keeps the data, after one that wrote its system completely (`prev`): that
system is not half-written, so where the install shut it down and did not
see the server in the rescue system since, `boot-back` starts it again
(`shutWritten`), also after a reset that the provider did not answer, and
the message adds no such note. Once it was in the rescue system such an
install leaves the server there, and says that. `take-decision` records
the earlier `usedBy` and `status.written` before it marks the decision,
and `restore-hold` puts them back, with the earlier install's hold. The
check that refuses `acquire-rescue` (`HalfWritten`: held for an install
whose entry did not succeed) is the API's and the host controller's.
An install that succeeded half-wrote nothing: where it was cancelled or
ran out of time in `look-after`, its decision and `status.written` stay,
and neither `earlier` nor the written disks (`useDecision`'s `half`)
come of them (`installSucceeded`). A later install with that decision
compares the disks, the new system on them included, with it as with
any other, and writes nothing where they differ.

**The wrapper** is `rescueProvider`, as for `acquire-rescue`, and passes
on ump's `Preflight` (the provider's warnings, such as a Robot firewall
that drops answers) and `DiskBooter` where the provider has them.

**The record.** `status.installs` gets the install's entry, `Running`,
right before `run-installer` starts the installer, and its end with the
operation. The history gets `Installed`, and the host's recorded host
key becomes the new system's: of the keys ump's record lists, the one a
login with x/crypto's default algorithms is shown, ECDSA before RSA
before Ed25519 (`loginHostKey` in `install_disks.go`); none where the
record lists none. The key that the [host's own
login](#a-hosts-own-login) saw is cleared, and the login itself goes.

An install that failed gets `oldSystem` where its record proves that the
server runs what it ran before, or has it on its disks as it was
(`oldSystemStays`): nothing was written, or that system was seen to run
again. Where the database lost changes of the record, or the disks may have
been written and nobody saw the old system run again, it gets none. The
install whose system the server runs is the newest one without `oldSystem`
(`SystemInstall`). So an install that is refused on disks which an earlier
one left half-written brings no older system back. That entry stays when the
oldest go (`appendInstall`). A host where that install succeeded with an administrator
(`RunsInstalledSystem`) is logged in to as that user, on port 22, with the
account's key only (`sshlogin.Logins.Target`), and the rescue trip scans port 22 for
its system. A login that somebody sets on such a host later goes before
that.

**Installable.** The API and the lists ask `osprofile.CheckInstall`:
ump's `Installation.Check` with a stand-in provider, machine, hostname
and a process-wide stand-in key, without disks, so the answer holds for
every server; `installable` and `reason` come from it, computed on each
request. While the storage cannot be read, a profile counts as
installable. The API's `checkInstall` adds what depends on the host: the
account lists it, it is not `Pending` for another reason than its disks,
the architecture, and the decision rules. A Talos profile counts as
installable when the machine configuration is the only thing missing.

### Installs of Talos

An install of [Talos](hosts.md#talos) needs a file that holds the secrets of
a cluster. `internal/machineconfig` keeps it in the Secret `<host>-install`,
with the operation's ID beside it.

- **The name is fixed**, for the reason that holds for a [host's own
  login](#a-hosts-own-login): whoever may change hosts, and not read Secrets,
  could else have meshi send any Secret to a server. The ID binds the file to
  one request, so that no later install takes an old file.
- **The host first, then the Secret.** The API writes the request into the
  host, and only whoever won that stores a file (`Put`). So a request
  that is under way is always seen by whoever tidies up. Where the file cannot
  be stored, the API takes its request back. An install whose file never comes
  ends by itself: `check` waits a minute for it.
- **Every step reads it** until the installer is done, as ump compares it
  with the SHA-256 in its checkpoint. An installer that is done and whose
  record could not be read needs it no more. A store that does not answer is
  asked again after a minute, in `check` 3 times, later until the operation's
  deadline.
- **Who deletes it** (`Tidy`): the end of the install, the API after a file
  that came late, and each sync of the host, which covers a request that was
  withdrawn, an archive and a restart of meshi. It goes when its operation
  neither waits nor runs. There is no rule by time. One that a person made
  has no labels of meshi, and stays.
- **No SSH.** ump's `Verify` asks port 50000 for a certificate of the
  cluster's authority. A worker shows itself only once it reaches its control
  plane, so after 15 minutes of silence it is taken as installed
  (`AcceptUnconfirmed`), and the message says that nobody has seen it run. A
  control plane has failed then. meshi restarts neither: a dedicated server
  may need ten minutes to start, and a reset may hit Talos while it makes its
  partitions.
- **Short looks.** A look of `verify` waits up to 30 seconds, as for every
  system, until the wait is that old: ump's rescue system may answer for a
  moment after the reboot, and one that still does at the end of a look says
  that the reboot did not take. From then on a look asks for 5 seconds
  (`talosLook`), and the worker is free for 10. Else a few silent servers would
  hold all of `--max-concurrent-operations` for 15 minutes.
- **Nothing is known of its disks** afterwards. `look-after` logs in to
  nothing, `status.survey` and `status.lastCheck` go, `status.disks` is
  `NotLooked`, and the host waits for a decision once it is released: the disk
  holds the cluster's keys.
- **What no text may hold.** ump's errors name keys, kinds and lines of the
  file, and no value. An API server that refuses the Secret may quote it, and
  a webhook that it asks writes what it likes, also as the reason and as a
  warning. So of a refused write meshi repeats Kubernetes' own reason or the
  HTTP status (`hostsecret.Quiet`), and does not log the warnings
  (`hostsecret.Unlogged`). `TestLeakMachineConfig` looks for the file in every
  answer, log, object and file of the database, and in what the ISP and ump's
  storage are asked.

### Installs for the machine that claimed the host

An install in the name of the machine that `spec.consumerRef` names is the one
operation that a claimed host takes from its cluster ([installing a claimed
host](hosts.md#installing-a-claimed-host)). `api/v1alpha1/consumer.go` has what
the host's side and the machine's have to agree on, and
`internal/controller/install_consumer.go` what is different from a person's.

- **The name is the claim.** `ConsumerRequester` makes `machine:<namespace>/<name>`
  of `consumerRef`, and `""` of one that names its machine incompletely or
  ambiguously (no namespace, a `/` in a name, another kind or group): nobody
  installs such a host. `AskedByConsumer` compares whole names. `hostRefuses`
  asks before the install starts, `takeHold` on the copy of the host that it
  writes the hold to, and `installStands` at every step. `force` is not looked at.
- **Hold and claim.** Two CEL rules: beside a claim only an `Install` hold, and no
  new claim beside any hold. The second compares with the object before, so it
  is not evaluated as a host is created. `endHold` removes the hold after an
  install that went through, only while the machine that asked still has the claim,
  at the operation's end and at every sync of the host: so it does not matter
  where meshi stopped. A lost install (`holdLost`) takes its hold whoever has
  the claim by then.
- **The rule's decision** holds only for a new server, which it is not once the
  installer starts. So `check` makes it the machine's own (`ownRule`): the same
  text and hash, `source` `Person`, `by` the machine, without `free`. Still nobody
  decided, and the decision itself says so (`TakenFromRule`): a machine decides
  nothing, and what an install writes about empty disks comes without a look. So
  it holds, for whoever asks, only while the server is in the rescue system
  (`hostdisks.Elsewhere`), where an earlier attempt may have left it, and lets
  nobody cut a running system off (`NothingToLose`). That ends once an installer
  started with it (`hostdisks.ByRule`): the system that the rule went by is gone.
  A person's install is refused by what the host says of the server. That of the
  machine whose own it is, is not: nobody can decide about a claimed host, and an
  attempt during which nothing answered leaves it open which system runs. So `check`
  looks at the server, and goes on only where that is in a rescue system after the
  look, as far as meshi knows. Where nothing answers in the first attempt before the
  decision is the machine's own, the server is new no more, and the rule's decision
  ends as it does for any other new server.
- **`take-decision`** does three things more, in this order, before it marks the
  decision as used: it looks once more through the look that `check-disks` made
  (`notOwn`: a target of ump's checkpoint may be no volume of the provider;
  `notEmpty`: every disk that is no target has to be `blank`,
  every thing has to lie on a known disk, and a look with too many things to list
  counts as data); it writes `status.claimed` with strict field validation, so
  that a CRD without the field fails the install and not the record; and it sets
  the gate in the same write that goes on to `run-installer`. The look is known
  again by its hash and by the boot that ump's checkpoint names: where it could not be
  kept, the install stops.
- **`status.claimed`** adds up over the installs of one machine (`addClaimed`): a
  disk is known again (`sameWritten`) by its size with its key, a serial number or a
  WWID, where no other identity contradicts. The number of an NVMe namespace is
  none of these: two disks of one model have the same. Every disk of one look has an
  entry of its own, and one that was replaced keeps its. A record that
  would grow past its limits stops the install. The UID is kept and not
  compared, since a restore gives another one.
- **The decision that was used** frees the host for nobody, also where it outlasts
  the install: `look-after` takes it away, but may be cancelled, be out of time or
  not reach the store. `hostdisks.Free` says `Changed` of it, by the entry of the
  install that went through (`installedWith`), as of one that keeps the data, and
  the next install refuses it. `endHold` leaves the hold while the host still says
  that its disks are free.
- **The provider ID** (`ProviderID`) goes to ump with every step until the
  installer is done: ump's checkpoint fits only the file and the ID that the install
  was started with.
- **The words.** The API's sentences and the notes of a person's install say to
  install again or to release. `goesOnText` replaces that where a machine asked,
  and keeps the beginning, which the UI knows the end of an install by.

### Giving a claimed host back

`spec.giveBack` is the order, `status.claimed` of the `MeshiHostDisks` the record of what
the cluster took, and `status.giveBack` the answer ([giving a claimed host
back](hosts.md#giving-a-claimed-host-back)). `api/v1alpha1/giveback.go` has the kinds and
the sentences; in `internal/controller`, `give_back.go` has when a try begins and how a
claim ends, `give_back_steps.go` the steps, and `give_back_disks.go` what the disks have
to hold. Two rules stand above the rest: the claim is there until the disks are erased, the
server is off or a person gave up; and nothing is erased because something is missing.

- **The finalizer** `meshi.zhurko.de/claimed` is on every host with a `consumerRef`,
  whoever wrote that (`keepClaim`, the first thing that a reconcile does). `deleted` says
  of a host that is being deleted whether anything is still done with it: a claimed one
  goes on. `noteDeletion` has it say so, in a condition and once in an event.
- **The host controller asks for the action itself.** Once nothing else runs, it writes a
  request for `give-back` (`syncGiveBack`), as `spec.giveBack.by`. The action's table entry says
  `Own`: the API refuses it. A request without an order ends as `Failed`. Before it, the request of
  an install in a machine's name is removed, which cancels it as a person does
  (`giveBackFirst`); every other operation is waited for. What no reconcile tells of, a paused
  or deleted account and the server in the listing, is looked at once a minute.
- **What is known decides** (`giveBackWayOf`): `erase` with the record of this very machine and
  the order `Erase`; `keep`; `unknown`, where the cluster's system may be there and no record says
  on which disks; and `nothing`. Only the first erases.
- **The steps.** `check` reads what the way needs. Where there is a record, to erase or to keep, it
  first tries the system that runs: where that lets meshi in, it compares the disks there, since a
  system with SSH is not the cluster's Talos. Until that is known, no cleanup touches the server
  (`Others`, recorded before anything that may fail). A login that the server refuses, or that
  nothing answers, says that nobody gets in; any other failure says nothing of the system, and ends
  the try (`asked`, `inspect.LetIn`). After an install of Talos that went through it
  tries that only with a login of the host's own (`RunsWithoutSSH`). Without a record there is nothing
  to compare with: the server is switched off, whatever runs there.
- **Another claim.** Every record before a side effect asks on the fresh host whether the order of this
  very object is there still (the guard of `newGiveBackRun`). So does the progress line that ump's library
  reports between the record and the side effect (`strict`), and a cleanup before it switches a server off:
  whoever takes the claim away and gives the host to the next machine has nothing done to that one's
  server.
- **The power button** starts a server that is off. Where the ISP does not tell the power, it is
  pressed once, in the first try, and only if something answers at the server's address (`goesOff`).
  `enter-rescue` is that of an install, but takes the place of a rescue system that was armed
  before (`rearm`): nobody else starts a claimed server. `compare` looks, finds the disks of the record
  and proves them (below). `unbootable` and `erase` have the same code, which calls `install.Erase` of
  ump's library: that starts the erase, or says how far it is, and returns. So no worker waits
  for an erase; the step runs again every 15 seconds until nothing starts from the disks any
  more, then once a minute. `collect`, `leave-rescue` and `stay` are those of `acquire-rescue`, whose
  record the checkpoint embeds; the look of `collect` has to find the disks empty. `switch-off` is
  the only step of `keep` and `unknown`, and of a person who gave up. `end` ends the claim, and does
  not fail: it tries until it is through.
- **What proves the disks** (`claimedLook.stillCluster`): the disk with the system has a partition
  table of `status.claimed.tables`; or all are empty; or the machine's last install did not go
  through, and its decision covers what is there (`installCovers`); or `status.claimed.erase` is there,
  and the disk with the system has neither another partition table nor anything with a name on it
  (`named`: an MBR has no GUID, and ump's record does not tell it from none). The decision alone proves
  nothing, as one made without a look allows anything: each disk has to have the record's table, one
  of the installs', or nothing with a name; and the one with the system not the record's table, once an
  installer may have written. Against all of them speaks another operating system (`otherSystem`):
  one on a disk of the record that is not the cluster's, or one that runs from anywhere else. Then
  nothing at all is erased, and a person decides.
- **Which disks are erased** (`claimedLook.disks`): they are found by serial number, WWID and
  size (`claimedDisks`). One without any of these is found by its table, or as the only one of its
  size, and erased where its table is the record's or the installs', or where an erase of it had
  begun and it has none: ump's record knows it then. What ump does not write to, or is not the server's own,
  is left out. What is left out or missing is named in the end, and the host is held: also a disk
  without a number that looks empty, where the cluster may have written to it.
- **The record of the erase** is ump's, and opaque to meshi. ump calls `Save` before its first
  write and whenever it came further; `eraseSaves` writes it to `status.claimed.erase`, strictly, and
  says no, so that nothing is written, where the order, the claim, the record or this process's hold on
  the operation is gone. It looks at the host past the cache for that, before the write and after it. The
  order and the record are two objects: an order taken back in the moment between that look and ump's
  first write is seen at the next look, which ends the erase. The record goes as the next install of the
  same machine adds its disks (`addClaimed`): it says nothing of what that one writes.
- **`stoppedAt`** is written once: when ump says that nothing starts from the disks and none that may
  hold the system is missing or left out; when the ISP says that the server is off; when the phase is
  `Missing`; or as the claim ends. A machine of Cluster API [goes by it](#when-a-machine-goes), and
  does not wait for the erase.
- **A try that fails** cleans up: it ends the erase (`install.StopErase`), and leaves the server
  in the rescue system where nothing starts from its disks; else it switches the server off hard.
  Then the next one comes (`giveBackEnded`, in the write that ends the operation), after 1, 5 and 15 minutes
  and then every hour. Each begins at `check` and goes on from the record. An erase
  that hangs ends with the deadline of the operation, 72 hours.
- **Giving up** is looked at in every step. The erase is ended, or the server switched off hard, and the
  note says what is done disk by disk. Where neither can be made sure of, it says what may still run there.
  Without an account, or with a server that is not listed, the claim ends without an operation
  (`endBlocked`).
- **The end** (`endClaim`) goes in one order, and each part of it does nothing where it was done before.
  First, on the `MeshiHostDisks`: the decision, after an erase whoever made it, else only that of the
  machine; then `status.claimed`, and after an erase `status.written` and `status.lastCheck`. Then one
  write on the host takes the claim, the order, the finalizer and the install's hold away, or
  puts the hold `GivenBack` in its place. The status comes last. In between no other machine can
  take the host, and after it nothing of the old one is left that would count against the next. A claim
  that is another one's by then is not touched.
- **The note of the hold** (`holdNote`) has the order's `thenHold` whole, since nothing else on the host
  has that once the order is gone; what meshi knows of the disks is cut or left out where there is no room
  for both, as `status.giveBack`, the history and the audit log have it. It is never empty where either
  says something: an empty one means that nobody holds the host.
- **After a database lost its last changes** a give-back does not go on where it was: the try ends, and
  the next one looks at everything anew (`runSteps`). Without the record nothing is erased.

### Installs on a server that waits

An install that erases starts in the rescue system that a server was left in
([hosts](hosts.md#an-install-on-a-server-that-waits)). The table of the
actions is the same; `enter-provider-rescue` is not run.
`internal/controller/install_waiting.go` has what is otherwise.

`check` looks there before it asks the provider anything (`lookThere`), as
the check every 10 minutes does: only to the pinned host key, with the
account's key. Where the server is `Ready` after that look, the record gets
the `status.waiting` that holds (`Waited`) and a checkpoint of ump's at its
step `load-image`, with the pinned host key as the rescue system's: ump goes
on from there as if it had entered that system itself. `startsThere` compares
the two keys, so a record says by itself which way it went. The provider is
not asked for the power, for what stands in the way or for anything else, and
nothing is armed. The next step after `look` is `load-image`.

**The jump** is what the reset is on another server. ump saves its checkpoint
right before ump's rescue system may start; the same write says `NotThere` and
sets `resetAt` (`noteJump`). From then on (`jumped`) no step looks for the
server in the old rescue system, and nothing resets it, whatever answers or
does not: it may run ump's system, or the installer. Only ump's own word that
its script ended without a jump (`notLoaded`) takes that back. After a
restart of meshi the step goes on at ump's checkpoint, which looks for the
image and jumps no second time while that may run.

**When the server is not there**, `check` decides by what the look found:

| The look | `check` |
|---|---|
| nothing answered | looks again for 2 minutes (`Silent`; the time that meshi was away does not count), then goes the way through the provider |
| the server's own system; a rescue system that refuses the key; another key of the account by now; one that nobody made ready; a restart that somebody asked for less than 5 minutes ago | goes the way through the provider at once |
| a host key that is not known of this server | writes `NotThere`, and the install ends (`endsThere`). The record keeps it (`Stranger`), so that a step that runs again ends too |
| a refused connection, or one that shows no host key (`closed`): some system runs | looks again for 2 minutes (`Closed`), as one that starts takes no connection for a moment. Then it writes `NotThere` with `runs` `Unknown`, and the install ends in the same way |
| meshi could not look at all | looks again for 2 minutes (`Blind`), then the install ends |

The way through the provider is the one of every install, in the same step.
The record keeps why (`Anew`), and the progress says it up to the reset.
`look` and `load-image` give the server back to `check` (`checkAgain`) where
they do not get in there any more, before the jump; `look` also where a server
that was to be reset answers there again. After three times the install ends.

**Between `check` and the reset** a system may come up on a server that did
not answer. `look` sees it, and `enter-provider-rescue` looks once more before
it calls ump (`beforeArm`). Both decide in the same way (`cameUp`): a host key
that nobody knows ends the install, and a system that takes no connection, or
the rescue system itself, goes back to `check`. If meshi stopped between the
arm and the reset, `enter-provider-rescue` looks again as well. Then nothing
goes back to `check`, which would forget the arm: a system that nobody knows
ends the install, and the cleanup disarms the rescue system.

**Cleanup.** Before the jump there is only the hold to restore, and
`status.waiting` was not touched. After it `leave-rescue` waits until the
server shows which system runs (`settled`, counted from the cleanup's start),
and disarms nothing at the provider, as nothing was armed. Only where nothing
answers for 5 minutes it asks the provider for the power (`dark`). There is no
`boot-back`. `endWaited` pins the host key of ump's rescue system, without
`readyAt`: a next look knows it, and nothing but a restart into a fresh rescue
system makes the server ready. Where the installer may have written, the
cleanup is that of any install.

`clean` and `ownKeys` stay as the move there wrote them, where the server is in
ump's rescue system in the end: its own system did not run (`neverRan`). Of one
that went off only `ownKeys` stay. An install that had to reset the server first
does not know what ran before that, as it shuts nothing down; it leaves `clean`
only where ump read the pinned host key right before the arm (`ranThere`). Once
the installer may have written, `clean` goes, and after an install that went
through `ownKeys` go too.

#### Keeping the data from there

An install that keeps the data starts there too
([hosts](hosts.md#keep-on-waiting)), with the same checkpoint and the same jump.
`internal/controller/install_keep_waiting.go` has what is otherwise.

**The condition is `clean`.** `status.waiting.clean` is the only thing that says
that the old system wrote its data out. So every write of it is a promise: `stay`
writes `true` only where the ISP said that the server was off after the press, and
where nothing said that this was another system than the one on the disks
(`Unplaced`, `Other`), a move of a server that waits keeps it only where the server
still shows the pinned host key, whose private half is in the memory of that one
rescue system, and whatever may start another system takes it away. A look that
finds a rescue system which no operation saw takes it away too, and so does an
operation that ends in one that it is not known to have started (`leftInOwn`): ump's
library kept no host key of it, and the ISP reported another one, or none. The old
system may have run in between. A database that loses its last changes may bring an
old `true` back ([after a failover](#after-a-failover)). `WaitingKeepWhy` is the one
place that turns it into words, for the API, `check`, the condition `DisksFree` and
so the UI. The loop and the listing write what they found without the decision, so a
write that changes these words brings a reconcile of the host (`keepsElsewhere`).

**No way out restarts the server.** An install that erases resets a server that
does not answer there, as its decision covers whatever runs. Here the data may be
mounted by then. So `check` (`lookThereToKeep`) ends instead, and `Ended` in the
record keeps why, so that a step which runs again ends too. The one exception is
the server's own system, known by `ownKeys` or by a login's host key: then the
install is one on a server that runs, which logs in, looks and shuts it down
(`Anew`, up to the reset in the progress). For a server that answers nothing the
ISP is asked once whether it is on, to say what a person does next.

**Nobody else may write as the server jumps.** The kexec ends the rescue system
without a shutdown, and somebody may have logged in there. `inspect.LookAtDiskUse`
runs a script there that reads `/proc` and `/sys`: mounts of every process's
namespace that are for writing, file systems that are in use and mounted nowhere,
swap, arrays and volumes that are worked on, and block devices that a process has
open for writing. ump's survey does not say these. `look` asks once, before it
starts arrays itself. The second time is in ump's record right before its entry
script goes out (`holdDisks`): that script downloads ump's rescue system for a
minute or more before it jumps, and somebody may mount a volume meanwhile. So the
same script has the kernel refuse writes from then on (`blockdev --setro` for each
disk, partition, array, volume and loop device over one that was writable), looks
again, and takes that back where something was faster. What somebody activates later
is a device of its own that this does not cover: the script finds devices by their
numbers, under any name and in any `chroot`, but only those there are. A kernel ends with the kexec, and the flag with
it. Where nothing jumped, `leave-rescue`, or the step itself before it looks again,
takes it back (`releaseDisks`). The step may not get that far: the server may refuse
the login, or nobody can say whose the install is. So `Held` stays in the record when
`check` looks again, and an install that ends there has `leave-rescue` too, although
nothing was armed. Both scripts go out only while the install is this
process's own ([above](#two-processes-at-one-operation)): a late one would make the
disks of a server read-only that waits on, or writable right before another install
jumps. So the login comes first. Then the record gets `Held` right before the script
that holds, each time (`noteHold`), and the host is read again right before the one
that takes it back (`still`).

**What the disks say of `clean`.** The script also reads the first bytes of the
file systems that are not mounted: whether the journal of ext4, the log of xfs or
the log tree of btrfs holds something. Where that is one that the old system
mounted (`hostdisks.NotUnmounted`), the install ends and writes `clean: false`: the
ISP's word was wrong. ump's installer says the same of the old root in its plan's
warnings, which its library lets pass. `notePlan` keeps such a warning in the
record, also of an install that somebody cancels right then; an install that started
there ends on it before the decision is taken (`uncleanInPlan`). Where it ends before
that for another reason, its message says it at the end (`asItWasNote`): the host has
`clean: false` from then on. Any other has shut the old system down itself or found the
server off, so that starting it once more changes nothing: it goes on, and the
warning is in the progress and in the message at the end (`Warned`).

**After the jump** all is as for any install that keeps the data, but for the
cleanup: `keepCleanup` has no `boot-back` where the server waited. An install that
wrote leaves the server in ump's rescue system, and the next one goes on there
(`resumed`). If the server is in the ISP's rescue system by then, `check` refuses:
neither starting it from its disks nor installing from there is right, as what the
installer saved is gone. The way on is a server that is switched off
(`hostdisks.HalfWritten`).

### Installs that keep the data

A decision with ump's way `keep` replaces the system in its partitions
([hosts](hosts.md#keeping-the-data)). The table of the actions is the
same; the step's code has a longer limit of its own for such an
operation (`stepCode.limit`): 18 minutes for `enter-provider-rescue`,
where the shutdown takes up to 7, 6 for `check-disks` and 8 for
`run-installer`, which ask the installer for its plan. A run holds one
of the `--max-concurrent-operations` workers for as long as it takes.
While no reset went out, `enter-provider-rescue` goes on for 20 minutes
from its first run (`keepWindow`), so that a way to the server that is
gone for a while does not end the install; from the reset on, the 15
minutes of the table count.

**Down before the reset.** The volumes that stay are mounted while the
old system runs. ump's `EnterProviderRescue` logs in as `RunningUser`
(`LoginUser`, on `LoginPort`) with the account's key, also where the host
has a login of its own: ump takes no password, and registers at the ISP
every key that it logs in with. The look does the same. ump records that
it is about to shut the system down, halts it and waits until it is down
(`Waits.Shutdown`, 5 minutes) and nothing has answered for 2 minutes more
(`Waits.Quiet`); only then the provider resets. `look` therefore must
succeed: without a login that can halt the system the install ends
there. The record notes when the shutdown went out (`shutAt`), and the
cleanup follows it. A system that did not go down is not reset, and ump
takes the shutdown back in its record; the message says that it may
still go down (`keepNote`). One that went down without a reset, because
the install was cancelled then, is started again by `boot-back`
(`startAgain`): switched on where the provider says that it is off, reset
where it took the shutdown and nothing answers for the same 2 minutes.
Somebody may have started it meanwhile into the rescue system that was
armed for it.
`boot-back` knows that system by the host keys that the provider reported
as it armed it (`answers`), and the way back is then the usual one, a
reset out of the rescue system. Hetzner Robot reports them. Hetzner Cloud
does not, and an unknown key proves nothing: the old system may hang with
its volumes mounted while something else answers on port 22, or somebody
rebuilt the server. So `boot-back` leaves such a server, whatever the
account trusts, and the message says so. It also
leaves one of which nobody can say whether it runs, after its limit.
After a restart of meshi in the shutdown
the step goes on by ump's checkpoint, which never sends a reset to a
system that it did not see go down. A meshi that comes back only once
nothing answers has not seen it: the install ends, the server stays
halted, and the message says that it may be shut down.

**Silence is all that shows from outside.** A halted server has its power
on, and the network may go while services still stop and the volumes are
still mounted. So the silence that counts as down (`downQuiet`) is longer
than the 90 seconds that systemd gives a service to stop. A system that
gives one more time, and whose network goes first, may still be cut off,
and nothing shows it. The two other ways, `erase` and `disks`, shut
nothing down and do not wait for this.

It also has to be the right port. `look` records the one that it logs in
on (`LoginPort`), and the install goes by that to its end (`ownPort`):
somebody may remove the host's login with kubectl meanwhile, or change the
port in the account's settings, and a firewall may drop what comes to port
22 while the old system still runs.

**A server that somebody started meanwhile.** Once the reset into the
rescue system went out, the way back is that of `acquire-rescue`, but the
server may have been started from its disks since, with the volumes that
stay mounted. `boot-back` is more careful then (`rescueTrip.keep`):

- A rescue system that let meshi in and answers nothing any more is reset
  only after 5 minutes of silence as well. They count from the first look
  without an answer, and begin again after each answer. A refused
  connection is an answer: a kernel runs there. Of the time between two
  looks at most 75 seconds count, and after a gap of more than 4 minutes
  they begin again: meshi may have been away (`stretch`).
- It takes an unknown host key for a rescue system only with proof
  (`strangerKept`): the provider reported the key, or meshi has not seen
  the key of the rescue system yet, knows one of the old system that
  this one is not, and the system lets `root` in with the account's key,
  which the rescue systems were given, and does not say that it runs
  from a disk. That login only reads. The recorded key of a server that
  was off before is no such key: nobody logged in to it since, and its
  system may have another one by now. Nor is one that somebody confirmed
  for the host's own login and that no login saw (`seenOwnKey`).
- A server that answers for 5 minutes and proves nothing is left, and the
  message says that it runs a system meshi does not know. One look that
  fails at the old system's port, while another program answers on port
  22, is therefore no reason for a reset.
- A server that was off before has its power cut only where a look right
  before shows that it is in the rescue system (`switchOffKept`). Any
  other is asked to shut down, but not the server's own system that
  answers in place of the rescue system. `acquire-rescue` cuts the power
  of one that answers nothing 5 minutes later; an install that keeps the
  data never does. A request that the provider refused goes out again
  with the cleanup's next try, and one that it did not answer after 5
  minutes. So does one that the provider took while nothing answered,
  where something answers now: a system that boots takes no notice. On
  Hetzner Cloud that is the way of an install that is cancelled before
  meshi got into the rescue system. A server that is still on 5 minutes
  after the provider took it is left on, and the message says so. The
  record has when the request went out, whether anything answered then
  and whether the provider took it, so that a restart of meshi changes
  nothing of this.

The same holds at the other end. Before `reboot` meshi looks at the host
key on port 22 (`rebootInstalled`): where it is not that of ump's rescue
system, somebody started the new system already, and the step counts the
reboot as done. ump's library leaves a server alone too that shows the
host key of the new system or of the old one, but has the provider reset
one that does not answer for a minute, and a system may take longer to
start. One that answers nothing for 5 minutes is reset, as a rescue
system that hangs.

**What the message says of the server.** An install that keeps the data
looks at the server once more as it ends, and says what it found
(`leftAs`, `keepNote`, `leftNote`, `inRescue`): somebody may have started
it since the shutdown, and a request that the provider did not answer may
not have gone out. Without that look the record only says what was asked
for. So the message of an installer that failed says nothing of the server
itself (`keepFailed`). It says that the old root is gone only where ump's
checkpoint says that the installer wrote (`Wrote`): the start of the
installer is recorded before it goes out, and it may never have run.
Where a person is to cut the power or to reset, the message names the
same 2 minutes that meshi waits itself (`downText`), and after an install
that half-wrote the disks it says to cut the power at once of no server
that was seen to run (`downNote`).

**Which system is shut down.** Another machine that answers at the
server's address could take the shutdown in its place, and the provider
would then reset the server while it runs. ump therefore asks meshi about
the host key before it sends the command (`RunningHostKey`,
`checkRunning`). meshi takes the keys that it knows of this server
(`knowServer`): the recorded ones (`SeenHostKeys`, not one that somebody
only confirmed), that of the look a moment before, and those of the
systems that an earlier install started there, which its
`status.written.run` has. A server of which it knows none is refused, not
trusted: that is one which was off at the look, and which nobody logged
in to before, or a rescue system that never answered.

**Three comparisons.** Besides the two looks, `CheckDisks` runs the
installer with `--plan` and compares what it would format, keep and
mount with the decision (`Decision.Covers`). `lookKeeper` stores the look
and the plan in one write, before the step passes or fails. The installer
writes only for the hash of that plan.

**After a failure while writing**, `leave-rescue` keeps ump's checkpoint
in `status.written.run`, with the hash of what was to be installed and
the new system's administrator. What the installer saved of the old
system may be in the memory of the rescue system alone, so the next
install with the decision does not take the way of others, which resets
the server: its `look` asks whether the server still runs that rescue
system, by the host key in the checkpoint, and goes on at
`take-decision` from there (`resumed`). Where the server runs something
else, the install takes the usual way, and ump looks for the old root by
`status.written.places`. Where the installer then finds no old system
any more, no install with the decision gets further: the record says
`lost`, and the messages name the two ways out.

The checkpoint is kept as well where the installer was done and the new
system was not seen to run (`installerDone`). The next install with the
decision then finds that system in the old one's place: its `look` logs
in there as the administrator, with the host key that the installer
recorded, and ends (`writtenAlready`); where the server does not run it,
the plan of the installer shows it in the rescue system, and the install
ends there (`keptDiffer`). Both ask for a new decision, about what is
there now.

The decision of an install that wrote and did not go through holds until
one does (`hostdisks.Unfinished`), whatever a look finds and however old
it is: nobody can make it again, for the old system is gone. Two
differences end that, the installer's own words that the old system is
gone or replaced (`overAndDone`). Saved again, the same decision goes on
as before; the API refuses another one that keeps the data from a look
older than what was written (`hostdisks.StaleLook`). A decision whose
install went through says so instead of holding (`installedWith`).

**Not for others.** `hostdisks.KeepsData` says of a decision whether it
leaves data on a disk that it writes to. `DisksFree` then has the reason
`KeepsData`, `DisksGated` counts the host as `Pending` without the gate
too, and `free` is refused, in the API and in the host controller. The
decision goes with the install, or with the release after one that
failed; the data does not. So such an install sets the gate at its end
once it may have written, on a host of any account, and the host waits
for a person until its disks are freed.

### OS profiles

`internal/osprofile` is what the API and the profile controller share,
on top of ump's `pkg/profile`. One `Cache` per process wraps the storage
(`--ump-storage`, ump's own by default): the catalogue
(`profiles/index.json`), the files of named entries and the published
profiles, each fetched at its first use and kept for an hour; no start
waits for it. One caller fetches and the others wait for it; the fetch has a
context of its own, so a caller that goes away fails no one else. A
failed fetch keeps the last good copy, reports the error and is not
repeated for a minute. A storage without an index gives the catalogue
ump was built with.

ump's library gives a published profile only parsed. meshi shows the file
with its comments, so the cache fetches the text itself, by ump's rules
(a name the catalogue lists, at most 1 MiB, no credentials), and parses
it with `profile.Parse` before anyone sees it. It reads the files of
named entries the same way, which tells a storage that does not answer
from one that is newer than this ump.

ump reads the profiles of the person who runs it; meshi reads those of
everyone who may write one, and the storage's, in one process for all. So
every text has bounds before ump works on it (`limits.go`): its size; no
YAML aliases, which multiply; no repeated keys, as the parser words an
error for every two that are equal; and the size of the regular
expressions of a layout's targets, whose repetitions are written out when
they are compiled. The files of named entries have the same bounds, and
may be longer. The cache keeps the files of the 64 profiles asked for
last, and of one it refused the reason alone. Error texts are cut, the
storage's included, and a private key is never part of one.

`Offered` is the list of the profiles meshi offers, in order, in one
place (`offered.go`). A catalogue entry of a family this ump does not
know keeps its place in the list, with the reason: ump takes every OS it
does not know for an image, and would unpack one that is none.

`KeyResolver` says what the key references of a profile's users mean in
meshi ([the table](profiles.md#keys-of-users)): key lines are themselves,
`ump` is the account's key, which the caller passes in, `local` is
nothing, and all others are refused, without reading a file. Checks use a
stand-in key, made once per process, whose private half is dropped.
`Resolve` fetches the named entries only for a profile that names one.

The profile controller (leader only) checks each `MeshiOSProfile` when
its generation changes, every hour, and every minute while the storage
cannot be read, and patches the status only when something changed. The
API checks what it can without the storage before it writes (`Parse`);
with `?dryRun=true` it runs the whole check and stores nothing. A change
reads the profile past the cache and holds only if nobody changed it
meanwhile: a patch made from an older copy could lack the very change.

### SSH keys

`internal/sshkey` holds what the API, the host controller and the
account controller share about an account's key. `Generate` makes an
Ed25519 key in OpenSSH form with the comment `meshi:<namespace>/<name>`;
`Describe` gives the public line and both fingerprints of any key;
`Load` reads the Secret `sshKeyRef` names through the API reader,
refuses one of meshi's own Secrets and those it made for a host
(`ispclient.CheckAccountSecret`),
parses `ssh-privatekey` and returns the signer and its `Info` (public
half, generated or not); `Problem` turns its errors into the fixed
messages of `status.ssh.message`, which hold no key material.
`Generated` is true only when `sshKeyRef` names `<account>-ssh`, the
Secret is one the API made for the account (`ManagedSecret`), and the
annotation says `generated` with that key's fingerprint. The host
controller loads the key for each inspection with `Load`; the API
generates a key on a create or a patch that turns inspection on
without one, and on `POST .../ssh-key`, and answers with `Describe` of
the key it wrote. Its other answers take `status.ssh`, with the line
and both fingerprints worked out again (`Describe`) from the one key in
its `publicKey`, so they always belong to the line the UI copies; a
`publicKey` that is not exactly one key gives null. They also give null
for a generated key the account no longer names (`sshKeyRef` is not
`<account>-ssh`, or the annotation does not say `generated` with its
fingerprint), until the account controller has read the key again, so
the UI never goes back to a generated key before. A request that writes
a key into `<account>-ssh` keeps the Secret's `resourceVersion` after
its write, and its patch of the account reads the Secret again on every
attempt: when another write landed meanwhile, the patch changes nothing
and the answer is `409`, so the annotation names the key the Secret
holds.

### Adding an account

`POST /api/v1/accounts` writes the Secrets first and then the account, so that
no account is there without its credentials
(`internal/apiserver/accounts_add.go`). When the account is refused, the Secrets
are deleted again. But an error does not always say that nothing was written:
the API server, or the database, may have stored the account and then failed, or
its answer got lost (`inprocess.MayBeStored`). The Secrets may then hold the
only copy of a key. So the handler looks first, past the cache and for up to ten
seconds:

| The account | The Secrets | The answer |
|---|---|---|
| is there, as sent | stay, and get their owner | `201` |
| is not there | are deleted | the error; `503` where the database gave no answer |
| of that name is another one | are deleted, but one that the other account names | `409` |
| cannot be read either | stay | `503`, which names them |

A database may still be busy with a write that got no answer, and a read does
not show it. So the look begins with a dry run of a write, which waits for the
one before it. An API server has nothing like that: an account that it stores
only after the look is there without its Secrets.

When an account that is there cannot be made the owner of its Secrets, the
account is deleted again, and the Secrets only once it is gone. An account that
the handler only found there stays, with its Secrets: somebody else may have
made the same one at the same time.

A Secret whose own write got no answer is not deleted, only named: it may be
somebody else's. A Secret is deleted only as meshi wrote it. What cannot be
deleted is named in the answer and in the log.

### Clusters

`internal/clusters` has the controllers of `MeshiCluster` and `MeshiMachine`,
for the namespaces that `--cluster-namespaces` lists ([Cluster
API](cluster-api.md#7-clusters-on-your-servers)). They do nothing to a server themselves. On a
host they write three things, and the [host
controller](#host-controller-meshihost-reconciler) does the rest: the claim
(`spec.consumerRef`, with the finalizer), the [request for an
install](#installs-for-the-machine-that-claimed-the-host) with the machine configuration
beside it, and the [order to give the host back](#giving-a-claimed-host-back). Besides these
only the condition `ConsumerFound`. What the host says they read, and never write: so either
side can be stopped at any time, and the objects have all that the other one needs.

- **They run beside the manager's controllers, not among them.** Cluster API
  may come after meshi and go before it, and a watch on a kind that is not
  there ends the manager after two minutes. So `clusters.Setup` adds one thing
  to the manager, in the leader: it looks once a minute whether the kinds are
  there, runs the controllers for as long as they are, and says in the log when
  it waits, starts and stops.
- **Each listed namespace has a cache and controllers of its own**
  (`namespace.go`). meshi's rights may be a Role in each, which goes when
  somebody deletes the namespace, and a cache of several namespaces is there
  only once it could read all of them. So before the controllers of a
  namespace start, and once a minute, meshi asks whether it may read what they
  watch. If not, it says so once, stops them, and asks again; the others go on.
  Hosts, accounts and OS profiles come from the manager's cache.
- **Of Cluster API only its types are imported** (`sigs.k8s.io/cluster-api/api`).
  What meshi needs besides them, such as the `Machine` that owns a
  `MeshiMachine`, is in `clusterapi.go`. An owner counts only with the UID that
  the owner reference has. One question goes further: Cluster API links nothing
  of a `Cluster` that is paused, so whether a pause holds is also read from the
  `Cluster` or `Machine` that names the object.
- **The order of a machine's questions** is that of its life: Cluster API, the
  bootstrap data, the control plane, the machine configuration and the profile,
  the host. Nothing takes a server while something else is missing. The same questions
  are asked before each install.
- **The Secret with the machine configuration** is read by its name, past the
  cache, never listed and never watched; so a machine that waits for it looks
  once a minute. What is said about the file goes through
  `machineconfig.Words`: keys and line numbers, no value.
- **What is wrong with a `MeshiOSProfile`** of the inventory is not repeated:
  ump's words quote it, and who reads a machine may not see the inventory. Those
  about a published profile are repeated.
- **Whether ump's storage has the profile's version of Talos**, and an installer
  that knows it, says `osprofile.CheckStorage`: first for any server, then for
  the one that is looked at. It keeps the answer as the profiles are kept.
- **The choice of a host** is one function, `inventory.choose`, which writes
  nothing. It takes from the cache what is plainly not free, and judges the
  others past the cache, one by one: the account, whether another host stands
  for the same server (an archived one does not count: nobody can claim it), and
  the disks. There an install's own questions are
  asked before the claim: `DisksFree` alone does not say that anybody looked at
  the disks, that they are free outside the rescue system too, or that a disk
  which the install leaves alone is empty. Each reason has a word that the
  condition counts. People read it who may not see the inventory, so it says
  what kind of obstacle there is, and nothing of a host. What the cached objects can tell
  is asked before anything past the cache, and a host whose disks were not free is not read
  again for a minute unless it changed (`judged`, which all listed namespaces share). Else
  every machine that waits would read all of them once a minute.
- **One look** (`pass` in `machine.go`) brings a machine as far as it goes. Every write has
  the optimistic lock, and nothing goes on from a write that did not go through. The finalizer
  `meshi.zhurko.de/machine` and the annotation with which `clusterctl move` is refused are written
  first of all. Paused machines get one condition and nothing else.
- **A machine's words** name the host and the operation, and never what the host says of
  itself: an error there can have names and serial numbers, and who reads the machine may not
  see the inventory.
- **A namespace taken off the list**: nobody looks after its machines, and
  nothing happens to their servers. At its start the leader writes one line for
  each such namespace that has servers, and takes the condition `ConsumerFound` off their hosts, as
  nobody keeps it up to date.

#### How a machine takes a host

`claim.go` has the one function that writes `spec.consumerRef`, and
`TestWhoWritesTheClaim` looks that no other one does.

- **Right before the install**, and after all other questions. The claim has the machine's
  kind, namespace, name and UID, and no owner reference: garbage collection must never delete a host.
- **Past the cache**, under a mutex that all listed namespaces share (`claims.take`): the
  machine as it is now; all hosts, for one that names this machine already, as the answer of an
  earlier write may have been lost; then the choice, whose host and disks were just read and
  judged. The write has that `resourceVersion`. So two machines cannot take one host, and a
  hold or an operation that came in between has it fail.
- **The decision about the disks is an object of its own**, and no lock covers two. So after the
  write meshi reads it once more (`stillFree`), and takes the claim back if the disks are not free by
  then: a person may have decided for an install of their own. From the claim on nobody else
  decides. The install looks too: it sends along no decision that is not for everybody, unless
  it was made in the name of this very machine.
- **Never a second host.** The mutex does not reach another process, and for a moment two
  can take themselves for the leader. So whoever wrote a claim looks at all hosts once more
  (`alone`). Of two that claimed for the same machine at least one sees the other's claim, and takes
  its own back: from the host as it is at that moment, as the host's side writes to a host as soon as it
  sees a claim. Nothing was asked of the server by then. If both take theirs back, each waits for a time
  of its own before the next try, or they would do it again and again. Then `status.hostRef` is written,
  and only after that anything is asked of the host. A process that stops before it took a claim back
  leaves a host that is claimed for nothing. That host says so (`ConsumerElsewhere`), and a person gives
  it back.
- **A host may be claimed for an earlier object of the same name** (`earlier`): the UID in the claim
  is another one then. That was this machine before a restore, or a machine that happened to have
  the name. Only the provider ID tells them apart, which meshi alone writes and a backup has. With it
  the machine has its host again. Without it, it waits (`EarlierMachine`), and nothing is written to the
  host, as the other UID is what says all this: until the host was given back, until its install has
  ended, or, where that went through, until a person says which it is. Where nothing was installed the
  machine goes on with the host. It takes no other host meanwhile: an operation has the name of who asked,
  and not the UID, and `alone` finds a double claim by the name.
- **Its own host** (`own`) is the one in its status, or the one with the server of its provider ID. A
  second host that names it, whoever wrote that, is never taken, ordered back, or a reason for the
  machine to go. That host says `ConsumerElsewhere`.
- **A machine that had a host gets no other one**, also where its status was lost: a host
  that names it, and a `spec.providerID`, say that it had one. One with a provider ID that
  no host bears out takes nothing (`ForeignProviderID`): whoever may write a `MeshiMachine` could name any
  server there.

#### How a machine is installed

`install.go`. The request is that of a person's install, with `machine:<namespace>/<name>`
as `requestedBy`.

- **An attempt is counted before it is asked for**: `status.install` has the number and the
  operation's ID, `machine-<UID>-<n>`. So no ID is used twice, and a meshi that stops between the
  two writes loses an attempt and asks for nothing twice. The request goes before the
  Secret with the machine configuration, which belongs to it. The install waits a minute for that, and
  the next look stores it where it is missing.
- **How an attempt ended** is read from the host. A refresh may take the place of
  `status.lastOperation` right after the end, so `status.installs` counts as well: it has the
  installs that went through. One that is in neither counts as failed.
- **Three attempts on the same server**, the next ones after 1 and 5 minutes. Another server
  is no better answer: where the template is wrong, each would be written over in turn.
- **What only a person can change is no attempt** (`HostRefuses`). Before each one meshi asks what
  the host's side would refuse, and waits. So maintenance, a paused account or a Secret of that
  name do not use the attempts up, and neither does a decision about the disks that holds no more.
- **The decision** is sent along by its hash (`decisionFor`), at each attempt the one that is on the
  `MeshiHostDisks` then. That of the [account's rule](#new-servers) becomes the machine's own as the first
  attempt starts, with the same hash.

#### What Cluster API is told

`report.go`. The provider ID is in the `spec`, and the rest in the `status`, which are two
writes. The provider ID goes first: Cluster API reads it once `provisioned` is there. Where
meshi stops in between, the next look finds the install on the host and writes the rest. The
address is the server's main public one and no other: a further one may be the endpoint of the
cluster, and what talks to a machine would reach another server there.

After that nothing of a machine changes but `Ready`, which says what meshi sees of its host.

#### When a machine goes

`goes.go`. Cluster API keeps a `Machine` until its infrastructure is gone. So as long as the
server is the cluster's, the `Machine` is there, and an object that has disappeared was torn away or is missing
after a restore. That is never a permission to erase. The one that is: the `Machine`, found by its
UID and past the cache, is being deleted, its `Cluster` is there, and its condition `Deleting` says that it
waits for the infrastructure, which comes after the drain, the volumes and every hook. Everything else
waits for a person, and the condition has the command.

- **Kubernetes deletes too.** Its garbage collection deletes an object whose `ownerReferences` name
  nothing that is there, by the UID. After a restore that is every `Machine` that came back with its old
  references, and Cluster API then does with it what it does with any other. So before an order meshi asks
  for the owners of the `Machine` (`orphaned`). A `MachineSet`, a control plane and the `Cluster` stay until
  their machines are gone: where a person deleted one of them it is still there. One owner that is there,
  by its UID, is enough, and a `Machine` without any owner is a person's. That takes the right to read
  `machinedeployments`, `machinesets` and `taloscontrolplanes` by name. Where an owner is of a kind that
  meshi may not read, nothing is ordered.
- **An owner that is being deleted too proves nothing.** Kubernetes deletes a `MachineSet` in the same
  way, its finalizer keeps it, and it has its machines deleted. So meshi asks for the owners of each such
  owner as well, up to one that is not being deleted (`unwanted`). An owner that is younger than the deletion
  does not count: somebody made it again and wrote its UID into an object that was going already.
- **A control plane that goes without its `Cluster`** orders nothing either (`controlPlaneAlone`). It has all
  control plane machines of its cluster deleted, whoever owns them, and its `ownerReferences` do not say for
  long that Kubernetes deleted it: Cluster API writes the UID that the `Cluster` has now into them, also
  during the deletion. So whoever wants a control plane to go deletes the `Cluster`, or gives its servers back by hand.
- **With a namespace everything in it goes**, the `Cluster` too, and nobody said of a server that it
  may. So meshi reads the namespace, which takes the right `get` on `namespaces`. Where it is being
  deleted, only what was deleted before it is an order (`withNamespace`): the `Cluster`, the `Machine`, or an
  owner between them. The `Cluster` counts for all of its machines, as most of them are deleted only
  after that. It goes by `deletionTimestamp`, in whole seconds, and the same second is not before. Kubernetes
  begins with the contents 5 seconds after the namespace was deleted, so clocks of several API servers
  that are a little apart make no order of it. What was deleted first must have been wanted as well: the
  two checks above hold as before, and for `controlPlaneAlone` a `Cluster` that goes with its namespace has not been
  deleted. meshi says so (`NamespaceDeleted`) before it looks how far Cluster API is, as no give-back
  follows after that. Where its rights are a Role in the namespace, Kubernetes deletes that along with the rest, often
  before meshi has said anything, and the chart cannot write it again. Then a person [gives meshi a ClusterRole
  or removes the finalizers](troubleshooting.md#a-namespace-with-clusters-stays-terminating).
- **A namespace that hangs can be forced away**, and what has a finalizer is there again in the next one
  of that name, still being deleted. So what was deleted before its namespace was made orders nothing either.
  The age of an object alone would be too strict: a cluster that was not being deleted yet lives on there, and
  somebody may delete it later. Without the namespace nothing in it can be written: that is an error,
  and not somebody else who was faster (`ofNamespace`).
- **With a CRD everything of its kind goes as well**, in every namespace. So meshi asks the API server which
  kinds it has (`crdsGoing`). Of a kind whose CRD is being deleted nobody can make an object, and the answer
  leaves out the verb `create`: from the deletion of the CRD, before its first object is deleted, until the
  last one is gone. Every account may ask that. To read the CRDs themselves meshi would need a right for
  the whole cluster. It asks for the kinds that the machine hangs on: `Cluster`, `Machine`,
  `MachineSet`, `MachineDeployment`, the control plane that the `Cluster` names, and what else owns the
  `Machine`. Where the CRD of one is going, a person decides (`CRDDeleted`). An error is no answer, and orders nothing. The
  answer has no time in it: so a `Cluster` that somebody deleted before the CRD counts for nothing either. The
  control plane is looked for in the versions that its group has at that moment (`served`): an upgrade of the
  provider may have taken one away, and that deletes no CRD.
- **A CRD that hangs can be forced away too**, and once it is there again so is everything of its kind,
  still being deleted. Nothing tells why then. So a machine says `CRDDeleted` as soon as its `Cluster`, its
  `Machine` or itself is being deleted while a CRD goes, also before Cluster API comes to it. That condition
  is the record: `Ready` stays at it until the host is given back, also where the host object is gone
  meanwhile (`pass.is`). There is no record where meshi did not run, the cluster was paused, or the host was
  not there when the CRD went. Nor is there one of a worker where only the CRD of the `MachineSet`s or the
  `MachineDeployment`s goes and Cluster API does not run: nothing has deleted the `Machine` yet, and meshi
  does not watch those kinds. All of that counts as deleted by somebody later.
- **What may have changed a moment ago is read past the cache** right before the order: a pause, the
  annotation of a move, and `disksOnReturn`. An erase is not taken back.
- The `MeshiMachine` goes at once where it never had a host, and else once `status.giveBack` of
  its host has `stoppedAt`. The erase can take hours and does not hold up a cluster. `status.giveBack`
  stays on the host after the end, so a machine learns of it also where nobody looked meanwhile. It counts
  only for the machine whose claim it was: by the UID, or where that is another one after a restore, by
  the name, for the server that is the machine's, and only if no install under that name began after the
  stop. The age of the object says nothing, as a restored one is younger than what it had. Where the
  host went from the inventory before anybody looked, nobody can tell whether the system was stopped, and a person decides.
- A host whose server could not be installed is given back with `thenHold`, which has the last
  error: free, the next machine would take the same broken server.
- The deletion of a `MeshiCluster` waits for nothing of meshi's. The `MeshiMachine`s have the
  finalizer, and do not need it. A namespace waits for them.

**`ConsumerFound`** (`consumers.go`): once a minute meshi looks whether the machine of each claimed host
is there, first in the cache and then past it. A condition on the host says where it is not, and the
audit log once. Nothing follows from it.

#### After a restore

Objects come back with other UIDs, from Velero without their status, and the hosts of a backup may be
older than their claims. A machine finds its server again like this, and nothing is installed
for it:

- A host that names it, by namespace and name, and has the server of its provider ID is its host. The
  machine is reported as it was, and only then the claim gets the new UID: that it is another one is what
  tells a restored machine from one to which somebody wrote a provider ID. A host object that no sync has
  written to since does not say of which provider it is, and the machine waits for that.
- Where that host was being given back already, the backup is older than the deletion, and the machine is
  not reported: Cluster API would count on a server that is being erased (`GivingBack`). It gets nothing
  else, and goes once somebody deletes its `Machine`.
- A host that names it, where it has no provider ID, may be that of [an earlier machine of its
  name](#how-a-machine-takes-a-host).
- Where none names it, but its status says that it ran, the host with the server of its
  provider ID is claimed for it again (`again`), if nobody has that, no other host stands for the same
  server, and nothing was done with the host since it was made. A hold, an operation, a decision about the
  disks or a second host may pass, and the machine waits for that (`HostDeleted`). Only the hold that an
  install or a give-back left means more than that. A claim that somebody ended
  does not come back: a machine that said `NotClaimed`, or whose host was being given back, claims
  nothing. Its own status is all that is left of that, as the new host object says nothing.
- With the provider ID alone a person decides (`ForeignProviderID`), since anybody can write one.

The host's side has a part in it: a host that was made anew, whose server was claimed, is [not
taken for a new server](#new-servers).

### API server

Described in [api.md](api.md). Runs in every replica (not leader
elected), reads through the manager's cache, writes through the client.
Archiving and restoring write a JSON patch with a `test` of
`metadata.resourceVersion`, with strict field validation: the archive,
the owner reference and the end of the [host's own
login](#a-hosts-own-login) are one write, or none.
To a server the API connects only to read its host key for a login
(`inspect.HostKey`), at the host's own address and four at once at most,
and for [a terminal](#terminals-on-hosts), where they are on; the
controllers do all else.
Every request goes through [the request
pipeline](#the-request-pipeline); every route names the permission it
needs. Serves the UI's files with an SPA fallback and strict security
headers.

### Terminals on hosts

A shell on a server for a signed-in person, over a WebSocket
([what it takes and when it ends](security.md#the-terminal), [the
messages](api.md#a-terminal-on-a-host)). Off by default, and then the route
answers as one that is not there, and the UI has no button for it.

- **The page.** `ui/src/terminal/` has the terminal itself, without React:
  `connection.ts` keeps to the messages (what is typed waits until meshi took the
  last 48 KiB, since a browser sends what it was given after the end too; `shown`
  follows what was drawn), `screen.ts` is the only file that knows xterm.js and
  decides what a server and a paste can do, `shell.ts` has the clocks and asks a
  silent meshi whether it is there (`ping`: a browser shows a page nothing of the
  WebSocket's own signs of life), `pressed.ts` knows whether the button led here,
  and `said.ts` has the words for each end.
  `ui/src/pages/terminal/` asks for what is missing and shows the state. Each
  opening is another object with a connection and a screen of its own, so a key
  never gets into another terminal. The page is in files of the UI of its own,
  which nobody else loads. It takes no event stream: without HTTP/2 a browser has
  six connections to meshi for all its tabs together, and each stream holds one.
  The terminal is in meshi's own page and not in a frame: `frame-ancestors 'none'`
  stays, and keys and pastes go through no second page.
- **Where it is.** `internal/apiserver/terminal.go` has the route, who may, the
  `Origin`, the limit and which server is meshi's own; `terminal_open.go`
  decides whether one opens; `terminal_run.go` carries it until it ends.
  `internal/sshlogin/shell.go` has the login that a terminal takes
  (`ShellOf`), its text that the person confirms (`Text`: user, port and the
  fingerprint of the host key), and the shell. `github.com/coder/websocket`
  speaks the protocol.
- **Not a step of an operation.** It runs in the process that answered, leader or
  not, in the API and beside the operations. It writes two things on the host: the
  annotation `meshi.zhurko.de/terminal-login` with the login that somebody
  confirmed, and a history entry `Terminal`. No operation reads either, and none
  waits for a terminal: a terminal looks every 5 seconds whether one of several
  steps began, and ends.
- **One place that logs in.** The same `inspect.LogIn` as an inspection's, so
  the host key is checked and a password kept out of every error in one place. But
  a terminal takes the one login and the one host key that the person saw
  (`ShellTarget`), and knows no key at first sight.
- **Past the cache.** Right before the login, session, user, bindings and host are
  read from the store itself (`CheckOptions.Live`, `authz.PersonSession`), as an
  informer may not know yet that somebody was signed out. An open terminal looks
  every 5 seconds in the cache and every minute past it, and ends when it cannot
  look twice in a row.
- **One end.** Whatever happens calls `end` with its reason, and the first one
  counts. That ends the context, the connection to the server and the goroutines,
  frees the place in the limit and writes `shell.closed`. It waits for the
  goroutines a few seconds and no longer: `x/crypto/ssh` has one state that closing
  the connection does not end, a rekey that the server never answers while it has
  the library answer it 64 times more. A log line names the server then. When meshi
  stops, the API waits up to 5 seconds for the terminals, so that each end is
  recorded before the audit log goes. A [leader](#the-leader) that has lost the lead
  gives them half a second (`Server.EndTerminals`).
- **Bounds.** Output is read from the server only while less than 512 KiB of it is
  not drawn yet. Beyond that SSH's window lets 2 MiB of text come, but
  `x/crypto/ssh` keeps each packet by itself, and in packets of one byte that was
  over 90 MiB. So `sshlogin.Line` counts the bytes of the connection and reads no
  more of it while 3 MiB came ahead of the reader, or 1 MiB before anybody is logged
  in. `sshlogin.Terminal` opens its own channel and reads every request in it: the
  library's `Session` stops at an exit status that it cannot read, and then the whole
  connection stands still. What is typed waits in at most 256 KiB. One ping every 25
  seconds goes to each side; those to the server do not count as missed while `Line`
  holds back what comes. None of the server's words is in a message, an event or a
  log line.
- **Settings.** `auth.yaml` has them (`terminal`), so a change is live and an open
  terminal sees it. While they are on, `httpauth.Options.Terminals` has `accessProof`
  refuse the changes of access by whoever cannot be asked for a second factor.

### UI

A single-page app: hosts table (search, filters, sort, column choice,
bulk actions), host page (hardware, addresses, provider details,
labels, operations, conditions), accounts (add with the type's fields,
sync now, pause, edit, delete), OS profiles (the published ones, your
own with their checks, a YAML editor), summary cards (hosts by phase, cores,
memory, monthly cost with the hosts without a price). Live through the API's event stream, falling
back to polling. Light and dark theme.

Without sign-in sessions the UI keeps the shared token in
sessionStorage and sends it as a bearer token. With sessions it holds
no credential: the browser sends the session cookie. Only over http it
keeps a second value for a local user's session in sessionStorage
(`src/auth/page.ts`), sends it in `X-Meshi-Page`, and gives it to new tabs
of the same origin over a `BroadcastChannel`
([why](security.md#over-http-the-value-of-the-page)). The ticket of a
[second factor](security.md#a-second-factor-again) is in memory only
(`src/auth/factor.ts`), and new tabs get it in the same way; the client
sends it with every change. A `403 second_factor_required` opens the dialog
that asks for it, and the request goes again after the answer, so that no
page has to know of it. Either way it adds
`X-Meshi-CSRF: 1` to every request. The sign-in page shows the methods
`GET /api/v1/auth/methods` lists (provider buttons, the local user's
steps with TOTP set-up, the token field); the user menu has the
person's sessions, password and two-factor settings; an idle warning
comes two minutes before the idle limit. The administration pages under
`/admin` (users, role bindings, roles, sessions, identity providers,
settings) are for holders of `access.read`; the UI hides what a person
may not do, and the API refuses it anyway.

## The store in SQLite

`internal/sqlstore` keeps meshi's objects in an SQLite file instead of
in Kubernetes. `--database sqlite:<file>` runs meshi on it ([what that
changes](#meshi-on-the-store)); [installation](install.md#without-kubernetes)
is the guide for people. `--database postgres://…` has the same store in a
database on a PostgreSQL server, for several meshis at once: what is different
there stands with each part below, and [how meshi gets
there](#to-a-postgresql-server) in one of its own. The tests run on each store
([testing](#testing)). What comes next is in the
[roadmap](roadmap.md#soon-a-database-instead-of-kubernetes).

meshi's code does not know which store it runs on. It uses the
Kubernetes client for everything it keeps, with its caches, watches,
conflicts and owner references, and goes on doing so. `sqlstore.Open`
opens the file, and `Store.RESTConfig` is a client configuration whose
requests do not leave the process: `internal/inprocess` hands each one
to the store's handler, which answers as a Kubernetes API server would.
There is no port, no API server and no etcd. The one socket is for
[meshi's commands](#the-commands), which do not talk to the store's
handler over it.

### meshi on the store

`internal/manager/database.go` has what `--database` changes:

- `Options.CompleteFlags` gives the addresses and `--tokens-dir` other
  defaults and refuses the flags that mean nothing here (`postgres.go` beside
  it has what is about a server). Without
  `--database` (and `$MESHI_DATABASE`) it changes nothing.
- `OpenDatabase` tries the address of the API first, with the lock of the
  database, as [how people sign in](#how-people-sign-in) depends on it: a start
  that cannot listen leaves no database and no token. Then it opens the store,
  registers its metrics (`meshi_database_*`), decides how people sign in and
  makes what is missing: the database, its key file, and the [shared
  tokens](#the-shared-tokens) where they are that way. `cmd/meshi` prints its
  errors as one line.
  It never asks for a cluster's configuration then: only a start without
  a database does.
- `Database.Run` is the same `Run` as on Kubernetes, on the store's
  client configuration. It adds the readiness check `database`, and the
  message `meshi is ready`, which says where the UI is and how to sign
  in, once both work, the socket takes commands and the first
  administrator's password is there. It tells systemd at the same moment
  ([the service](#the-service)). The database is closed after the manager
  has ended, when nothing writes any more.
- `internal/manager/commands.go` gives the [commands](#the-commands) what
  they work with, in the server and in a process of their own.
- `internal/manager/settings.go` finds the database of the service for
  them.

`/readyz` ([ready](#ready)) fails while the database cannot be read, and
the log has the cause. `/healthz` does not: a restart would not mend it.
When the database fails a request, the store answers `503`, or `500` when the
file or an object in it is damaged or nobody has thought of the cause;
`inprocess.IsFailure` knows both, and also a request whose time was over
before the store answered: writes go one after the other, and one may
wait for long when the file is locked or the disk hangs. The API and the
sign-in then answer `503 unavailable` with a fixed text, and the cause
is in the log only.
With a full disk reads go on and writes fail that way until there is
space again.

### How people sign in

`internal/manager/signin.go` decides it in one place, from the flags and from
a note in the database. A new database begins with people, a password and the
code of an app; `config.BuiltIn` has the settings of that, and
`config.NewBuiltInWatcher` gives them to the sign-in stack in the place of an
`auth.yaml`. [Installation](install.md#sign-in-for-people) has what each flag
does.

- **The note is an object**, the Lease `meshi-sign-in` in meshi's namespace,
  with the annotation `auth.meshi.zhurko.de/sign-in`. So neither the tables
  nor the objects get a new version for it, and no key is needed to read it.
  `sqlstore.Options.First` stores it in the transaction that makes the tables:
  there is no moment in which a database is new and says nothing. An old
  database, one that is moved, brought up to date or put back from a backup,
  has no note, and stays with its tokens.
- **Only `two-factor` and `token` are noted**, and only the first is written
  over the second. A second factor that is off is no property of the
  database: it would come back with a backup that somebody puts back a year
  later. Who takes the flag away gets the safer way.
- **A flag that says so wins**, and a note that a newer meshi has written
  stops a meshi that does not know it, unless a flag says how people sign in.
- **An address in the network** begins with tokens, as `http` does not keep a
  password from it (`Options.place`). In a container, meshi has to listen on
  all addresses, and nobody reaches it before a port is published. Only the
  image knows that it is one, and sets `MESHI_CONTAINER`. The database notes
  the tokens, so they stay when the address changes: at each start without a
  flag the log says so, or nobody would learn of it.
- **An empty `--tokens-dir`** is checked twice. Before the database is open only
  what the flags alone rule out is refused; whether its people have accounts is
  in the note (`settleSignIn`). The commands do not ask.
- **Every port of `127.0.0.1` counts** with these settings: nobody has written
  the address, and a tunnel or a container leads there from another port. The
  value of the page keeps the cookie from other programs there.
- **The first administrator is four writes.** The user has the annotation
  `auth.meshi.zhurko.de/unfinished` from the first to the last. A start that
  finds one that is half made deletes it and begins again
  (`internal/auth/local/unfinished.go`): on SQLite at once, as nobody else has
  the file open, and with replicas or on PostgreSQL after 30 seconds, as another
  one may be making it (`Options.alone`).

### The shared tokens

With SQLite the start makes the token files `admin` and `viewer` beside the
database, where they are the way to sign in and there are none. Several meshis on one database on PostgreSQL need the same tokens.
So the first start makes them in the database there: as the Secret
`meshi-api-tokens` in meshi's own namespace, with the name and the keys that the
chart gives it in a cluster. Of two first starts at once, one makes it. With
`--tokens-dir` they are files there too, which a person brings to each machine.
`meshi token rotate` writes the Secret; one that nobody can open any more gives
way to a new one, with a token for that role alone.

Each meshi reads the Secret (`token.Secret`) every 5 seconds, whether somebody
asks or not. (Files are read when a request needs them.) So a token that is
changed or taken away ends within 5 seconds on all of them. A new one works
within a second: before a meshi says that a token is wrong, it reads the Secret
again, unless it has done so in the last second. A database can be away for a
while, and that says nothing about the tokens:

- The tokens that were read last stay valid, and so do the sessions that were
  made with them.
- A token that is not among them may be a new one. Nobody can tell, so the answer
  is `503 auth_unavailable` and not `401`: no failure is recorded or counted
  against the address.
- A meshi that does not know the tokens answers every token so. That is one that
  has never read them, or one that stood still for 15 seconds or more, as on a
  machine that slept, and then finds the database away: a token may have been
  taken away meanwhile.
- So it is, too, when the database answers, but the Secret cannot be opened: its
  key has not reached the key file here yet, or it is damaged. That can last until
  a person does something. A damaged one keeps no meshi from starting; the log
  says what is wrong.
- Once the Secret can be read again, what it says counts, also that a role has no
  token.

A request waits for the database for 3 seconds at most, and only one at a time
does. When nobody has read them for 10 seconds, all of them wait for the first:
the tokens of then may be out of date.

A database that goes back to an older state brings back the tokens of then. A
token that was replaced or taken away after a backup works again once that backup
is put back, and also when a standby takes over that lacks the last writes. So
somebody has to replace the shared tokens after that. The same goes for passwords
that were changed since then, and sessions that were ended.

A person's activity is stored in the session's record, and a session ends 15
minutes after the last activity. While the database is away nobody can store
any. So on PostgreSQL the time without it (`Store.Absences`) counts as activity,
for every session that had not ended when it began. After less than a minute
without it, a session only goes on for one more minute at least. Otherwise a
network that fails for a moment again and again would keep sessions that nobody
uses. The absolute limit holds all the time.

### What it copies from the API server

- **Custom resources** follow the CRD files in `config/crd/bases`,
  through the API server's own library (`k8s.io/apiextensions-apiserver`):
  unknown fields go, defaults come when an object is written and when it
  is read, and the schema, the CEL rules, the list types and the
  selectable fields hold with the same errors.
- **Writes.** Create, update, JSON patch and merge patch, conflicts by
  `resourceVersion`, the status subresource, `generation`,
  `managedFields` (meshi reads them to tell who changed an object),
  finalizers, preconditions, dry run, strict field validation. The field
  manager is the request's `fieldManager`, or else the name given to
  `RESTConfig`.
- **Reads.** Lists with label and field selectors, and watches that
  begin where a list ended. A list and its `resourceVersion` come from
  one transaction. A watch that begins before what the store still knows
  gets `410 Expired`, and the client lists again.
- **Secrets, Events and Leases** have no CRD. Their few rules are
  written by hand (`builtin.go`). An Event goes an hour after its last
  write.
- **Errors** are Kubernetes statuses, so callers retry, give up or
  report as they do with an API server. They hold no file name, no
  statement and no key; the cause is in the log.

A contract test (`internal/sqlstore/contract`) runs on a real API server
and on the database, and compares what can be tested on both. Tested on the
database only, because they need a changed CRD or a database that has
forgotten something: defaults for what an older version wrote, changes of an
object that a stricter CRD would refuse as a whole, `410 Expired`, and the
end of old Events.

**A new kind needs its CRD file and a new [version of the
objects](#versions), and no other code in the store.** The store reads
every file in `config/crd/bases`.

### What it leaves out

- **No clusters.** Cluster API needs Kubernetes, so the store does not have
  the kinds `MeshiCluster`, `MeshiMachineTemplate` and `MeshiMachine`
  (`notKept` in `kinds.go`), and meshi refuses `--cluster-namespaces`
  there.
- **No namespaces as objects, no users, no RBAC.** An object's namespace
  is a part of its name. Whoever has the store may do everything.
- **No garbage collector.** The dependents of an owner go with it, in
  the same transaction. A write that names an owner that is gone, by
  name or by uid, is refused with `404`: nobody would clean up later. A
  sync whose account is deleted meanwhile ends there, without an error.
- **No history of an object.** A watch delivers the newest state: of
  changes that come faster than it reads, it may deliver only the last.
  It never misses that an object changed or went.
- **Refused**: server-side apply; strategic merge patches of custom
  resources (as the API server does) and of Secrets; lists in parts
  (`continue`; a `limit` is ignored and the list is whole); reading old
  states; deleting in the foreground, or without the dependents.
  Streaming lists (`sendInitialEvents`) are refused as an API server
  without them does, and clients then list.
- **Size.** An object of more than 1.5 MiB is refused with `413`, a
  request of more than 3 MiB too.

### The tables

Every write is one transaction, and the transactions run one after the
other. Each takes the next number of one counter, the revision, which is
the `resourceVersion` of what it wrote. SQL only ever looks at an
object's key and revision; what is in it is the business of the CRDs.

| Table | Holds |
|---|---|
| `meta` | one row: the version of the tables, the version of the objects, the newest revision |
| `objects` | the current state of each object as JSON, with its kind, namespace, name, uid and revision; a Secret's data sealed, in a column of its own |
| `owners` | the owner references, by the owner's uid: what goes with an object |
| `tombstones` | the deletions of the last hour, for the watches |
| `compactions` | per kind, up to which revision the deletions are forgotten: a watch from before gets `410` |

The statements on them are plain SQL, and the rules of the API above them
know nothing of the database. What only one database has is behind one
interface, `dialect` in `internal/sqlstore`: opening it, transactions and
their revisions, the tables and their updates, the write-ahead log, and what
an error means. A test keeps each database's driver to the files of its side.
The side for PostgreSQL has one more table, `commits`,
with a row for each write of the last hour: when a connection breaks while a
write ends, that row says whether it is stored. Several processes can work on
one such database: each write takes a lock first, which gives all of them one
order, and announces itself to the watches of the other processes. The row of
`meta` also says there on which server, and in which copy of the database, the
revisions were counted. When that changes, because a standby has taken over, a
backup was put back or the server was started again, the revisions jump, and
every watch gets `410` and reads its list again. And a meshi that finds that a
newer one has updated the tables stores nothing more, and ends.

Each process there has a copy of [the key file](#the-files). The row of `meta`
names the key that seals, so that all of them seal with the same one, whatever
comes first in the files. A new key comes in two steps. `Store.AddKey` adds it to
the file here, and a person copies the file to the other machines. A meshi that
runs reads the file again by itself. `Store.SwitchKey` then has the new key seal,
and seals every Secret again. It refuses to while a meshi is connected that does
not have the key: each shows the ids of its keys in the name of its sessions. Old
keys stay in the files, so every meshi can read every Secret at any moment.

A second step that is cut off is finished by the next one, on any machine, and
no other key can be added before that. In the first 30 seconds after a restart
of the server, or after another one has taken over, `SwitchKey` refuses: not
every meshi may be connected again. The same holds after a crash of one of the
server's processes, which ends all connections and begins no history. The server
says when that was, as it counts its statistics anew then (`stats_reset`). A
meshi that lacks a key answers `503` for the Secrets under it until its file has
the key, and it is not ready while that is the key that seals.

`meshi database rotate-key` is both steps, one in each run. Which one is due it
reads from the database (`Store.KeyChange`): days may lie between the two, and
another person on another machine may do the second one. A yes counts for the step
that the question was about. When that is another one by then, the command asks
again (`Answer.Asks`). Where meshi cannot write the key file, a person adds the line
and names the key by its id (`Store.UseKey`). It is never guessed: a file may have
old keys, and one that seals although no other machine has it stops all of them.

A key is lost when no file has it any more, which no program can see. So `meshi
database forget-key` refuses all that it can see (`sqlstore.LostOnServer`): a file
here with the key, also where a symbolic link leads, and also in a line where meshi
does not read it, such as behind a `#`; and any process that is connected, as that one
needed the key to start. One that is cut off from the server is not connected. When it
led, the Lease has its name, as only a process that stops in order hands that back: so
nothing is given up before the Lease ends, and after that the question names the
machine. The rest is one transaction with the lock of the writes and the one of the
starts (`ForgetKeyOnServer`): the Secrets go, the objects that name them change, and
the new key seals. The new key file is on the disk before the end of the transaction.
When that end does not come, the file is left, with a key that the database does not
know. So a comment in the file says for which lost key it was made, and the next run
takes the key from there. Without it such a file would look like that of another
database, and be refused.

The comment of the package (`doc.go`) says what a second process sees, and when,
and what nobody notices.

### To a PostgreSQL server

- **The URL** (`sqlstore.ParsePostgres`) has a parser of its own, which knows four
  parameters. A password may have any character in it, and somebody forgets to
  write one with a `%`. So whatever is wrong, the error quotes nothing of the
  URL, and names a parameter only when it is one that PostgreSQL's clients know.
  Neither the driver's parser nor that of Go sees the text: their errors quote it.
  From then on a database is `postgres://user@host:port/database` everywhere.
- **Nothing from elsewhere.** The driver would take its settings from the `PG*`
  variables, a service file and `~/.pgpass` as well. A forgotten
  `PGSSLMODE=disable` would turn TLS off without a word. So meshi gives it a value
  for each of them (`neutral`).
- **TLS is checked, or somebody has written that it is not.** `allow` and
  `prefer` go on without when the other side says that it has none, and are
  refused. For the way inside one machine there is none by default. `require` and
  `disable` get a WARNING at each start, and what the other side can ask of the
  password there is only SCRAM (`Postgres.authentication`). It has to ask: a
  server that lets meshi in without a question, although meshi has a password, has
  not shown that it knows it, and may be anybody's. `verify-ca` needs a CA of the
  person's own, as anybody can have a certificate from the others.
- **The password file** is read for each new connection, and a connection lives 30
  minutes at most, so a new password needs no restart. The CA's file is read once.
- **A start waits for the server** (`openWaiting`), 60 seconds, when it does not
  answer, refuses the password, or has no such database: the machine may start at
  the same moment, or somebody is about to mend it. `sqlstore.MayPass` tells that
  from what stays wrong, such as foreign tables or no key file, which ends the
  start at once. One round is longer than a tenth of the time in which systemd
  counts ten starts. So the service goes on trying for as long as it takes.
- **What is noted at the first start is in the transaction of the tables**
  (`Options.First`): how people sign in. Of several first starts at once, one
  makes the tables, and the others open them.
- **An empty database beside a key file that was there** opens, with a WARNING.
  Tools that set machines up bring the key first, so it cannot be refused; but
  most often a person has written another name into the URL.
- **The commands** ([below](#the-commands)) open the database by themselves, beside
  the meshis that run, with `Options.AsItIs`: it makes and changes no tables. root
  becomes the owner of the key file before it opens anything (`become`): group
  first, then user. So neither a file nor a connection is root's.
- **A check** (`sqlstore.CheckPostgres`) is one connection that names itself
  `meshi-check`, so that nobody takes it for a meshi. It goes to a standby too, to
  say that it is one. It reads each row and opens each Secret in one state of the
  database, and looks at what the server has set for the safety of writes, at the
  role's rights and at who is connected.
- **Backup and restore are PostgreSQL's.** `pg_dump` is not in the image, and has
  to fit the server. The commands print the lines, in an order in which nothing is
  lost when one of them fails: the backup goes into a new database, which gets the
  name at the end. `packaging/test/postgres.sh` runs the lines of the guide.

### The leader

Several meshis on one PostgreSQL database all answer the API and the UI and sign
people in. What must be done once is for one of them, the leader: the
controllers, with the loop that looks at the servers that wait, and what else
writes by itself (the clean-up of sessions, the rotation of the keyring, the
inactivity check, the access summary, the record of external changes). On
Kubernetes, `--leader-elect` turns on controller-runtime's leader election for
that. On PostgreSQL there is one in any case: for the Lease `meshi.zhurko.de` in
the namespace `meshi` of the database, where `kubectl` does not see it. The two
flags are refused there. On SQLite one process has the file, and there is no
election.

An election does not keep two leaders apart. A process that was frozen, or cut
off from the network, goes on for a while after another one has taken the lead.
A reboot that both of them ask for happens twice. So `internal/leader` adds four
things to the election:

- **The fence.** What the leader writes says who it is: the machine's name and
  an ID that is new after each start. The store reads the Lease in the
  transaction of the write, behind the lock that every write takes. When the
  Lease names another one, nothing is stored. As the record of a reboot comes
  before the reboot (`startSteps`, `record`), there is none without it.
  `leadingManager` in `internal/manager` gives this to all that is added to the
  manager for the leader only, and to the events of the controllers. So a new
  controller has it without anybody thinking of it.
- **The lock around the Lease.** Who has led, and reads another holder in it,
  ends.
- **The watchdog.** The leader ends 75 seconds after the start of the last
  renewal that succeeded, by its clock or by the time that it ran, whichever is
  longer: on many systems the second stands still while a machine sleeps. Each
  request to an ISP asks first whether the process still leads
  (`internal/ispclient`), and so does each connection to a server and whatever is
  sent over it (`leadingDialer`).
- **The Lease goes back last.** A leader that stops gives it back when all its
  controllers have ended, with a write that the fence checks too. One that has
  lost the lead gives nothing back.

A process ends here without an orderly stop, which would go on writing and
calling for up to half a minute. It logs one line, ends its [terminals on
hosts](#terminals-on-hosts), writes the counts that the audit log still had and
`audit.stopping`, waits a second at most for all of it, and
exits with 1. The service, or Kubernetes, starts it again. What such an end can
lose: the answers that the API had not sent, whose writes are stored or not; the
audit line of a write that was stored in that very moment; the end of a terminal
whose page or server held it for longer than half a second; and Kubernetes events
that were not stored yet.

One thing nobody can take back: a request to an ISP, or a command on a server,
that was on its way when the process froze. It counts as sent, for its record
came first. A virtual machine that is paused, or put back with its memory, is a
little worse: both of its clocks have stood still. Its meshi learns of the new
leader when it asks the database again, 5 seconds later at most, and until then
it may finish the step that it was in. The next step needs a record, which the
database refuses.

A renewal comes every 5 seconds, and the Lease is over 90 seconds after the last
one:

| What happens | What follows |
|---|---|
| the leader stops, as for an update | another one leads within 11 seconds |
| ... for an update that changes the tables, or the format of the objects | another one leads after 85 to 112 seconds, as after a crash. The newer meshi updates the database when it starts, and from then on the older leader can write nothing: it ends, and cannot give the Lease back |
| the leader crashes, or its machine | another one leads after 85 to 112 seconds |
| the only meshi crashes and starts again | the API and the UI work at once, the controllers after 90 to 101 seconds: nobody can tell that the one before is gone |
| the database is away for a minute | the leader stays |
| ... for longer | the leader ends, starts again and waits for the database. The others go on |
| the leader is cut off, or stands still | it ends after 75 seconds, or as soon as it runs again. Another one leads 90 seconds after its last renewal, or later |
| a standby takes over, or a backup is put back | the leader ends when it reaches that database, or after 75 seconds. Another one leads 90 seconds after a meshi first found it, or later, whomever the Lease there names: nobody can tell which changes are missing |
| a meshi stands still in the middle of a write | the others' writes wait for 10 to 30 seconds, until one of them has the database end that connection. The leader stays |
| the database can be read and takes no writes | the leader ends, and nobody leads until it takes them again. Everybody still shows everything |

**The others.** An operation is a request on the host, which the leader sees
through its watch, whichever meshi the person asked. The place in a queue of
moves is counted from the hosts. So nothing has to pass from one process to
another. What each process has for itself is the same as for several replicas on
Kubernetes: its caches, the throttles and the limits for passwords and plans, the
profiles that it has read, the activity of sessions that it wrote last, the open
terminals and their limit, and the metrics. Its `auth.yaml` and its flags are its own
too, unlike there: a meshi that turns terminals on or off says in its log that the
others need the same. A meshi waits only for its own cache after a write ([reads after
writes](#reads-after-writes)); another one has it some milliseconds later, and
after 5 seconds at most. The host key of a server is read by the meshi that is
asked for it, as it changes nothing.

Each process also reads [the key file](#the-files) and [the shared
tokens](#the-shared-tokens) for itself, and deletes old versions of the store.
Adding a key and switching to it are a person's steps: any process may do them, one
at a time, and they do not have the fence. A leader whose key file lacks the key
that seals keeps the lead, but it is not ready, and it stores no Secret: no key of
an account, no credentials of a cluster, no new keyring for sessions. What needs one
is tried again, until the file has the key.

The leader has some things in memory that the next one has to find out again:

- which moves it has started, which it takes from the hosts;
- since when the cleanup of an operation runs, which starts anew;
- which servers it has seen wait in the rescue system. It looks at all of them right
  after it began. Until then it [moves none back](#back-after-a-restart), and a move
  back that had waited for its turn ends: `meshi has not seen it wait there since it
  started`;
- which [new servers](#new-servers) it has seen come, and what they proved. One that waits
  for its turn, or is proving that nobody uses it, is left to a person: `meshi started
  anew, or the account was changed, since it came`. One that was asked to shut down
  already is moved on to where it is ready;
- which sessions its clean-up has found ended. It keeps the record of some of them [for 5
  minutes](#sessions-across-replicas), which begin anew. Nobody can use such a session;
- for how long the database was away (`Store.Absences`). A leader that ended for that
  reason knows nothing of it, and may end sessions as idle. Then people sign in again.

### After a failover

A standby that takes the place of the database, or a backup that is put back, may
lack the last changes. The request for a reboot can be there, and that the server
was restarted can be gone. The next leader would restart it once more. The
database keeps when it lost changes (`lost_at` in the row of `meta`). A leader
that sees a new time there ends. The Lease there can be an old one too, or
nobody's, while the leader from before does not reach that database and goes on:
so the next one waits for the 90 seconds of a Lease after that time. It logs an
error for each try meanwhile. It does not trust the records of the
operations that were asked for before that time, or up to a minute after it, as
the clocks of two machines differ (`internal/controller/lost.go`):

- **An action of one step** that must not run twice, such as a reboot, ends
  Failed: `interrupted: the database lost its last changes at 14:03 UTC; the
  reboot may have reached the provider before that: check the server and ask
  again if it is still needed`. The actions that may run again do. `power-on`,
  `power-off` and `power-off-hard` are not among them here: somebody may have
  switched the server the other way since, and where Robot does not know a
  server's power, a second `power-on` presses the button of one that runs. If the
  server waited in the rescue system, the host says from then on that it may have
  left that, until somebody checks again.
- **A move into the rescue system** goes into its cleanup, which first looks at
  the server. The record may be older than what happened, so meshi sends nothing
  that would cut off a system that runs. It disarms the rescue system that the
  record says the move had armed, and apart from that it sends only two things:
  the way back, where the server shows the very start of the rescue system that the
  record knows, and a start, where the server ran before and the provider says for
  five minutes that it is off. Everything else stays as it is, and the message of
  the operation says what that is. A server that is left in a rescue system or off
  also says so in `status.waiting`, or shows as off.
- **A rescue system that is armed, and not in the record**, may be somebody
  else's, or the move's own from the lost changes: the provider does not say whose
  it is. meshi leaves it, and the message says so. Only before it starts a server
  that is off it disarms any, as the server would not start from its disks.
- **A move of which no record says that it began** may have begun in the lost
  changes, or not. It goes through the same cleanup. But a server that is off is
  not started where the request is older than a move with its cleanup can take, or
  where the account is paused, so that nobody tells meshi of its servers' power:
  somebody else may have switched it off. A move that meshi asked for by itself
  starts no server that is off either. One back counts as one of the three that it may
  begin within 24 hours.
- **An install** sends nothing, but for the disarming of its own rescue system and
  the start of a server whose system had answered since. The host stays held, and
  counts as half-written, for the installer may have run. Where an install before
  it had left the disks half-written, it disarms only after five minutes: the
  server may still be on its way into that rescue system.
  `status.written` names it too (`writeLost`), so that a look which found empty disks
  counts no more once somebody released the host. It says what the installer was to
  write to, where a record has that: the next install with the same decision needs it.
  For one that keeps the data it is written only then. Without it that next one finds
  other disks than somebody decided about, and writes nothing.
- **An install on a server that waited in the ISP's rescue system** may have done
  nothing yet but to make the disks read-only there, whether a record says so or not.
  ump's entry script may still be downloading. So meshi looks for five minutes
  whether the server leaves that system. If it still shows the host key of that very
  start then, the installer has not run: each way to it leaves that system. meshi has
  the disks written to again (`lostRelease`, tried for 15 minutes) and gives back the
  hold and what an earlier install wrote to, and the host says of the server what it
  said before. If that does not work, the message says that the disks may be read-only
  until the server restarts. In any other system the install ends like the one above.
  But where its record has it at the installer, and ump's rescue system that it had
  started runs still, the next install that keeps the data goes on there.
- **An operation that began, and must have ended long before**, as with a backup
  from yesterday, ends at once, and nothing is sent.

**A request that somebody withdraws** before the next leader has seen it would take all
of this with it. The API and the UI show it as one that waits, while the server may be
off, or half-written. The same holds for a move back of meshi's own, whose place another
request takes. So:

- Where the host has a record that the operation waits, that record is enough. The
  request can go, and the next leader ends the operation as above all the same
  (`lostWithdrawn`). Another request runs after that.
- Where the host has no record of it, the request stays until the leader has begun with
  it. The API answers with 409: `the database lost its last changes, and the reboot may
  have begun before that: meshi finds out how the server is, so wait for that, and try
  again if there is still a reason to`. The store decides that in the transaction of the
  write (`inprocess.UnlessLost`), so that a loss right before it counts too. It has read
  the row of `meta` there already, and the write has no statement more.

An action that runs again after a loss can be withdrawn as ever.

A request that is lost altogether is gone: nobody can tell that it was there. The
person who asked sees no operation at the host. If it was an install that had made the
disks read-only in the rescue system that the server waits in, the next leader has them
written to again when it first looks at the server (`freeDisks`).

**What a host says of a server that waits** must hold after a loss too, above all
`clean`, by which [an install that keeps the data](#keeping-the-data-from-there) starts
there:

- As soon as the cleanup of a lost operation begins, the host says `NotThere`, and
  `clean` is gone. Both come back only where the server is still in the start of the
  rescue system that it waited in.
- What the loop had found can be lost without any operation, such as a server that had
  restarted and runs its own system. The host then says again that it waits, and that
  nothing ran from its disks. The next leader looks at every server that waits right
  after it began, which is 90 seconds after the loss at the earliest, and corrects it.
- An install that is asked for before that look does not go by the host alone. It
  compares the host key of the rescue system, which is new at each start, when it
  checks, when it looks at the disks, and right before the jump. A server that runs
  its own system is shut down like any that runs.

**What somebody decided** may be lost as well: a claim, a hold, a decision about the
disks, or that the account does not have its servers wait any more. So meshi moves no
server back by itself for 24 hours after a loss (`longAgo`), and the host says why. An
install names the decision that it was asked for with, so none goes by an older one
without a person asking for it. The hosts that somebody changed since the last change
that is there need a look.

**A [new server](#new-servers)** proves by its login that nobody uses it. It cannot prove
that nobody wanted it left alone, or turned the setting off right before the loss. So the
24 hours hold here too, and are decided as a server comes:

- One that comes within them is a person's, also when they are over (`lostTakes`). An
  account that was made after the loss has lost nothing, and takes its new servers.
- Once the account's list is closed, the account says for that time: `the database lost its
  last changes at 14:03 UTC, and with them perhaps that it was not to do so any more; it
  does so again 24 hours after that`. The list itself may be an older one. It goes on from
  there: what is on it is never new, and what is missing comes as one of these servers.
- One that was new before the loss is a person's too, unless its host says that it waits in
  the rescue system. meshi may have begun to move it in the lost changes. So it is with a
  server that the first sync to go through after the loss does not know, or whose host is
  gone (`lostSync`, `leftAnew`). The host says so: `look which system it runs`. It does so
  too where the account has other credentials by then, with which its list begins anew, and
  where it does not have meshi take its new servers: that setting may have been on in the
  lost changes, or until somebody turned it off since. In such an account, too, meshi then
  logs in to that server only once a person has looked at it.
- Something else may end first that such a server is a new one: with a backup from
  yesterday its day is over, and somebody may have paused the account, or held the host,
  while no meshi led. That reason alone would not say where the server may be. So the
  controller of the hosts leaves these servers to a person before it does anything else
  with their hosts (`leaveLost`), and so does each sync (`mark`), also of an account that
  has the setting off by now.
- A lost move of a new server goes into its cleanup, as every move does. It is not asked
  for again: the server is a person's.
- An install on a new server that waited may have begun to write in the lost changes.
  Where the server is not in the start of the rescue system any more that it waited in, it is
  no new one from then on (`newNoMore`), and the rule's decision counts for nothing.

**Who can sign in, and what they may do,** is as it was before the lost changes too: the
users with their passwords and apps, the sessions, the role bindings, the shared tokens and
the keyring. Nobody gets a right that they never had. But what took one away is gone, and
meshi cannot tell:

- A user who was deleted or disabled can sign in again. A role that was taken away counts
  again, and so does a shared token that was changed.
- After a changed password or a reset, the old password and the old app work again, and so
  do the sessions that the change had ended. A session that somebody signed out of, or that
  was ended for them, goes on for whoever still has its cookie, up to its limits.
- A recovery code that was used works once more. So does a code of the app, in the minute
  and a half that it is good for. Recovery codes that somebody renewed are the old ones
  again, and the new ones do not work.
- A [keyring that was replaced](authentication.md#rotating-the-keyring), as after a leak, is
  the old one again, with the sessions that this had ended.
- What the database notes of how people sign in is the old word. Where `--sign-in=two-factor`
  had just taken it from the shared tokens to people, a start without the flag goes back to the
  tokens.

Each of these changes has a line in the [audit log](#audit), which is not in the database.
(Only the line of a write in the very moment in which a leader [ended without an orderly
stop](#the-leader) can be missing.) The loss has one too, `database.changes-lost`: from the
one process that began the new history, a meshi or a command, once that is stored
(`sqlstore.Options.Lost`). When the answer to that COMMIT is missing, the next look finds
out. Only a process that dies in between leaves no line, and `meshi database check` still
says when it was. So whoever runs meshi goes through its last
lines from before the loss, and does them again: `keyring.replaced`, `auth.token.rotated`
and `auth.tokens.changed`, `user.deleted`, `user.disabled`, `binding.deleted`,
`binding.updated`, `auth.password.changed`, `auth.password.reset`, `auth.mfa.enrolled`,
`auth.mfa.reset`, `auth.recovery_codes.renewed` and `session.ended`. After a backup that is
put back that may be many: a new keyring ends every session at once.
The rest needs nobody:

- A step of a sign-in, or its ticket for a new app, names the version of the credentials that
  it goes by. No version comes twice, as the counter jumps with a loss. The credential
  generation of the user does: a password that is reset again after the loss has the number
  of the lost reset. So the step for the code compares the version too, as those for a new
  password and a new app do, and one that goes by lost credentials signs nobody in.
- A lock after too many wrong passwords or codes is gone, and the last wrong ones are not
  counted. Whoever guesses has a few more tries.
- A first administrator whom the loss left half made is made anew, with another one-time
  password (`settleUnfinished`). One who had chosen a password has the one-time password
  again, until that expires.

### The files

- **The database**, with SQLite's write-ahead log beside it. A write is
  on the disk before its caller hears of it (`synchronous=FULL`, and
  `fullfsync`, which macOS needs for it), so a crash loses nothing that
  was acknowledged.
- **The lock** (`<file>.lock`). One process at a time has the database
  open; a second one is refused. The system drops the lock with the
  process, so a crash leaves nothing to clean up. A meshi that starts asks
  for the lock for 5 seconds before it gives up, as a command may have it
  for a moment (`manager.OpenDatabase`).
- **The key file**, outside the database. The data of Secrets is sealed
  with AES-256-GCM, bound to the object's kind, namespace, name and uid.
  The first key in the file seals and all of them open, so a key can be
  replaced (`Store.RotateKey`): put a new one in front, seal everything
  again, and take out what nothing needs any more. Each step leaves a
  key file and a database that belong together, so a process killed
  between them does no harm, and the next rotation clears up. Without a
  key file, the first
  start makes one and says in the log that it needs a backup apart from
  the database: nobody can read the Secrets without it. A key file that
  lacks a key the database needs is refused. A database whose key is lost
  can still be read: everything but the Secrets' data is plain.
  `File.Lost` names what the key had sealed, and says why the key is most
  likely not lost at all when a file has it, or may have it and cannot be
  read, or when the key file is another database's. It looks at each line
  of a key file: one that is damaged takes no other key with it.

All of them are readable and writable for their user only (`0600`),
whatever the umask; from files that others have rights on, meshi takes
those rights away and says so. A file that is not meshi's, named by
mistake, is refused and stays as it is. What is deleted is overwritten
in the database, and the write-ahead log is emptied after it, so a
deleted credential is in none of the files any more. While a long read
of the database is running, such as another program's backup, the log
cannot be emptied; meshi tries again every second until it is, and says
so in its log when that takes long.

`sqlstore.File` is the database as files, for who does not serve objects
from it: it holds the lock, or says that another process does.
`File.Backup` and `File.Check` read, also while a meshi has the database
open: SQLite gives a reader one state of the whole database, whatever is
written meanwhile. The key file is not in that state, and a rotation may
change it in between. So a backup is made again when its key is not the
first one in the key file any more, and a check takes the keys from
before and after its state was fixed. `File.Restore` needs the lock. It
looks at the whole backup and its keys in a copy beside the database,
links the old database to a second name, and then renames the copy into
place, so that there is a whole database under the name at each moment.
`File.ForgetKey` needs the lock too. It keeps a copy of the database as it
is, deletes the Secrets of a lost key in one transaction, together with
what other objects say about them, and makes the new key file last:
killed before the end, there is the old database, or a new one without
Secrets, for which the next start makes a key. When the transaction fails,
the copy goes again, unless the database was an older meshi's and has been
brought up to date before: then only the copy is as it was.

### The commands

`internal/command` has what people do with kubectl on Kubernetes, as
commands of the program, for a meshi with a database only. Each is one
function that gets what it works with (`Env`: a client on the store, the
sign-in's parts, the files' names, the audit log, the clock) and what was
typed (`Call`), and returns an `Answer`. It prints nothing and asks
nothing itself. Two ways lead to it with a database in a file ([with PostgreSQL](#to-a-postgresql-server)
there is neither a lock nor a socket):

- **meshi runs.** The store is open in one process only, and the watches
  and the key live in its memory, so that process does the work.
  `command.Server` listens on the Unix socket `<database>.sock`, and the
  program sends it the `Call` as JSON, one a connection.
- **meshi is stopped.** The program takes the lock, opens the store, and
  calls the same function. It makes no key file: one that is missing has
  another name, and a Secret sealed with a new key would keep meshi from
  starting. Only `database forget-key`, which leaves no other Secret, makes
  one. Only the reading commands, `database backup` and `database
  check`, run in the program also while meshi runs, and `database
  restore` and `database forget-key` are refused then. Beside a running meshi the program makes no
  file there and changes none, not even the lock's: it may be root's, and
  the directory another user's. `database backup` writes its target only.

What the socket keeps to:

- **Its rights are there from the first moment.** It is made in a new
  directory of mode `0700` beside the database, gets `0600` there, and is
  renamed into place. The server also asks the system for the user on the
  other side (Linux and macOS), and the program for the server's. That
  user is the actor in the audit log, whatever name is in the `Call`.
- **The lock comes first.** Only who holds the database's lock replaces a
  socket that a killed meshi has left.
- **Limits.** 2 MiB for a request, 10 seconds to send it, a minute for a
  command, 8 connections, and one command at a time. When the program
  ends, its command ends too, but not in the middle of a change: from its
  first write on, a command does not look at that any more.
- **One version.** A request that the running meshi does not know whole,
  with a field more for example, is refused: the program and the server
  are one binary, except after an update without a new start. The answer
  has the server's version, so that the program can name both.
- **Without a socket meshi runs as well.** A system takes a socket's name
  of 103 bytes (macOS) or 107 (Linux) at most, and some file systems and
  Windows have none. A short name in another directory would have to be
  found by the program and guarded too. So meshi logs a WARNING, and its
  commands work while it is stopped.

A command that cannot be undone returns a question instead of doing
anything. The program puts it to the person at a terminal and sends the
call again with `Yes`; without a terminal it ends there.

A command that nobody has told which database, by `--database` or
`$MESHI_DATABASE`, reads `/etc/meshi/meshi.env`, the environment of the
packaged service (`command.SettingsFile`). It takes the database from
there, and from `MESHI_ARGS` the flags that commands have too: the key
file, the tokens, `auth.yaml` and meshi's namespace. With them it finds
the same files as the service, also while that is stopped. The file is
read as systemd reads it, and nothing in it is run or expanded. The server
does not look at it: a meshi that started on another database than the
one that was typed would be worse than one that asks.

People type a command right after the start, as in `docker compose up -d`
and then `exec`. So it waits where meshi is not ready for it:

- **For the first start.** Where the settings or the variable name the
  database and it is not there, or the token is not, the program looks
  again for 5 seconds. It does not take the lock meanwhile, which the
  starting meshi needs. A name that was typed is an error at once.
- **At a later start** the database is there, and the command can have its
  lock before meshi has. Then the command opens the database itself, as
  beside a stopped meshi, and it is meshi that waits. If it ended instead,
  Docker would start the container again, and the command would end with the
  old one, perhaps in the middle of a change.
- **For the sign-in.** The socket is there before `auth.yaml` is read and
  the first administrator is made. In `command.Server` the commands about
  users wait for both, within the minute that a command has.

**root is refused where it could be led astray.** While meshi is stopped,
root opens the database only when every directory and symbolic link on the
way to it is root's, and nobody else may write in these directories. The
same goes for the way to a token, for the commands that use one. Otherwise
another user could have these names lead to files of root's. A sticky
directory such as `/tmp` may be on the way, as nobody can rename there what
is root's, but it may not be the one that the files are in. With a running
meshi root only asks over the socket, or reads the database, and SQLite
follows no link in the place of one of its files.

### The service

`packaging/meshi.service` runs meshi for the packages, and
`packaging/meshi.env` has its settings.

- **Ready means ready** (`Type=notify`). `internal/sdnotify` sends
  `READY=1` to the socket in `$NOTIFY_SOCKET` when the log says `meshi is
  ready`, and `STOPPING=1` when meshi stops. So `systemctl start` returns
  when the one-time password is there and the commands work. The address of the
  metrics is tried before anything starts: the manager binds it beside the
  rest, and a port that is taken would end a meshi that had just said it
  was ready. Without that variable, as in a container or a terminal,
  `internal/sdnotify` does nothing.
- **A start has five minutes** (`TimeoutStartSec`), and not the 90 seconds
  that systemd gives by itself. An update may have to change the whole
  database, in one transaction, and with sign-in sessions a start may wait
  a minute for them. A start that is ended in the middle would begin again
  from nothing, each time.
- **A user of its own**, `meshi`, that stays. A user that systemd makes
  for each start (`DynamicUser=`) would be nobody's the moment meshi is
  stopped, and then nobody could run a command on the database. Whoever is
  that user has everything, so the package does not take over a user
  `meshi` with a shell to sign in with: it stops the installation
  (`packaging/scripts/preinstall.sh`). An upgrade does not look.
- **A start that cannot work ends.** meshi starts again after a crash,
  after 5 seconds. After 10 starts in 2 minutes systemd gives up. The exit
  code does not decide: a panic of Go ends with 2 as a wrong flag does.
- **An older meshi beside a newer one gives up like that**, when the newer one,
  on another machine, has updated a PostgreSQL database. It was meant to run. So
  the update of its package starts it again, where `/etc/meshi/meshi.env` names
  such a database (`packaging/scripts/postinstall.sh`); any other service that has
  failed stays as it is.
- **The package starts nothing and deletes nothing.** An update restarts
  a meshi that runs. Its removal, also `apt purge`, leaves the database:
  only a person knows whether it is needed.
- **The image is the one for Kubernetes.** It has an empty
  `/var/lib/meshi` that belongs to its user, so that a new volume there
  does as well. `deploy/compose/compose.yaml` adds the rest from outside.

### Versions

The database says which tables and which objects it holds. A meshi that
knows less than that refuses to open it, instead of dropping fields it
does not know; one that knows more brings it up to date when it opens
it, in one transaction, and makes a copy of it first. (On a PostgreSQL server
there is no copy: whoever runs it has backups. The tables have versions of their
own there, and the objects the same ones.)

- **The version of the tables** is the number of migrations
  (`version.go`). Change a table by adding a migration at the end. One
  that a release has run never changes.
- **The version of the objects.** It goes up by one when a CRD changes so
  that an older meshi would drop, misread or leave behind something: a new
  kind (an older meshi would not delete its objects with their owner), a
  new field, a new value of an enum, a wider range, another meaning. A
  description, a narrower rule or a new default needs no new number:
  defaults are applied when an object is read. The first releases did not
  keep to this: v0.1.0-rc.2 to v0.1.0-rc.4 all have objects of version 1,
  and v0.1.0-rc.2 drops the fields that the later two have added.

**The copy** (`update.go`). The packages start a new version on the
database by themselves, and people have to be able to go back. So before
an update there is a copy beside the database,
`<database>.for-<release>-<time>`, named for the newest release that opens
it ([going back](install.md#update-and-go-back)). It is what `database
backup` writes, and `database restore` takes it.

- It is made while the transaction of the update has the lock on writing,
  so it is the database that the update changes. It is whole and on the
  disk under its name before the update is stored.
- When it cannot be made, as on a full disk, there is no update: meshi
  ends, says why, and the older version still opens the database.
- An update that fails takes its copy away again, or a service that is
  started again and again would fill the disk. A killed one leaves the
  database as it was, or the updated one with its copy.
- meshi deletes no copy of an update that went through, and never writes
  over a file.

**One step for each release.** Only what a release has written has to be
told apart, so all changes between two releases share one number. The table
`formats` in `version.go` has a line for each release: the two versions,
the hash of its CRDs, the release before it, and its name. Before them is
the line of these sources. Whether its version is released is in that line:

- **It has no name of a release**: no release has written this version. A
  change of the CRDs sets the hash in it anew. The number goes up only when
  it is still that of the last release, and an older meshi would drop,
  misread or leave behind something after this change.
- **It has a name**: that line stays as it is, and the change puts a new one
  in front of it, with the next number or the same.

`TestObjectVersion` compares the CRDs with the hash of the first line. When
they differ, it fails, says which of these cases it is, and prints the line
to write. A release writes its name into the first line before its tag
([releasing](development.md#releasing)); `TestFormats` fails in the
release's own checks when it is not there.

**When pull requests meet.** Every line is one line of the file, so git
reports a conflict when two pull requests change the CRDs, or when a release
came in between. Whoever resolves it takes the lines of `main`, runs the
test again, and decides for all that has changed since the last release.
Git takes any other resolution too, so the tests look for the wrong ones:

- **The number was decided before a release that came in between.** That
  release has the same number then, and would open the newer database. A
  line names the release that it was decided after, and `TestObjectVersion`
  fails when a newer one has a line.
- **The line of a release has changed, or is lost.** A release writes its
  line into `testdata/releases.txt` as well, which no other change touches.
  `TestFormats` compares the two.
- **Two lines have no name of a release.** `TestObjectVersion` says which
  one is left over.

Two builds of `main` between the same releases have the same number. The
older one opens the database of the newer one, and drops the fields that it
does not know.

**With Kubernetes** there is nothing of this. The CRDs are the cluster's,
and the API server drops what the installed ones lack when an object is
written next. Going back means older CRDs, and what they drop is gone
([CRDs and new fields](install.md#crds-and-new-fields)).

### Reads after writes

meshi reads from a cache that follows the store some milliseconds
behind. A person who was created a moment ago could not sign in yet, and
a session that was ended a moment ago would still be taken. On the store
in SQLite, the manager's client (`internal/manager/settle.go`) therefore
returns from a write only once this process's own cache has it. It waits
for a second at most; the write itself holds in any case. The store's
`resourceVersion`s are numbers that grow with every write, which is what
makes the comparison possible.

With Kubernetes the same race exists, and there the client is
controller-runtime's, unchanged. The watches of an API server are
usually faster than the next request, so it is rare: a page that is
loaded right after a change can show the state before it, a session can
work for a moment after its end, and the first sign-in of a person made
a moment ago can fail; trying again helps. Where a stale cache would
last or let too much through, meshi reads past it: a session the cache
does not have yet ([sessions across
replicas](#sessions-across-replicas)), and the user once the password is
right.

## Authentication

Who may use the API and the UI, and what they may do. People's view of
it: [authentication](authentication.md); what protects it:
[security](security.md). With `publicURL` in `auth.yaml` people sign in as
themselves; the chart writes that file for a [new
release](helm.md#how-people-sign-in). On Kubernetes without `--auth-config`,
as in a release from before, there are only the two shared tokens, and none
of the machinery below runs: no cookie, no informer of the auth kinds, no
object. On a database [the settings can be built in](#how-people-sign-in).

### Packages

| Package | Holds |
|---|---|
| `internal/auth/authz` | the principal (`user:<name>`, `token:<role>`, `proxy:<name>`, `anonymous`), the permissions and the four roles, grants per namespace, the rules for changing access, the `BindingAuthorizer` |
| `internal/auth/token` | the shared tokens from their files or from [the database](#the-shared-tokens) (SHA-256 only, at least 32 characters, or a `sha256:` verifier), bearer token checks, the throttle per client address |
| `internal/auth/config` | `auth.yaml` (kind `AuthConfig`): loading, validation, provider presets, the floors of the password policy; reread every 10 seconds |
| `internal/auth/keyring` | the keyring of at most three keys, HKDF subkeys per purpose, the rotation |
| `internal/auth/session` | `MeshiSession` records, the session cookie, the checks on every request, activity, the sealed login and step cookies, the clean-up |
| `internal/auth/httpauth` | the sign-in and administration endpoints, and the authenticator (bearer token or session cookie) |
| `internal/auth/idp` (`oidc`, `github`) | identity providers: discovery, the authorization code flow with PKCE, token checks, restrictions; fakes in `oidctest` and `githubtest` |
| `internal/auth/local` (`password`, `totp`, `recovery`) | local users: the sign-in steps, hashes, TOTP, recovery codes, lockout, resets, the bootstrap password, the inactivity check |
| `internal/auth/audit` | the audit log |
| `internal/auth/ratelimit` | sliding windows and token buckets in memory |
| `internal/auth/controllers` | the leader's runnables: the access summary of users, `auth.external-change` |
| `internal/secrets` | the secret store seam (below) |

`internal/manager` puts them together (`authStack`): with
`--auth-config` in auth mode `token`, everything is built at start, and
nothing runs or writes until `auth.yaml` sets `publicURL`. Then the
stack watches the users, role bindings and sessions in
`--system-namespace` (a cache of that namespace only, whatever
`--watch-namespaces` says), reads or makes the keyring, adds the
leader's runnables, and only then hands `publicURL` on, so that the API
serves sessions once they work. Until then the sign-in and
administration routes answer `404`, except `GET /api/v1/auth/methods`
and `GET /api/v1/session`. Without the auth CRDs the stack logs an
ERROR, keeps to shared tokens and tries again every minute.

### The request pipeline

Every request, on every path, passes in this order:

1. the security headers (CSP, `X-Frame-Options`, `nosniff`,
   `Referrer-Policy`, `no-store` on `/api`, `/auth` and the health
   checks, HSTS on the host of an `https` publicURL);
2. the Host check: `421 misdirected_host` for names not in
   `--allowed-hosts` or publicURL (`/healthz` and `/readyz` excepted);
3. the request's ID and client address (the peer, or the right-most
   address in `X-Forwarded-For` that is not in `--trusted-proxies`);
4. the request log: method, path (never the query), status, principal;
5. recovery from panics;
6. the CSRF checks on unsafe methods: `http.CrossOriginProtection`
   (trusting publicURL's origin), then `X-Meshi-CSRF: 1` unless a bearer
   token is sent in auth mode `token`;
7. the route: public routes run as they are; the others authenticate
   (in auth mode `token` an `Authorization` header is a bearer token and
   the cookie is ignored; otherwise the session cookie on publicURL's
   host; failures count toward the throttle), compute the principal's
   grants from the current bindings, and check the route's permission
   in the namespace (`403` with permission and namespace, or `404` for
   a namespace the person cannot read). Lists are filtered by
   `inventory.read`.

In auth mode `none` step 7 makes every request `admin`'s, named by
`--proxy-user-header` when a trusted proxy sends it.

### Ready

`/readyz` asks whether this process can serve people, and has the same
checks on both ports (`internal/manager/readiness.go`):

- **The probe port** is controller-runtime's. It runs the checks for each
  request, waits for them without a limit, and names those that failed.
- **The API port** is open to anybody, and a load balancer asks there, so
  that the port that people use is the one that is asked. It answers `ok`
  or `not ready`. All who ask within a second share one run of the checks,
  and a caller who goes away does not end it. The request's context has no
  say at all: Go ends it also for a client that has only closed its sending
  side and waits for the answer. After 3 seconds the answer is `not ready`,
  whatever still hangs, and no second run starts beside a run that does.
- **The log** has each change, with the check and its cause. Requests to
  `/readyz` are no errors in it, whatever they got.

The checks ask for reads, not for writes. A replica that cannot write still
shows everything to the shared tokens, and to a sign-in session until it
ends. That is soon: the activity of a session is a write, so a session ends
`sessions.idleTimeout` after the last one that could be stored, and there
is no new one. If the replica said no, a full disk would take the UI and
the API from everybody at once, and from the tokens too. Nor do the checks
ask who leads. A replica that does not lead takes requests as the leader
does, so it is ready too, and says so to systemd ([the
service](#the-service)).

### Sessions across replicas

Every replica serves sign-ins; nothing is kept only in one replica's
memory but the throttles and the activity it wrote last.

- A session is a `MeshiSession` in `--system-namespace` (immutable;
  holds the verifier, the SHA-256 of the cookie's secret, and a MAC over
  name and spec under the keyring). Replicas read sessions from their
  cache. A session made a moment ago on another replica may not be in
  the cache yet: a name under 60 seconds old is read from the API server,
  at most 20 such reads a second per replica (`503 auth_unavailable`
  past it, never `401`).
- Ending a session deletes its record; every replica's cache sees the
  delete within about a second. The leader's clean-up deletes sessions
  past their limits, of users gone, disabled or with changed
  credentials, of a rotated token, or with a retired key. One whose
  user's credentials changed, or that lacks the second factor asked for,
  keeps its record for `EndedKept` (5 minutes) after the clean-up found
  it: it opens nothing, counts nowhere, and lets the page say why.
- Activity goes into the record's status (`lastActivityAt` with its own
  MAC) at most every 30 seconds.
- The keyring is one Secret; replicas reread it every 30 seconds when it
  changed, and at once for a key ID they do not know. A new key is used
  only 90 seconds after it was made.
- The ticket of a second factor (`httpauth/factor.go`) is stored nowhere:
  it is sealed under the keyring, so each replica can check what another
  one gave. The routes that let somebody in or give a right ask for it with
  `accessProof`, last of all, right before they write. `factorWay` is the
  one place that says who can get a ticket and why somebody cannot; these go
  on without one, except people who showed a second factor at a provider
  that is gone from `auth.yaml`. The wrong codes of a session are counted in
  the memory of each replica (`local/factor.go`), and no unlocking ends that.
- Lockout counters and the last TOTP step are in the user's status,
  written with the API server's optimistic concurrency; used recovery
  codes are in the user's Secret, written with check-and-set on its
  version. So a code works once, and a locked user is locked on every
  replica.
- Role bindings: every change builds a new snapshot of bindings
  (`auth.yaml`'s, the bootstrap binding, the `MeshiRoleBinding`s) and
  swaps it in; grants are computed again for every request.
- The first administrator gets two `MeshiRoleBinding`s of their own, and
  the annotation `auth.meshi.zhurko.de/first-administrator` on the user
  says that this is done. Every replica may make them; the one that marks
  the user first decides which they are, and the others remove what they
  made. The implicit bootstrap binding, which goes by the user's UID, holds
  only until a replica's snapshot has the two.

### The secret store seam

Every secret of sign-in is read and written through `internal/secrets`:
the keyring, local users' credentials, the bootstrap and reset
passwords, and the providers' client secrets. A `Ref` names a secret
(`SystemRef` for one people write for meshi, `SystemManagedRef` for one
meshi writes for itself); a `Store` reads (`Head`, `Get`, `Keys`) and
writes (`Create`, `Update`, `Bind`, `Destroy`, `Delete` with
check-and-set on the version); errors carry the operation and location,
never a value. Backends: `kubernetes` (Secrets in `--system-namespace`,
marked with the label `meshi.zhurko.de/system-secret` and the
annotation `meshi.zhurko.de/system-item`; a Secret of such a name
without both marks is neither read nor written) and `memory` for tests.
`secretstest` is the contract every backend passes. The Vault backend,
and ISP credentials through the same seam, come later
([roadmap](roadmap.md#then-secrets-in-vault)).

### Audit

The audit log is always on, in auth mode `none` too: one JSON line per
event on stderr, from a zap logger of its own named `audit` at level
info, so the log flags do not change it. Events, fields and what is
never recorded: [security](security.md#the-audit-log). A write that
fails is counted (`meshi_audit_write_errors_total`), never returned:
meshi goes on serving. Names that match no user are recorded as an
HMAC under the keyring's `audit-name` subkey.

The host controller records how operations ended (`operation.succeeded`,
`operation.failed`, `operation.cancelled`) through the recorder the
manager passes it (`controller.Options.Audit`; a no-op when nil), as
`audit.SystemActor("host-controller")`, with no source or request ID. It
records one exactly when the host's history gets the operation's entry
(`recordOperation`): none for meshi's own successful refreshes and
inspections and its skipped acquisitions, none for an automatic failure
that repeats the one before (`automaticFailure`: any action meshi asked
for itself). The machines' controller records claims and claims without a machine
(`host.claimed`, `host.consumer-gone`) as `audit.SystemActor("cluster-machines")`; what follows a
claim the host controller records.

## Flags (`meshi`)

With `--database`, the default after "with a database" counts. What
begins with a word is [a command](#the-commands), with flags of its own
([reference](reference.md#commands)).

| Flag | Default | |
|---|---|---|
| `--database` | `$MESHI_DATABASE`, else none | `sqlite:<file>` or `postgres://<role>@<host>/<database>`: keep everything in this database, without Kubernetes |
| `--database-password-file` | none | the password for a PostgreSQL server |
| `--database-key-file` | with SQLite: `<file>.key`; with PostgreSQL needed | the key of the secrets in the database |
| `--api-bind-address` | `:8080`; with a database `127.0.0.1:8080` | API and UI |
| `--health-probe-bind-address` | `:8081`; with a database `127.0.0.1:8081` | `/healthz`, `/readyz`; `0` turns off |
| `--metrics-bind-address` | `:8082`; with a database `127.0.0.1:8082` | Prometheus metrics; `0` turns off |
| `--leader-elect` | false | leader election (the Helm chart turns it on); refused with a database |
| `--leader-election-namespace` | | where the lease is; in-cluster: the pod's namespace; refused with a database |
| `--watch-namespaces` | all | comma-separated namespaces to watch |
| `--default-namespace` | `default`, or the first of `--watch-namespaces` | the namespace of meshi's accounts, hosts and OS profiles: new accounts and profiles that name none go there |
| `--cluster-namespaces` | none | comma-separated namespaces whose clusters may take servers of `--default-namespace` ([clusters](#clusters)); none of the inventory's; refused with a database |
| `--multi-namespace` | false | the UI shows namespaces even while accounts, hosts and OS profiles are in one; without it, only once they are in several or `--watch-namespaces` names several |
| `--default-sync-interval` | `15m` | an account's syncInterval when it sets none |
| `--max-concurrent-operations` | `4` | host operation steps that run at once |
| `--max-automatic-operations-per-account` | `2` | hosts of an account meshi acquires by itself at once, at least 1 ([the queue](#the-queue)) |
| `--acquisition-for-new-accounts` | true | accounts created through the API or in the UI that do not say have `spec.acquisition.enabled`, and with an SSH key also `rescue.required`; not those of kubectl or the chart |
| `--ump-storage` | `https://ump.zhurko.de/dl` | base URL of ump's storage, where the published OS profiles are read; `http` or `https`, without an `@` (a user or a password), `?` or `#` |
| `--ump-rescue-version` | `2026.12.16` (`DefaultRescueVersion`) | the version of ump's rescue image an install loads; letters, digits, dots, hyphens and underscores, at most 64; its installer must run detached |
| `--auth-mode` | `token` | `token` or `none` |
| `--sign-in` | what the database has noted; a new one: `two-factor` | `two-factor`, `password` or `token`: [how people sign in](#how-people-sign-in) with a database and without `--auth-config` |
| `--tokens-dir` | `/etc/meshi/tokens`; with SQLite `tokens` beside the database; with PostgreSQL none, as they are in the database | files `admin` and `viewer`; may be empty with `--auth-config`, or where people have accounts: no shared tokens |
| `--auth-config` | | path of `auth.yaml` (publicURL, providers, local users, bindings); none: shared tokens only, or on a database as `--sign-in` says |
| `--allowed-hosts` | | comma-separated host names and addresses the API answers for; others get `421`; none: the check is off (the chart always sets it) |
| `--trusted-proxies` | | comma-separated CIDRs of proxies whose `X-Forwarded-For` names the client's address |
| `--node-addresses` | | comma-separated IP addresses of the machine that the container runs on, and of others whose root can take any role, for [terminals on hosts](#terminals-on-hosts): there they take `hosts.shell` in all namespaces |
| `--proxy-user-header` | | auth mode `none`: the header in which a trusted proxy names the person, for the audit log; gives no role |
| `--system-namespace` | the pod's namespace; with a database `meshi` | meshi's own namespace: users, role bindings, sessions, sign-in Secrets |
| `--ui-dir` | | serve the UI from a directory instead of the embedded files (development) |

Accounts sync two at once (`controller.DefaultMaxConcurrentSyncs`);
there is no flag for it. Version: `internal/version.Version`, stamped
with `-ldflags -X`.

## Testing

- Unit tests next to the code: conversions, names, phase, parsers,
  handlers (controller-runtime's fake client), auth.
- The tests that need a store run on each: envtest (a real
  kube-apiserver and etcd; `make envtest` downloads them with
  setup-envtest), [SQLite](#the-store-in-sqlite), and PostgreSQL, for which
  `MESHI_TEST_POSTGRES` names a server.
  `internal/testenv` starts the one that `MESHI_TEST_STORE` selects, and
  `make test` runs them on all that are there. A test about Kubernetes
  itself skips on a database and says why.
- The store (`internal/sqlstore`): the contract on each store, and on the
  databases alone what only they have: versions, keys, a full disk, a
  damaged row, slow and late watches; on SQLite also the lock, a process
  killed in the middle of its writes or of an update, a database of
  v0.1.0-rc.4, a backup while others write; on PostgreSQL also broken
  connections, a COMMIT without an answer, a crash of the server, several
  first starts at once, several processes that write and watch while one
  of them is killed, stopped or cut off from the network in the middle of a
  write, standbys that take over without the last writes, a backup that is put
  back beneath a running meshi, an older and a newer meshi together, and a new
  key that comes to several processes while they write. In `internal/manager`,
  two meshis share the tokens on it while one of them is without the database
  for a minute, which is longer than its sessions may be idle. Another one starts
  with tokens that it cannot open. And a leak test looks for passwords, keys and
  tokens in all that meshi says when everything fails.
- [The leader](#the-leader) on PostgreSQL (`internal/manager`,
  `failover_test.go`): several meshis as processes of their own, with a fake
  Robot whose server they log in to. The leader is killed, frozen or cut off in
  the middle of a reboot, and killed at every step of a move and of an install;
  the database is away, takes no writes, or loses its place to a standby
  without the last changes. Each time the server is restarted once.
  `internal/controller/lost_test.go` and `lost_waiting_test.go` have the
  database lose the last records of a move, an install and a power action after each
  thing that these do to a server, and compare what the host says with what runs.
  `lost_new_servers_test.go` does so with a new server, also where somebody takes the
  server or its account before the next leader looks, and has the lead end at each
  question that its move asks. In `taken_lost_test.go` another leader takes over such a
  cleanup before each of its writes.
- [Giving a claimed host back](#giving-a-claimed-host-back) (`give_back_*_test.go` in
  `internal/controller`), with ump's `installtest.Machine`, which plays the erase. meshi stops
  after each write and each request, each write meets a conflict and loses its answer once, and
  another meshi takes the operation before each write. One test takes each of the
  three things away that an erase needs, and looks that nothing was written.
- The commands: each one on a stopped meshi and through the socket of a
  running one, in `internal/command`, and again with the real binary in
  `cmd/meshi`, where `database rotate-key` and `database restore` are
  also killed at random moments. On PostgreSQL, `database forget-key` is cut off at
  each message to the server from the beginning of its write on, and
  `program_key_test.go` in `internal/manager` changes the key, and loses it, with
  two meshis as processes of their own.
- The packages and the files for Docker Compose: in containers, with the
  commands of [the installation](install.md#without-kubernetes)
  (`packaging/test.sh`, `deploy/compose/test.sh`).
- Sign-in end to end (`internal/authtest`): the manager as the binary
  builds it, on one store with one to three replicas, against the fake
  OpenID Connect and GitHub providers; sessions across replicas, the
  rules for changing access, and a leak test that seeds secrets through
  every sign-in path and searches logs, audit lines, answers, events and
  objects for them.
- [Clusters](#clusters) (`internal/clusters`): on envtest alone, with the CRDs
  of a release of Cluster API, packed in `testdata`. The tests play Cluster API,
  and meshi runs as a user with the rights of `config/rbac` and no others. One
  compares what it asks for with what the role gives, and neither may be more; another takes Cluster API's
  kinds away while it runs. Most tests of a machine's life call its controller step by step
  (`bench_test.go`), as a user that has meshi's roles and no other right, with a double of the host
  controller (`hostside_test.go`): meshi stops after each write, each write meets a conflict or
  loses its answer, and two controllers look after the same machines. `cluster_machines_test.go` in `internal/controller` has no double: the
  machines' controller beside the real host controller, with the fake Hetzner APIs and
  `installtest.Machine`, from the claim to the next machine on the same server. In `internal/manager` the binary itself starts with
  the flag, first without Cluster API. With the real Cluster API and Talos's
  providers runs `hack/cluster-test.sh` ([tests](development.md#tests)): it types the guide's
  commands into two kind clusters, and shows what no played Cluster API can, such as the
  rights in practice, clusterctl's manifests, the garbage collector of Kubernetes and a
  move that is refused.
- Integration tests with the fake Hetzner APIs: an account syncs, hosts
  appear with hardware, a server that goes is Missing, operations run.
- The rescue system: `installtest.Machine` of ump's library plays a
  server with an SSH server in memory, its disks and its rescue system.
  `fakehetzner` passes a server's arm, resets and power on to the Machine
  a test gives it (`SetMachine`), `Options.Dial` the connections; ump's
  real providers talk to the fake APIs in between. Without a Machine the
  fakes keep what a server runs themselves (`Booted`). The Machine takes
  keys only; the tests of `stay` put an SSH server before it that takes the
  password which the provider gave out.
- UI: Vitest and Testing Library for components; Playwright end to end
  against `hack/devserver` (with `--auth=all`: fake providers and local
  users, in Chromium, Firefox and WebKit).
- Helm: `helm lint`, `helm template` against kubeconform, the rendered
  `auth.yaml` through `hack/authconfig`, and an install into kind.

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

in the file's comment syntax (JSON files have none, nor do generated
files such as the CRDs in `config/crd/bases`; generated Go code gets it
from `hack/boilerplate.go.txt`). Go code is
`gofmt`ed and `go vet` clean; errors say what failed and on what.
