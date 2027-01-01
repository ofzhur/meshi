<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Concepts

meshi keeps an inventory of the servers your ISP accounts hold. This
page explains the model behind it: the kinds of object, who changes
what, when meshi talks to an ISP, when a host is Available, how
operations are asked for and recorded, where hardware facts come from,
and what meshi never does by itself. The tasks are in [ISP
accounts](accounts.md) and [hosts](hosts.md); every field is in the
[resource reference](reference.md).

## Accounts and hosts

meshi has four custom resources for the inventory, all namespaced, in
the API group `infrastructure.cluster.x-k8s.io`, version `v1alpha1`:

| Kind | Short name | One per | Created by | Holds |
|---|---|---|---|---|
| `MeshiAccount` | `macct` | ISP account | you: kubectl, GitOps, the UI or the API | the provider type, the credentials Secret's name, the sync interval, labels for its hosts, SSH inspection settings, whether its hosts are acquired before they are Available |
| `MeshiHost` | `mhost` | server of an account | meshi's sync worker | what the provider says of the server, its hardware, its phase, its last operation; your labels, maintenance flag, description, price and date, and a login of the server's own, where it has one |
| `MeshiHostDisks` | `mdisks` | host whose disks meshi looked at | meshi's host controller | what is on the server's disks, as the last look that went through saw it |
| `MeshiOSProfile` | `mosp` | OS profile of your own | you: the UI, the API, kubectl or GitOps | what a server becomes when its system is installed, as one ump profile in YAML; whether ump takes it |

meshi keeps them in Kubernetes or in a database of its own. On
Kubernetes, `kubectl get mhost` is the inventory, the UI and the [REST
API](api.md) show and change the same objects, and Kubernetes RBAC and
audit logging apply to all of it. [Without
Kubernetes](install.md#without-kubernetes) the same objects are in an
SQLite file or [on a PostgreSQL server](install.md#with-postgresql), and the UI, the API and, for what needs kubectl otherwise,
[meshi's own commands](install.md#commands) are the way to them: what
this page says of kubectl, Secrets and Kubernetes' rights does not apply
there, and everything else does. [Installation](install.md) begins with
the choice between the two.

The OS profiles ump publishes are no objects: meshi reads them from
ump's storage ([OS profiles](profiles.md)). meshi lists and checks
profiles, and installs one on a server when a person asks for it
([installing an operating system](hosts.md#installing-an-operating-system)).

Who may do what through the UI and the API is meshi's own matter. A new
meshi begins with a person, who has a password and a second factor. Where
shared tokens are on, two of them give `admin` or `viewer` in every
namespace, to scripts above all.
With sign-in sessions, people hold the roles `viewer`, `operator` or
`admin` per namespace through role bindings, and `user-admin` manages
who may sign in. Those people, bindings and sessions are custom
resources too (`MeshiUser`, `MeshiRoleBinding`, `MeshiSession`, in the
API group `auth.meshi.zhurko.de`), kept in meshi's own namespace;
[authentication](authentication.md) explains them.

### Accounts

An account is one set of credentials for one provider:

- `hetzner-robot`: a Robot web service user. The account lists the
  dedicated servers of that Robot account.
- `hetzner-cloud`: an API token of one Hetzner Cloud project. The
  account lists the servers of that project; for several projects you
  create one account each.

The credentials are in a Secret in the account's namespace, named by
`spec.credentialsRef`; the account refers to it and never copies it.
meshi reads the Secret at every sync and before every operation, so
new credentials are used from then on. `spec.type` is fixed when the
account is created.
[ISP accounts](accounts.md) explains how to create the credentials, the
Secret and the account.

meshi builds the account's provider with
[ump](https://github.com/ofzhur/ump), the library that talks to the
ISPs, and reports in the account's status:

- condition `Ready`: the credentials were read, the provider was
  built, and the ISP did not refuse the credentials (a listing that
  gets HTTP 401 makes it `False`, reason `AuthenticationFailed`);
- condition `Synced`: the last listing went through;
- `capabilities`: what ump says the provider can do (`inventory`,
  `describe`, `rename`, `rdns`, `power`, `rescue`, `hardware`). meshi
  uses `inventory`, `describe`, `hardware`, `power` and `rdns`
  (reverse DNS).

### Hosts

A host is one server of one account, in the account's namespace. Its
name is the account's name and the server's ID joined by a hyphen:
`robot-main-2345678` is Robot server number 2345678 of the account
`robot-main`, `cloud-main-100001` is Cloud server 100001 of
`cloud-main`. The server's name at the provider (`worker-07`) is in
`status.provider.serverName`; it can change and need not be unique,
while the ID stays the same for the server's life at the provider.

So the object's name is stable and the server's name is what you see
first: the UI titles a host with the server's name, the object's name
under it, and sorts and searches by both; `kubectl get mhost` shows
the server's name right after NAME and selects by it
(`--field-selector status.provider.serverName=worker-07`). A rename at
the ISP shows at the next sync and leaves the object as it is
([host names and server names](hosts.md#host-names-and-server-names)).

The spec is intent, the status is observation:

- `spec.accountRef` and `spec.serverID` say which server the host is.
  The sync worker sets them when it creates the host; they cannot
  change afterwards.
- `spec.maintenance`, `spec.description`, `spec.price`,
  `spec.since` and `spec.archive` are yours. Your price wins over the
  provider's (`status.price`), and your date over the day meshi first
  saw the server (`status.firstSeen`)
  ([your price and your date](hosts.md#your-price-and-your-date)).
  `spec.archive` archives a server you gave up
  ([archiving a host](hosts.md#archiving-a-host)).
- `spec.hold` says that the server is left alone, or runs a system that
  meshi installed, and by whom: no cluster claims it until someone
  releases it, and nothing is installed on a server left alone
  ([held hosts](hosts.md#held-hosts-and-release)). The host controller
  writes it when somebody asks for `hold` or `install`, and removes it
  for `release`.
- `spec.consumerRef` belongs to the machine that [took the
  host](#step-2-hosts-for-clusters), and so does `spec.giveBack`, the order to
  [give the host back](hosts.md#giving-a-claimed-host-back): meshi writes both for a
  `MeshiMachine`, and a person may order the host back too. The host controller
  removes both once that is done.
- `status` is meshi's: what the provider's listing says (server name,
  product, location, provider status, addresses, power, price), the
  hardware, the provider's details, when the server was first and last
  seen, the last operation, the state of the SSH inspection, the record
  of its [acquisition](#acquisition), the conditions `Listed`,
  `Described`, `Inspected` and `Acquired`, the phase, and the host's
  history (`status.history`, the last 100 events of its life).

## The sync worker

The sync worker keeps each account's hosts current. A sync of an
account:

1. Builds the account's provider, or reuses the one it built before if
   neither the account nor its Secret changed. If that fails (the
   Secret is missing, unreadable or lacks a key), the account becomes
   `Ready=False` with a reason and a message naming the problem, and
   `Synced=False` with reason `ProviderNotReady`; the sync stops there.
2. Lists the account's servers through ump. If the listing fails (bad
   credentials, a rate limit, the ISP's API down), the account becomes
   `Synced=False` with a reason (`AuthenticationFailed`, `RateLimited`
   or `ListFailed`) and the error in `status.lastSyncError`, and its
   hosts are left exactly as they are. Refused credentials (HTTP 401)
   make `Ready=False` with reason `AuthenticationFailed` as well.
3. With `spec.inspection.registerKey`, looks at the ISP for the
   account's SSH key and registers its public half when it is not there
   ([the key at the ISP](accounts.md#the-key-at-the-isp)). A failure
   shows in `status.ssh.atISP` and stops nothing: the sync goes on, and
   the next one tries again.
4. For every server in the listing, creates its host if there is none,
   with the system labels, the account's `hostLabels` and an owner
   reference to the account. It then updates the host: its system
   labels and `hostLabels` (a key the account dropped, or whose value
   is no valid label value, is removed), and in its status the
   provider's facts,
   addresses, power, price, `lastSeen` (and `firstSeen` the first
   time), condition `Listed=True`, condition `Acquired` as the
   account's [acquisition](#acquisition) says, and the phase. A host
   whose details were never read gets a `refresh` request, at every sync
   until one goes through, so that the host controller reads its details
   and hardware. With the account's `spec.inspection.auto` set, a host
   may also get an `inspect` request, and with its acquisition on an
   `acquire` request ([below](#requests-meshi-makes-by-itself)). An
   archived host gets its status updated as well, but no owner reference
   and no request.
5. For every host of the account that the listing did not have: sets
   condition `Listed=False` (reason `NotListed`) and phase `Missing`,
   or keeps `Archived`. The host is not deleted.
6. Records the sync in the account's status: `Synced=True` (reason
   `Synced`), `lastSyncTime`, `lastSyncAttempt`, `hosts` (the number
   of servers listed), `capabilities`, `acquisition.enabledSince` (with
   acquisition on), and `observedGeneration`, the generation of the spec
   the sync started from.

A host you delete while its account syncs does not fail the sync; the
next sync creates it again. At most two accounts sync at the same
time.

A sync changes no server. All that it can change at the ISP is the
account's key there, with `registerKey`; else it only reads. Power comes
from the server's status in the listing:
`running` is `on`, `off` is `off`, anything else is `unknown`.

The sync worker records Kubernetes events on the account when a sync
fails (with the condition's reason), when it finds new servers
(`HostsDiscovered`) and when servers are no longer listed
(`HostsMissing`), when it registered the account's key at the ISP
(`KeyRegistered`) or could not (`KeyNotRegistered`), and on each host
that goes missing (`NotListed`).
Archived hosts are left out of `HostsMissing` and get no `NotListed`.
The [resource reference](reference.md#events) lists every event meshi
records.

### When a sync runs

| Trigger | When |
|---|---|
| The schedule | `syncInterval` after the last successful sync: the account's `spec.syncInterval`, or else the manager's default of 15 minutes (`--default-sync-interval`); never more often than once a minute (Kubernetes refuses a shorter `syncInterval`, and meshi treats one stored earlier as a minute) |
| A sync request | at once, when the account's `meshi.zhurko.de/sync-requested` annotation gets a new value, even during the wait after a rate limit |
| A change to the account's spec | at once; resuming a paused account is such a change. A change made while a sync runs starts another sync as soon as that one ends. |
| A failed sync | after a backoff: 10 seconds after the first failure, doubling with each further one, at most the sync interval; 5 minutes after a rate limit (HTTP 429, or Robot's `RATE_LIMIT_EXCEEDED`) |
| A new key, with `spec.inspection.registerKey` | at once after the last sync went through, when the account got a key that no sync has looked for at the ISP yet; after a failed sync, with its next try |
| A paused account | never; the account shows `Synced=False` with reason `Paused` until you resume it |

The account's status keeps when the last sync ran
(`lastSyncAttempt`), so a restart of meshi does not reset the
schedule.

### Sync requests

To sync an account now, give its `meshi.zhurko.de/sync-requested`
annotation a new value. Any value that differs from the last one does;
the current time is a good one:

```console
$ kubectl annotate macct robot-main --overwrite \
    meshi.zhurko.de/sync-requested="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

**Sync now** in the UI and the API's `POST
/api/v1/accounts/{namespace}/{name}/sync` write the same annotation.
`status.lastSyncRequest` records the value the last sync answered, so
you can tell whether your request has been served.

### Rate limits and intervals

Each sync costs requests at the ISP. Hetzner Robot allows 200 requests
an hour per account, and a Robot listing costs one request plus one per
ready server, and one more with `registerKey`: at the default 15
minutes, an account with 40 servers spends 164 requests an hour on
listings alone. Refreshes and power operations spend Robot requests too,
a few each. Give large Robot accounts a longer `syncInterval`; [ISP
accounts](accounts.md#rate-limit-and-sync-interval) has the numbers per
provider.

meshi also runs at most two ISP calls of one account at a time, so a
burst of operations does not use up a limit in a moment. A `refresh`,
power or `set-rdns` operation that the ISP refuses for its rate limit,
or an `acquire` that has to ask the provider for the hardware, does not
fail: it waits 5 minutes and runs again ([operation
states](#operation-states)).

## Phases

A host's phase says where it is in its life in the inventory. meshi
computes it; you change it only through what it is computed from
(`spec.maintenance`, `spec.hold`, `spec.archive`, the host's
[acquisition](#acquisition), the [decision about its
disks](#what-happens-to-the-disks), and the `spec.consumerRef` of a
[machine](#step-2-hosts-for-clusters)).

```mermaid
stateDiagram-v2
  direction LR
  [*] --> Pending: first listed
  Pending --> Available: details read, acquired or accepted, and disks free
  Available --> Pending: ruled out, or left the rescue system
  Pending --> Maintenance: maintenance on
  Available --> Maintenance: maintenance on
  Maintenance --> Available: maintenance off
  Maintenance --> Pending: maintenance off, details never read or not acquired
  Available --> Held: left alone, or install
  Held --> Available: released
  Available --> Claimed: taken by a machine
  Claimed --> Available: given back, disks erased
  Claimed --> Held: given back, disks not erased
  Pending --> Missing: not listed
  Available --> Missing: not listed
  Maintenance --> Missing: not listed
  Claimed --> Missing: not listed
  Missing --> Available: listed again
  Missing --> [*]: deleted
  Available --> Archived: archived
  Missing --> Archived: archived
  Archived --> Available: restored
  Archived --> Missing: restored, not listed
```

Every phase but `Claimed` and `Held` can be archived, and a host that is
`Pending`, `Missing` or in `Maintenance` can be left alone as well; the
diagram shows the usual ones. A restored or released host takes whatever
phase the rest says. "Acquired or accepted" and "ruled out" are for
accounts whose acquisition is on; without it a host is `Available` once
its details were read. "Disks free" is for hosts acquired since meshi
has decisions about the disks: such a host stays `Pending` while there
is something on its disks and nobody decided that it may be erased. Any
host whose data a person decided to keep is `Pending` too, and so is one
whose data an install kept, until somebody frees its disks. "Left the
rescue system" is for accounts that have their hosts [`Available` only in
the rescue system](#available-only-in-the-rescue-system); there a host whose data
is to be kept is `Available` too, while its install can start there.

| Phase | Means | Entered when | Left when |
|---|---|---|---|
| `Pending` | listed, details not read yet; or not acquired yet, on an account whose acquisition is on; or acquired since meshi has decisions, or installed with its data kept, and nobody decided yet what may happen to what is on its disks; or a person decided to keep its data; or the account has its servers wait in the rescue system, and this one does not, or [no install that keeps its data](hosts.md#keep-on-waiting) can start there | the sync worker creates the host; an acquisition a person asked for rules an `Available` host out; an acquisition ends well on a server with something on its disks; a decision is taken back, changes or runs out, or a look finds something on disks that looked empty; a person decides to keep the server's data; a host that is not acquired, or that waits for a decision, comes out of maintenance, is released, listed again or restored; the server left the rescue system that its account wants it in, or the account starts to want that | the first `refresh` succeeded (`status.detailsUpdated` is set) and, with the account's acquisition on, the host is acquired or accepted, or acquisition is turned off, and its disks are free (condition `DisksFree` is `True`) where it waits for that, or the decision to keep its data is taken back; where the account wants the server in the rescue system, it waits there as well; maintenance is turned on, a person leaves the server alone or archives the host, or a listing lacks it |
| `Available` | listed and described, and acquired where the account asks for it; free to be provisioned; where the account asks for it, the server waits in the rescue system, ready for an install | the first refresh succeeded, with acquisition on the host is also acquired or accepted; maintenance is turned off; a person or a consumer releases the host; a missing host is listed again; the host is restored | maintenance is turned on, a person leaves the server alone or archives the host, the host is claimed, an acquisition rules it out, or a listing lacks it; a person decides to keep the server's data; for a host with the gate also: its decision is taken back, changes or runs out, or a look finds something on disks that looked empty |
| `Maintenance` | taken out of provisioning by an operator | you set `spec.maintenance: true`; the host is restored or released | you set it to `false`, a person leaves the server alone or archives the host, or a listing lacks it |
| `Held` | a person left the server alone, and nothing is installed on it; or meshi installs or installed a system on it; or a cluster gave it back, and its disks were not erased, or not all of them. No cluster claims it | somebody asks for `hold` or `install` (`spec.hold` is set); a give-back ends without everything erased; a held host is listed again | somebody releases it (`spec.hold` is removed), or a listing lacks it |
| `Claimed` | a consumer, which is a `MeshiMachine`, holds the host | `spec.consumerRef` is set | the host [was given back](hosts.md#giving-a-claimed-host-back), or somebody took the claim away by hand (`spec.consumerRef` is cleared); or a listing lacks it |
| `Missing` | the account's last successful listing did not have the server | a successful sync does not list it (`Listed=False`); the host is restored | a later sync lists it again, you archive or delete the host |
| `Archived` | a person decommissioned the server; counted nowhere, no operations | `spec.archive` is set | `spec.archive` is removed (restore) |

The phase is the first of these that applies:

1. `Archived` when `spec.archive` is set;
2. `Missing` when condition `Listed` is `False`;
3. `Claimed` when `spec.consumerRef` is set;
4. `Held` when `spec.hold` is set;
5. `Maintenance` when `spec.maintenance` is true;
6. `Pending` when the details were never read, when condition
   `Acquired` is `False`, or when condition `DisksFree` is not `True`
   and `status.disks.gate` is set, or the decision keeps the server's
   data (`status.disks.way` is `keep`); on a host with the condition
   `InRescue`, instead of this about its disks, when that condition is
   `False`, or when the reason of `DisksFree` is none of `Blank`, `Freed`
   and `Decided`;
7. `Available` otherwise.

So a host that is listed again returns to whatever the rest says
(`Maintenance` if you had put it in maintenance, `Held` if the server
was left alone), maintenance on a claimed or held host leaves it
`Claimed` or `Held`, and maintenance on a host that was
never described, or that is not acquired, is `Maintenance`, then
`Pending` again when you turn it off. Only a successful listing makes a
host `Missing`: a sync that fails leaves every host as it was. An upgrade
of meshi changes no phase: only an acquisition that ends after it sets
the gate, or an install that keeps a server's data, and no account has
its servers wait in the rescue system before somebody says so.

meshi writes the phase to `status.phase` whenever it updates the
host's status and whenever the host's spec changes. The API and the UI
compute it from the object when they answer, so right after you change
`spec.maintenance` they can be a moment ahead of `kubectl get`.

### Acquisition

An account can have meshi look at each server before its host is
`Available`: that is the account's acquisition, `spec.acquisition`.
With it on, meshi logs in to a host over SSH, with the
account's inspection settings or with [a login of the server's
own](hosts.md#a-server-with-a-login-of-its-own), reads its hardware and what its disks
say of their health, and compares what it found with what the provider
says the server has. It does so by itself on the servers that come after
acquisition was turned on; on [the servers that were there
before](#servers-that-were-there-before) only when a person asks for it.
The host is `Available` once no check failed, or
once a person accepted it as it is, and its disks look empty or a person
decided that they may be erased ([what happens to the
disks](#what-happens-to-the-disks)). Until then it is `Pending`.

Condition `Acquired` says where a host is, and its message says why:

| Reason | Status | Means |
|---|---|---|
| `NotRequired` | `True` | the account's acquisition is off |
| `Grandfathered` | `True` | the host was `Available` when the account's acquisition was turned on, and counts as acquired |
| `Acquired` | `True` | an acquisition logged in, and no check failed |
| `Overridden` | `True` | a person accepted the host as it is, with a note |
| `Waiting` | `False` | no acquisition has ended yet; the message says what the host waits for |
| `InProgress` | `False` | an acquisition is under way |
| `Failed` | `False` | the last acquisition failed before it could say anything of the server; meshi tries again after an hour, but not on a server that was there before |
| `RuledOut` | `False` | the last acquisition found something wrong: a disk that fails its health check, fewer disks or less memory than the provider names |

With `False` the host is `Pending`, unless it is archived, missing,
claimed, held or in maintenance. An acquisition that ends well on a
server with something on its disks leaves the host `Pending` with the
message of `DisksFree`: `there is something on its disks: decide what
happens to it`.

- Accounts added in the UI or through the API have acquisition on
  unless you say otherwise (`--acquisition-for-new-accounts`). Accounts
  you write yourself, with kubectl or in the chart's values, have it on
  only when their `spec.acquisition` says so, and so have those from
  before meshi had acquisitions.
- Turning it on takes nothing away: a host that is `Available` at that
  moment stays so, unless the account is to have its servers [wait in the
  rescue system](#available-only-in-the-rescue-system) as well. Every
  other host of the account waits for its acquisition: a claimed one until
  the cluster gives it back, a held one until it is released, one in
  maintenance until it is out of it.
- Turning it off makes the hosts that waited, failed or were ruled out
  `Available`. The records of the acquisitions stay.
- An acquisition takes a host out of `Available` only when a person asked
  for it and it finds something wrong. One that fails leaves the host as it
  is.
- `status.acquisition` keeps the record: what the provider says the
  server has, how the last acquisition ended and what it checked, and
  who accepted the host and why.
- A server that does not let meshi in, or has no system yet, can be
  acquired through the ISP's rescue system (`acquire-rescue`). That
  restarts the server, so a person asks for it; [new servers](#new-servers) meshi
  moves there by itself where the account says so. The server goes back to its disks then, or [waits in the rescue
  system](hosts.md#a-server-that-waits-in-the-rescue-system) where the
  person asked for that. Its phase depends on it only where the account
  says so, as follows.

What an acquisition reads, its checks and what to do with a host that
does not get through are in [hosts](hosts.md#acquisition); the setting
is in [ISP accounts](accounts.md#acquisition).

#### Available only in the rescue system

`Available` says that nothing is in the way of an install. It does not
say what the server runs: it may run its old system, or be off. An account
can ask for more, with `spec.acquisition.rescue.required`: its hosts are
`Available` only while their servers wait in the ISP's rescue system,
ready for an install. Every host of such an account has the condition
`InRescue`, and no other host has it:

| Status | Reason | Means |
|---|---|---|
| `True` | `Ready` | the server waits in the rescue system, and let meshi in when meshi last looked |
| `False` | `Moving` | it is on its way there, or its move waits for its turn |
| `False` | `NoAnswer` | it waited there, and nothing answers there now |
| `False` | `NotThere` | nobody moved it there yet, its last move did not go through, or it left: the message says which |

With `False` the host is `Pending`, unless it is archived, missing,
claimed, held or in maintenance. With `True` it is `Available` once its
disks look empty or somebody decided about them, for others or for an
install of their own. A decision that keeps data does only where the old system
shut down before the move, so that the install [can start
there](hosts.md#keep-on-waiting). Else the host stays `Pending`, and the condition
`DisksFree` says what to do.

- **A person moves a server there the first time**, with `acquire-rescue`
  and `then=wait`, which restarts it ([a server that
  waits](hosts.md#a-server-that-waits-in-the-rescue-system)). meshi examines
  a server that comes later as in every account, in the system it runs; the
  host is `Pending` after that until somebody moves the server. The one exception
  are [new servers](#new-servers), in an account that has meshi take those.
- **Turning the setting on or off restarts nothing.** Turned on, the
  `Available` hosts whose servers do not wait there become `Pending`.
  Turned off, the condition goes, the hosts are `Available` or `Pending` by
  the rules of the other accounts, and the servers stay where they are.
- **A server that restarts while it waits starts its old system, and meshi
  moves it back.** It sees the restart the next time it looks, within about 10
  minutes; until then the host says `Ready`. The host is `Pending` then. meshi asks
  the old system to shut down, starts the server into the rescue system again,
  and does so [at most 3 times in 24
  hours](hosts.md#when-a-server-that-waits-restarts). It leaves a server alone
  that somebody may use again: such a host stays `Pending`, and says why.
- **An install takes the server out.** Its host is held for the install, and
  `Pending` once somebody released it, as the server runs its new system.
  Somebody moves the server there again when it is free for another install.
- A server without an IPv4 address cannot wait there. Its host stays
  `Pending`, and its message says so: leave it alone (`hold`), or do not
  ask this of its account.
- An account that nobody was asked about, or that says `false`, means by
  `Available` what it always did. The UI shows such a host in grey, with
  what the server runs.

The setting, what it needs and what the UI asks once for each account are
in [ISP accounts](accounts.md#servers-that-wait-in-the-rescue-system).

#### Servers that were there before

An account that is added usually has servers already, and something may
run on them that nobody told meshi of. So a person looks at each of them
first. The first sync that finds the account's acquisition on, and goes
through, marks every host of the account: `status.acquisition.arrival` is
`Before`. That is the first sync of an account that is added with
acquisition on, and the next one after acquisition was turned on, also
when it had been on earlier.

meshi logs in to such a server only when somebody asks for it:

- it does not acquire it by itself, at any time, nor try again after an
  acquisition that failed;
- it does not inspect it by itself, whatever `spec.inspection.auto` says,
  until somebody has looked at it, also when acquisition is off by then.

A sync still reads what the ISP says of it, and refreshes its details.

The host waits, and its message says what for: `this server was there
before: look at it, then take it or leave it alone`. A person looks
(`inspect`, or `acquire-rescue` where the server lets nobody in), and
then takes the server (`acquire`, or `accept`) or leaves it alone
(`hold`). What the login lacks stands behind it, for example `the account
has no SSH settings: ...`. After a look the message is `this server was
there before, and has been looked at: take it or leave it alone`. It is
so again after an acquisition that failed, once an `inspect` has gone
through or somebody has cancelled an `acquire-rescue`: you can still
leave the server alone.

In an account that has its servers [wait in the rescue
system](#available-only-in-the-rescue-system), taking a server is moving
it there (`acquire-rescue` with `then=wait`): `acquire` or `accept` alone
leaves its host `Pending`.

The mark changes nothing else. A host that was `Available` stays so where
the rest says so, and one that is acquired is a host like any other. Servers that come later
have no mark, and neither have the hosts of an account whose acquisition
was on before meshi had it: meshi logs in to those by itself. The mark
goes only with the host. A host that somebody deleted and that a sync
makes again has none, so do not delete the host of a server that meshi
must stay out of: leave it alone (`hold`) or archive it. It is otherwise in an
account that has meshi take its [new servers](#new-servers): there every host is
marked, as `New` or as `Before`, and one that is made again is `Before`.

What counts is when meshi first sees the server, not how old it is. A
server that the ISP does not list until later is a new one: one that you
move to the account, one that only [other
credentials](accounts.md#rotating-credentials) see, or one of a kind that
the ISP's listings left out until then. meshi only logs in to such a server because
of that, and reads. Before it restarts one by itself it wants proof that the server
is new.

<a id="new-servers"></a>
#### New servers

A server that you order today with the account's key runs the fresh system of the ISP
within minutes, and nobody has used it yet. An account that has its servers [wait in the
rescue system](#available-only-in-the-rescue-system) can have meshi move such servers
there by itself: `spec.acquisition.rescue.newServers`. meshi shuts their fresh system
down and starts them into the rescue system. Nothing is written to their disks.

The setting is off unless somebody turns it on. Only the dialog of the UI that adds an
account has it ticked, and says so. Nobody asks for this restart, so meshi makes it only
where all of this is certain, and leaves every other server as it runs, to a person:

1. **The server came while meshi was watching.** meshi keeps the numbers of all servers
   that the account ever had since the setting is on (`status.acquisition.known`). The
   list is closed once meshi has seen the same servers twice in a row, at least 10
   minutes apart. Whatever is in it, or comes before that, was there before. After that, a
   server that this meshi did not see in one listing and saw in the next may be new.
2. **Its system proves that it is new.** meshi logs in with the account's key alone, as
   root. The SSH host keys of the system, its `machine-id` and its last start have to be
   younger than the last listing without the server, by the clock of the server, which
   has to be right. ump did not install it. Its log says that nobody has logged in but
   meshi, and nothing else shows that anybody has used it.
3. **There is nothing on its disks but that system.** One look has to say `old system
   only`. Then meshi decides, by the account's rule, that what this look found may be
   erased, and nothing else ([what happens to the disks](#what-happens-to-the-disks)).

Right before the move starts, and right before it asks the system to shut down, meshi logs
in and looks once more. A server that somebody holds, claims, has in maintenance or has
asked anything of that uses it is not new any more, and it never is again: its mark becomes
`Before`, and the host says why. So it is with one whose move did not go through. meshi
never resets such a server: a system that does not shut down runs on. When a server
restarts that waited in the rescue system, meshi moves it back only where its log says again
that nobody has logged in. Where a person moves it after such a restart, it is new no more,
and somebody decides about its disks.

A new server that waits in the ISP's rescue system already, as it was ordered without a
system, needs no restart. With empty disks it is ready there, and its host is
`Available`.

What a person sees of it, and each reason why meshi leaves a server alone, are in
[hosts](hosts.md#a-new-server-that-meshi-moves-there-by-itself); the setting is in [ISP
accounts](accounts.md#new-servers-by-themselves).

## Operations

Anything that changes a server, or reads more of it than the listing
does, is an operation, and so is what decides whether a server may be
used (`accept`, `hold`, `release`):

| Action | Does |
|---|---|
| `refresh` | reads the provider's details of the server, the hardware the provider states and the reverse DNS entries of its addresses |
| `inspect` | logs in over SSH, reads the hardware and looks at [what is on the disks](#what-is-on-the-disks) (read-only commands) |
| `acquire` | logs in over SSH, reads the hardware and the health of the disks, checks them against what the provider says ([acquisition](#acquisition)), and looks at what is on the disks (read-only commands) |
| `acquire-rescue` | has the server's system shut down, starts the server into the ISP's rescue system, reads there what `acquire` reads, and starts it from its disks again ([hosts](hosts.md#acquiring-through-the-rescue-system)), or leaves it there; takes the parameters `then`, `wait` or `back`, which may be left out: `back` ([a server that waits](hosts.md#a-server-that-waits-in-the-rescue-system)), and `hard`, `true`, which lets it reset [a server that does not shut down](hosts.md#when-the-server-does-not-shut-down) |
| `accept` | takes a host that is not acquired as it is; takes the parameter `note`, why; asks neither the server nor the provider anything |
| `power-on` | switches the server on |
| `power-off` | asks the operating system to shut down (ACPI) |
| `power-off-hard` | cuts the power |
| `reboot` | asks the operating system to reboot (ACPI) |
| `reset` | resets the server (hard) |
| `set-rdns` | sets or removes the reverse DNS entry of one of the server's addresses at the ISP; takes the parameters `ip` and `name` |
| `install` | installs an operating system from an [OS profile](profiles.md) through the ISP's rescue system and ump's, writing only to the disks the decision about them names; the host is `Held` afterwards until someone releases it; takes the parameters `profile`, `profileSource`, `hostname`, `decision` and `networkFromConfig`, and for [Talos](hosts.md#talos) a machine configuration ([hosts](hosts.md#installing-an-operating-system)) |
| `hold` | leaves the server alone: the host is `Held`, and nothing is installed on it and no cluster claims it until someone releases it; takes the parameter `note`, why, which may be left out; asks neither the server nor the provider anything |
| `release` | ends the hold; the server and its disks stay as they are; asks neither the server nor the provider anything |
| `give-back` | takes a claimed server out of its cluster: starts it into the ISP's rescue system, erases what the cluster left on the disks and leaves the server there, or has it switched off; then ends the claim. Nobody asks for it: meshi does by itself, once `spec.giveBack` of the host orders it ([hosts](hosts.md#giving-a-claimed-host-back)) |

What each does per provider, and when it is refused, is in
[hosts](hosts.md#operations).

### Requests in annotations

An operation is asked for by writing an operation request, a small JSON
object, into the host's `meshi.zhurko.de/operation` annotation:

```json
{"id": "6f1c0f3e9b2a4d1e", "action": "reboot", "requestedBy": "token:admin", "requestedAt": "2026-12-12T10:01:00Z", "force": false}
```

An action that takes parameters has them in `params`, plain strings
that are never secrets (`{"ip": "192.0.2.17", "name":
"mail.example.com"}` for `set-rdns`, `{"note": "..."}` for `accept` and
`hold`, which may leave it out, `{"disks": "free"}` or `{"disks":
"ask"}` for `release` and `{"folders": "true"}` for `inspect`, both of
which may be left out, and `{"profile": "debian-13", "hostname":
"web-01.example.com", "decision": "5a0c…"}` for `install`); the other
actions take none.

The UI, the API and `kubectl annotate` all do this. Through the UI or
the API, `requestedBy` is the name of who asked: `token:admin` for the
admin token, `user:alice` for a person who signed in, `proxy:<name>`
behind an authenticating proxy; meshi's own requests say `meshi`. With
`kubectl annotate` it is whatever you write. The host controller, which
runs in the elected leader only, picks the request up, runs it through
ump (or over SSH for `inspect` and `acquire`; `acquire-rescue`,
`install` and `give-back` take both), records how it went in
the host's `status.lastOperation`, and removes the annotation.

This keeps operations out of HTTP handlers: any replica of the API can
take a request and the leader runs it once; the request and its outcome
are in the object, where kubectl, the UI and the audit log see them;
and a restart of meshi does not lose a request.

### Operation states

```mermaid
stateDiagram-v2
  direction LR
  [*] --> Pending: requested
  Pending --> Running: started
  Running --> Pending: rate limit, again in 5 minutes
  Running --> Running: next step, or cleanup
  Running --> Succeeded
  Running --> Failed
  Pending --> Failed: refused, malformed or withdrawn
```

| State | Means |
|---|---|
| `Pending` | asked for, not started. The API answers a request with it, and shows it as the host's `lastOperation` at once; the host's `status.lastOperation` shows the request once the host controller takes it up (until then the operation before it). An `acquire-rescue` may wait in it for its turn, with a message that says how many moves of the account are before it ([the queue](hosts.md#one-move-after-another)). A request on a paused account waits in it, with a message saying so, until the account is resumed, unless it is a `hold` or a `release`; a `refresh`, power or `set-rdns` operation that hit the ISP's rate limit, or an `acquire` that has to ask the provider for the hardware, waits in it for 5 minutes and runs again. |
| `Running` | the host controller is running it; `startedAt` is set. An operation of several steps stays `Running` from its first step to its end: between its steps, while a step waits (to look again, or for the ISP's rate limit, which does not send it back to `Pending`), and through its cleanup. `step` says which step it is at, `progress` how far it got. |
| `Succeeded` | it went through; `finishedAt` is set |
| `Failed` | it did not go through, it was refused, or it was cancelled or interrupted; `message` says why. An operation of several steps that fails, runs out of time, is cancelled or whose host is archived runs its cleanup first, and its message ends with what the cleanup did. |

The rules:

- **One request per host at a time.** While a host has the annotation,
  the API refuses another request (`409`), and `kubectl annotate`
  without `--overwrite` refuses too.
- **Several hosts at once.** Up to `--max-concurrent-operations` (4 by
  default) operation steps run at the same time, each on its own host,
  and at most two ISP calls of one account at a time. An operation of
  one step is one step. An operation of several steps holds a worker
  only while one of its steps runs, not while it waits between them.
- **A time limit.** An operation of one step may take 10 minutes. Of
  these, an `inspect` has 60 seconds for the login and the hardware, an
  `acquire` 3 minutes, and each of them a minute and a quarter more to
  look at the disks. An operation of several steps has a limit for each
  step (2 minutes unless the action says otherwise) and a deadline for
  the whole operation. A step or the operation over its limit ends it, and its
  cleanup runs.
- **A request is its ID.** When `status.lastOperation` already holds a
  finished operation with the request's ID, the host controller only
  removes the annotation. A new request needs a new ID.
- **Restarts repeat what is safe to repeat.** If meshi stops while an
  operation runs (an upgrade, a new leader, a crash), the request is
  still there and the next leader takes it up: `refresh`, `inspect`,
  `acquire`, `accept`, `power-on`, `power-off`, `power-off-hard`,
  `set-rdns`, `hold` and `release` run again, as a second run does no
  harm. Every other action is not sent again: a `reboot` or `reset` may
  already have reached the ISP, and a second one would reboot the server
  again. It ends `Failed` with a message beginning `interrupted:`. Check
  the server and ask again if it is still needed. An operation of
  several steps records each step before it starts it, and resumes at
  that step: a step that is safe to repeat runs again, a step that can
  check whether it went through checks first, and a step that can do
  neither ends the operation as interrupted and runs its cleanup. An
  `acquire-rescue` or an `install` records what it sends to the ISP
  before it goes out, and looks at the server before it sends anything
  again: a restart of meshi does not arm the rescue system a second
  time, nor repeat a reset that went through, nor start an installer
  again that was started.
- **Cancelling.** Cancel on the host page, the API's `DELETE
  /api/v1/hosts/{namespace}/{name}/actions/{id}`, or removing the
  annotation with kubectl cancels an operation. A request that has not
  run ends as `Failed` (`cancelled: the request was removed before the
  operation ran`). An operation of several steps stops after the step
  under way, runs its cleanup and ends as `Failed` with a message
  beginning `cancelled:`. A running operation of one step runs to its
  end, and a cleanup cannot be cancelled. Writing another request over
  the annotation with `--overwrite` cancels the same way; the new
  request runs after the cleanup.
- **Paused accounts.** A paused account starts no operations: a request
  waits in `Pending`. The exception is `hold` and `release`, which
  change only the host: they run whether its account is paused or gone,
  and on a host that is `Missing`. An acquisition that meshi asked for
  by itself does not wait: it ends with `skipped: the account is
  paused`, and meshi asks again once the account is resumed. An
  operation of several steps that has started goes on to its end, or to
  its cleanup; Cancel stops it.
- **Checks.** The host's account must exist, except for `hold` and
  `release`; a power action on a claimed host needs `force`;
  `inspect` and `acquire` need inspection settings on the account, or a
  login of the server's own, and an IPv4 address on the host; `accept`
  needs a host that waits for its acquisition, failed it or is ruled
  out; `acquire-rescue` needs a host that is listed, not claimed and not
  left alone, whatever `force` says, an IPv4 address, the account's SSH
  key, on Hetzner Cloud its `trustFirstHostKey`, and the host's name
  to confirm; `install` needs the same, the parameters `profile` and
  `hostname`, a profile meshi can install on the server (with
  [Talos](hosts.md#talos) its machine configuration too), and a decision
  about the disks that lets it, or disks that look empty; `hold` needs a
  host that is neither claimed nor held and has no other operation under
  way, `release` a held one that is not claimed; `refresh` needs the provider's `describe`
  capability, the power actions its `power` capability, `acquire-rescue`
  its `rescue` and `power` capabilities and `set-rdns` its `rdns`
  capability and one of the host's addresses; parameters must be those
  the action takes. The API refuses such a request at once (all but the
  missing IPv4 address of an `inspect` or `acquire`, which fails the
  login); a request written with kubectl is checked by the host
  controller, all but the name to confirm, and ends as `Failed` with a
  message. A `release` of a host that is neither held nor claimed is the
  exception: asked for with kubectl, it ends `Succeeded`, and does with
  the decision about the disks what its parameter `disks` asks
  ([releasing, and the disks](hosts.md#releasing-and-the-disks)).
- **Permissions.** The API checks each action's permission:
  `hosts.operate` for every action, `hosts.update` too for `set-rdns`,
  `accept`, `acquire-rescue` and `hold`, and `hosts.install` too for
  `install` and `release`. Cancelling an operation needs `hosts.operate` and the
  action's own permission, not `hosts.force`, also for a request that
  had `force`; on a [claimed host](hosts.md#claimed-hosts) it needs
  `hosts.force` too. A
  request written or removed with kubectl bypasses meshi's
  authorization: whoever may patch the host may ask for any action, and
  cancel any.

### Requests meshi makes by itself

meshi asks for four operations on its own. Three of them only read; the
fourth moves a server into the rescue system, which restarts it. They
are requests like anyone else's, with `requestedBy: meshi`, and
meshi writes them only on a host that is not archived and has no
request waiting:

- `refresh` for a host whose details were never read: when the sync
  worker creates the host, and again at every sync until a refresh goes
  through. This moves new hosts from `Pending` to `Available`, or, with
  the account's acquisition on, has them wait for their acquisition.
- `inspect`, when the account's `spec.inspection.auto` is set, for a
  host that is listed, on, has an IPv4 address, has had its details
  read, has no hardware from an inspection yet, is neither claimed nor
  held, is not kept `Pending` by its acquisition, did not have its server
  [there before](#servers-that-were-there-before), and whose last
  inspection did not fail within the last hour. Each sync asks for the
  hosts that are due.
- `acquire`, when the account's `spec.acquisition.enabled` is set, for a
  host that waits for its acquisition, or whose last one failed more
  than an hour ago, and that is listed, on, has an IPv4 address and has
  had its details read, is neither claimed, held nor in maintenance,
  did not have its server [there
  before](#servers-that-were-there-before) (where the account has meshi take its [new
  servers](#new-servers): has one of those), and
  that meshi has something to log in to with: a login of the server's
  own, or SSH settings of the account that fit it. It does not wait for a
  power that Hetzner Robot does not tell, where there is a key or a login
  of the server's own, and [the account's password cannot go to an unknown
  host key](accounts.md#acquisition). It runs read-only commands,
  and looks at [what is on the disks](#what-is-on-the-disks), as each
  `inspect` does.
  The accounts take turns. Within an account, the hosts that wait for
  their first acquisition go first, the one first seen longest ago
  before the others, then those whose last one failed. meshi acquires at
  most 2 hosts of an account at a time
  (`--max-automatic-operations-per-account`), and of all accounts
  together one fewer than `--max-concurrent-operations`, so that a
  person's request finds a worker, but at least 1: with
  `--max-concurrent-operations=1` a person's request can wait for an
  acquisition to end. A sync asks for the first ones, and whenever one
  ends, the next one is asked for. A host that waits for its turn
  carries no request, so nobody's operation on it is refused.
  `spec.inspection.auto` has no say in it.
- `acquire-rescue`, when the account has its servers wait in the rescue
  system (`spec.acquisition.rescue.required`), in two cases, which its `reason` tells
  apart. `restarted`: the server waited there and restarted
  ([hosts](hosts.md#when-a-server-that-waits-restarts)). `new server`: the account has
  meshi take its new servers as well (`rescue.newServers`), and this is [one](#new-servers).
  It is the one request of meshi's own that restarts a server. It comes behind all that
  people ask for, and one such move of an account runs at a time.

## Hardware facts

`status.hardware` holds what meshi knows of a host's hardware: the
architecture, the CPU (model, cores, threads, type), the memory, the
disks, the network interfaces, what the firmware says of the machine
(DMI) and how it booted, the provider's text the facts were read from,
when they were collected, and their source:

| Source | Read from | For | Knows |
|---|---|---|---|
| `catalog` | the provider's product catalog | `hetzner-robot` | the CPU model and cores, the memory, a disk per drive with size and type, the architecture (`arm64` for the RX line, else `amd64`), the product's description lines |
| `api` | the provider's API | `hetzner-cloud` | the server type's vCPUs and their type (`shared`, `dedicated`), the memory, the architecture, the local disk (NVMe, at the size of the server's primary disk); Hetzner names no CPU model |
| `ssh` | an SSH inspection or an [acquisition](#acquisition) of the server | any account with inspection settings, any host with a login of its own | the architecture, the CPU model, cores and threads, the memory installed, every disk with its kernel name, size, type, model, serial, World Wide Name and firmware revision, the physical network interfaces with MAC address and link speed, the DMI facts (the system's maker, model, serial number and UUID, the board's and the BIOS's; the serials and the UUID only when logged in as root), and whether the server booted by UEFI or BIOS |

The sources rank `ssh` over `api` over `catalog`. A `refresh` never
replaces facts of a higher source; an inspection or an acquisition
replaces any. Once a host has been inspected or acquired, its hardware
changes only with the next inspection or acquisition. An acquisition
records more than an inspection: the health of each disk and what the
server's BMC says of itself, where the server has the tools to say so.
The next inspection leaves those out again.

The catalog describes a product as it is sold: a drive added to a
server after it was ordered is not in it, and a server bought at
Hetzner's server auction, or one of a product no longer sold, is not
in the catalog at all. Such a host has no hardware until it is
inspected; its `refresh` still succeeds. The catalog and the API count
memory in 1024-based units (`64Gi`) and disk sizes in 1000-based units
as drives are sold (`512G`); an inspection records the sizes in bytes
as the kernel reports them.

## What is on the disks

An inspection and an acquisition also look at what is on the server's
disks, and meshi says it in one of five words:

| Word | Is |
|---|---|
| has data | there is something besides a system |
| cannot tell | something could not be read or recognised, so it may be data |
| old system only | only a system, its boot partitions and swap |
| looks empty | no partitions and no file systems, and every place that was read holds zeros |
| not looked at | nobody looked yet, or no look went through, or an install wrote to the disks since, and the look had found them empty |

A sentence says what is there, for example `Debian 13, and a volume
group "data" with 5 volumes, at least 772 GB used`. The word and the
sentence are in the host's `status.disks`; everything that was found is
in the `MeshiHostDisks` of the host's name.

Looking writes nothing on the disks, and nothing follows from the word
by itself: a host's acquisition and its health do not depend on it. It
says what was there at the time of the look, as the server told it. A
look that fails leaves the operation as it is, and the host says why it
failed, beside what an earlier look found. [Hosts](hosts.md#what-is-on-the-disks)
has the details.

### What happens to the disks

A server with anything on its disks waits for a person ([new servers](#new-servers)
apart, where the account says so), who decides
what may happen to it: keep the data and replace the system alone,
choose disk by disk, erase everything, or leave the server alone. The
decision is a list of what may be lost and what must stay, made by ump's
`pkg/disks` from what the last look found. It is stored in the
`MeshiHostDisks` (`spec.decision`), it can be taken back, and it starts
nothing. An [install](hosts.md#installing-an-operating-system)
that a person asks for writes only what it allows, and compares the
disks with it once more right before the first write.

The host's condition `DisksFree` says whether the disks may be written
and the server given to others:

| Status | Reason | Means |
|---|---|---|
| `True` | `Blank` | the disks look empty, and nobody decided |
| `True` | `Freed` | a person said that the disks may be erased, by others too |
| `True` | `Policy` | the account's rule for [new servers](#new-servers) said so of what the last look found, a fresh system and nothing else. It is a decision like a person's, by `meshi`, and ends as soon as the server is no new one any more, or a look finds more |
| `False` | `Undecided` | there is something on the disks, and nobody decided, or the decision cannot be read |
| `False` | `Decided` | a person decided for an installation of their own |
| `False` | `KeepsData` | a person decided for an installation of their own that keeps data on a disk it writes to |
| `False` | `Changed` | a look since the decision found something that it does not cover |
| `False` | `RunOut` | the decision loses something known and [ran out](hosts.md#when-a-decision-holds), after 30 days as a rule |
| `Unknown` | `NotLooked` | meshi has not read the disks, or an install wrote to the disks since, and the look had found them empty |

An acquisition that looked at the disks and ends well, taking the host
out of waiting for its acquisition, sets the host's
`status.disks.gate`; from then on the host is `Pending` while
`DisksFree` is not `True` ([phases](#phases)). An install that keeps the
data sets it too, once it may have written. Hosts without the gate, those
acquired before meshi had decisions or never acquired, keep their phase;
the UI says `decide about its disks` beside it when nobody decided.

A server whose data is kept is never for a cluster, which would erase
it, nor for anybody else: such a decision frees nobody, and the host is
`Pending` until it is taken back, with the gate or without it. Only where the
account has its servers wait in the rescue system it is `Available`, for the
install that somebody decided on, while [that can start
there](hosts.md#keep-on-waiting). The new
system takes the old one's place, and the volumes stay
([keeping the data](hosts.md#keeping-the-data)). The install uses the
decision up and leaves the gate, so the host stays `Pending` after its
release as well, until a person says that its disks may be erased.

After every look meshi checks the decision against what it found, and a
difference makes it `Changed` until a look shows none again. A decision
to keep the data whose install failed while it wrote holds all the same,
until the install is finished: the old system that it was made from is
gone, and no look can bring back what it was compared with.
[Hosts](hosts.md#what-happens-to-a-servers-disks) has how to decide.

## Labels

A host's labels come from three places:

| Kind | Keys | Set by | Changed by |
|---|---|---|---|
| System labels | under `meshi.zhurko.de/` | the sync worker, at every sync | nobody else: the API refuses these keys, and the sync worker sets them back |
| Account host labels | the keys of the account's `spec.hostLabels` | the sync worker, from the account, at every sync | changing the account: new keys are set at the next sync, and keys you remove from `hostLabels` (or whose value is no valid label value) are removed from the hosts. The sync worker keeps the keys it applied in the host's `meshi.zhurko.de/host-labels` annotation. |
| Operator labels | anything else | you, with `kubectl label`, the UI or the API | you |

The system labels describe the server, so that selectors can find
hosts by what they are:

| Label | Value | Example |
|---|---|---|
| `meshi.zhurko.de/account` | the account's name | `robot-main` |
| `meshi.zhurko.de/provider` | the provider type | `hetzner-robot` |
| `meshi.zhurko.de/server-id` | the server's ID at the provider | `2345678` |
| `meshi.zhurko.de/kind` | `bare-metal` or `cloud` | `bare-metal` |
| `meshi.zhurko.de/location` | the datacenter or location, lower-cased | `fsn1-dc14` |
| `meshi.zhurko.de/product` | the product or server type | `AX41-NVMe` |
| `meshi.zhurko.de/arch` | the CPU architecture | `amd64` |

A label whose value meshi does not know is left out. The architecture
comes from the listing where the provider states it (Hetzner Cloud,
Robot's RX line), else from the hardware facts (the host controller
sets the label when an operation finds the architecture), so a Robot
host gets `meshi.zhurko.de/arch` with its first refresh, or, when its
product is not in Robot's catalog, with its first inspection. The [resource
reference](reference.md#system-labels) says how values are made fit
for labels.

Keys under `meshi.zhurko.de/` are meshi's: Kubernetes and the API
refuse them in an account's `hostLabels`, the API refuses them in
label changes of a host, and the sync worker does not apply them from
`hostLabels`. Use `hostLabels` for a
label every host of an account should have (`env: prod`), and operator
labels for single hosts (`role: worker`). Do not use the same key in
both: at every sync the account's value replaces the host's.

## Ownership and deletion

- Every host but an archived one has an owner reference to its account,
  as the account's controller. Deleting an account makes the Kubernetes
  garbage collector delete its hosts. Archived hosts have no owner and
  stay, with their record and history; the UI and the API show their
  account as deleted. The API and the UI refuse to delete an account
  while one of its hosts is claimed or held, or while one of its hosts,
  archived ones included, has an operation of several steps under way or
  requested (`409`); kubectl does not check.
- What meshi saw on a host's disks, its `MeshiHostDisks`, goes with the
  host: the host controller deletes it, also where there is no garbage
  collector. An archived host keeps it.
- The Secrets the API or the UI created for an account
  (`<account>-credentials`, `<account>-ssh`, `<account>-ssh-password`, labeled
  `meshi.zhurko.de/managed-by: meshi` and `meshi.zhurko.de/account`)
  are owned by the account and go with it. The one with the password or
  the key of a [server's own
  login](hosts.md#a-server-with-a-login-of-its-own) (`<host>-login`), and
  the one with the machine configuration of an install of
  [Talos](hosts.md#talos) (`<host>-install`), are
  owned by the host and go with that. Secrets you created yourself
  stay.
- Nothing changes at the ISP: the servers keep running, the
  credentials stay valid. To stop syncing for a while without losing
  the inventory, pause the account instead.
- Deleting a single host removes it from the inventory, nothing more.
  If its account still lists the server, the next sync creates the
  host again, as a new object: `Pending`, without your labels,
  description, maintenance flag and hold, a login of the server's own,
  its last operation and its recorded SSH host keys. The API and the UI
  refuse to delete a host while it is claimed or held, or while an
  operation of several steps is under way on it or requested (`409`);
  kubectl does not check. See [hosts](hosts.md#removing-a-host).
- meshi puts two finalizers on its objects. `meshi.zhurko.de/claimed` is on every
  host that is claimed. Such a host stays, also when it or its account is deleted
  with kubectl, until its server [was given
  back](hosts.md#when-the-host-or-its-account-is-deleted). Deleting an account or any
  other host is not held up by meshi. `meshi.zhurko.de/machine` is on every
  `MeshiMachine` of a listed namespace: it stays until its server was stopped, or never
  had one. Nobody adds a finalizer to an object that is being deleted already.

## What meshi never does by itself

- **Delete a host.** A server that is gone from its account's listing
  makes its host `Missing`; only you delete hosts, or the garbage
  collector when you delete the account. Neither does it archive or
  restore one: only people do.
- **Switch power.** A sync only reads the power state. Power changes
  only on an operation request that someone made, or as meshi [moves a server into the
  rescue system by itself](#moves-of-its-own): one that waited there, or a new one: a power
  action, or an
  `acquire-rescue` or `install`, each of which restarts the server
  twice (once where an `acquire-rescue` is to leave it in the rescue
  system, and once where an `install` finds it waiting there); or as a claimed host is
  [given back](hosts.md#giving-a-claimed-host-back), which somebody ordered. An
  `install` that keeps the server's data shuts it down first, and resets
  no system that runs and did not take the shutdown. The installs of a
  [machine of a cluster](#step-2-hosts-for-clusters) are requests too, and
  Cluster API makes those machines.
- **Cut off a system that did not shut down.** An `acquire-rescue` asks the
  system that the server runs to shut down, with the ISP's power button, and
  waits until the ISP says that the server is off. One that is still on after
  15 minutes runs on, and the operation fails. meshi resets it only where the
  person who asked allowed that for this operation (`hard`), or where a
  person decided that everything on its disks may go, and never sooner than 5
  minutes after it asked. So it is with a server that answers nothing after its
  start into the rescue system, as its own system may have started there instead,
  also where the rescue system had let meshi in before
  ([hosts](hosts.md#a-server-that-answers-nothing)); and with one that was left in
  the rescue system and of which nobody knows which system it runs. A server
  whose power the ISP does not tell is refused without one of the two.
  Two kinds of server have nothing to shut down, and are reset at once: one that
  runs a rescue system, and one that answers nothing, whose disks were empty at
  the last look, and on which meshi began no install since
  ([hosts](hosts.md#the-old-system-shuts-down-first)). If somebody installed a
  system there by hand since, shut that down first. A [new server](#new-servers) that
  meshi moves by itself is never reset, whatever its system does. An `install` that erases the
  disks shuts nothing down: a person decided about them. It resets the server at
  once, unless it [starts in the rescue
  system](hosts.md#an-install-on-a-server-that-waits) that the server waits in. So it
  is as [a claimed host is given back](hosts.md#giving-a-claimed-host-back): the server
  is reset at once, or, where its disks are to be kept, switched off hard if its system
  does not shut down within 15 minutes.
- **Leave a server alone, or release it.** Only people do, on an
  operation request or with kubectl. An `install` that a person asked
  for holds its host, and only a person releases it. A give-back that did not
  erase everything holds its host too. meshi neither
  inspects nor acquires a held host by itself.
- **Take a server for a cluster that nobody freed.** A machine takes an `Available`
  host only, one whose disks look empty, or of which somebody decided that others may
  erase them, and only in a namespace that the configuration of meshi
  [lists](cluster-api.md#list-a-namespace). Without such a list meshi takes none. It
  takes none from a hold, from maintenance, or from another machine; and it gives no
  machine a second server, also where the first one is gone or does not work
  ([which server a machine gets](cluster-api.md#which-server-a-machine-gets)).
- **Restart, install or erase the server of a machine that runs.** Once Talos runs
  there, meshi only says in the machine's conditions what it finds: that the ISP does not
  list the server, or that somebody deleted the host. It deletes no `Machine` and
  replaces none; Cluster API and people do.
- **Erase a disk, or decide that one may be erased**, but for a claimed host that
  is [given back](#what-meshi-does-by-itself-and-when), as below. No decision about the
  disks, no plan the API answers and no `release` erases anything. A person decides
  what may happen to a server's disks, through the API or by writing
  `spec.decision` with kubectl, and a decision starts nothing. meshi
  writes one in two cases only. For an `install` that a person asked for on a
  server whose disks look empty: one that lets it write to blank disks
  only. And for a [new server](#new-servers), in an account that has meshi take those:
  what the look found may be erased, which is a fresh system and nothing else. That one is
  void as soon as a look finds more, or anybody has the server. It takes the place of no
  person's decision, and what erases the disks is the `install` that a person asks for.
  The exception is a server that a cluster gives back. It takes three things together:
  the order in `spec.giveBack`, which says `Erase`, and which meshi writes only while
  Cluster API deletes the machine's `Machine`, or a person writes;
  meshi's own record of the disks that the cluster's installs took; and disks that still
  hold what the cluster left there ([what is
  erased](hosts.md#what-is-erased)). Nothing is erased because something is missing: not
  when the machine that has the claim is gone, not when the host or its account is
  deleted, and not when the record is.
- **Log in to a server that was there before.** The servers that are
  there when an account's acquisition is turned on, which is when the
  account is added unless you say otherwise, are left to people: meshi
  neither acquires nor inspects one by itself, whatever the account's
  settings say, until somebody has looked at it, and it acquires none of
  them by itself after that either ([servers that were there
  before](#servers-that-were-there-before)). In an account that has meshi take its [new
  servers](#new-servers) so is every other server of which it is not certain that it is
  new. Hosts of an account without
  acquisition, or of one whose acquisition was on before meshi told these
  servers apart, carry no mark: there meshi does what the settings say.
- **Change a server.** An inspection and an acquisition log in and run
  read-only commands: an inspection only on request or when the
  account's `auto` is set, an acquisition only on request or when the
  account's acquisition is on. Looking at what is on the disks writes
  nothing on a running system: it starts no array, activates no volume
  and mounts nothing. Neither ever accepts an SSH host key that
  differs from the one it recorded first, nor sends a password to a host
  key it did not record, unless the account's `passwordToNewHostKey`
  allows it where none is recorded; of a system that runs from memory, as
  a rescue system does, none is. A recorded key is only as trustworthy as the
  first login that recorded it, one with the account's key included, and
  meshi sends the password to the address and key in the host's status
  ([security](security.md#ssh-inspection)). The password of a server's
  own login goes only to a host key that a person confirmed for it. An
  `acquire-rescue`
  interrupts what runs on the server, and writes nothing on its disks
  either. To see what is on them it starts arrays and volumes read-only
  and mounts file systems read-only there, and takes all of it back.
  It does so only in a rescue system that this very operation started, or
  that an earlier one left the server in because somebody asked for that.
  What would write to the disks when it is started [stays
  closed](hosts.md#looking-again-and-through-the-rescue-system).
  In such a system, before the server stays there, meshi turns password
  logins off. That changes the rescue system in the server's memory, and
  no disk; meshi asks it first what it runs from. An `install` that keeps the
  data has such a system refuse whatever would write to the server's disks,
  right before it leaves it: a setting in its memory too.
  An `install` writes a new system to a server only on a person's
  request, or on that of a [machine of a cluster](#step-2-hosts-for-clusters) for
  the host it took, and on that request only to the disks that a decision names.
  A server with anything on its disks is refused without one. Right
  before the first write the disks are compared with the decision once
  more, and any difference stops the installation with nothing written
  ([installing an operating system](hosts.md#installing-an-operating-system)).
  Where the decision keeps the data, what the installer says it would
  write is compared with it too.
- **Change anything at the ISP unless asked.** A sync and a refresh
  change no server. With `spec.inspection.registerKey`, a sync also
  registers the public half of the account's key at the ISP when it is
  not there, so that you can choose it for a new server. It is on for
  accounts added in the UI or through the API with a key, and off for
  all others until you turn it on. Everything else meshi changes there
  only on an operation request someone made, or as it [moves a server into the rescue
  system by itself](#moves-of-its-own), or gives a claimed host back that somebody ordered
  back: the power actions;
  `set-rdns`, which sets or removes the reverse DNS entry of one of the
  host's addresses; and `acquire-rescue`, `install` and `give-back`, which register
  the account's public key there if the ISP does not have it, arm the
  rescue system, have the server shut down, start or reset it into the rescue
  system, disarm that, and reset the server back (an `install` on a server
  that waits in the rescue system needs none of that, and [starts from
  there](hosts.md#an-install-on-a-server-that-waits)), switch it off
  again, leave it in the rescue system where the person asked for that or,
  after an install, start it from its disks. The key stays at the ISP:
  meshi removes none ([accounts](accounts.md#the-key-at-the-isp)).
  Renaming and cancelling it does not do.
- <a id="moves-of-its-own"></a><a id="moves-back-after-a-restart"></a>**Boot a server
  into a rescue system**, with two exceptions. It does so for an `acquire-rescue` or an
  `install` that someone asked for, on that host, and to erase a claimed host that is
  ordered back. Both exceptions are only in an account
  that wants [its servers there](#available-only-in-the-rescue-system)
  (`acquisition.rescue.required`):
  - **A server that waited there and restarted.** When its old system runs again,
    meshi has that shut down and moves the server back, [at most 3 times in 24
    hours](hosts.md#when-a-server-that-waits-restarts). It touches no other system than
    the one that was shut down for the rescue system, and none of a server that somebody
    took since: held, claimed, archived, in maintenance, with its data to be kept, or
    with anything asked for on it. A new account from the UI has this setting unless you
    take it away, and one from the API unless it says otherwise; every other account only
    once a person sets it.
  - **A [new server](#new-servers)**, where the account has `rescue.newServers` as well:
    one that came while meshi was watching, whose system proves that it was made since,
    and that has nothing else on its disks. meshi has that system shut down, once, and
    tries no server twice. Only the dialog of the UI that adds an account has this ticked. An
    account from the API, kubectl, git or the chart, and each that was there before, has
    it only once a person sets it.

  meshi moves no other server there that nobody moved there before. An `acquire-rescue`
  leaves a rescue system alone that somebody else armed, and fails; an
  `install` disarms it and arms the ISP's rescue system again with the
  account's key. An `install` that finds in the place of the rescue system
  where a server waited a system that nobody knows restarts nothing, and
  ends.
- **Make or replace an SSH key.** meshi makes a key for an account only
  when someone turns SSH on for it through the API or the UI without a
  key of their own, and a new key only when someone asks for one. It
  puts a key on a server's disks only in an `install`, whose new system
  lets the account's key in, and takes none off
  ([SSH inspection](accounts.md#1-generate-a-key)).
- **Touch what is yours.** Your labels, descriptions and maintenance
  flags, and Secrets you created, are left as they are. There are two
  exceptions: a label whose key the account's `hostLabels` also sets,
  where the account's value wins, and a server's own login, which goes
  with the system it was for ([below](#what-meshi-does-by-itself-and-when)).

### What meshi does by itself, and when

- **Register the account's key, with `registerKey`.** When an account's
  `spec.inspection.registerKey` is set, every sync looks for the
  account's key at the ISP and adds its public half when it is not
  there, also when somebody removed it. It changes and removes no key,
  and touches no server ([the key at the
  ISP](accounts.md#the-key-at-the-isp)).
- **Refresh new hosts.** The sync worker asks for a `refresh` of a host
  whose details were never read: when it creates the host, and at every
  sync until a refresh goes through
  ([requests meshi makes by itself](#requests-meshi-makes-by-itself)).
  It only reads.
- **Inspect, with `auto`.** When an account's `spec.inspection.auto` is
  set, the sync worker asks for an `inspect` of each host that is due.
  It logs in and only reads: the hardware, and what is on the disks. A
  server that was there before acquisition was turned on is not due until
  somebody has looked at it.
- **Acquire, with acquisition on.** When an account's
  `spec.acquisition.enabled` is set, meshi asks for an `acquire` of
  each host that is due, a few at a time: only servers that came after
  acquisition was turned on. It logs in and only reads the
  hardware, the health of the disks and what is on them, and it makes
  the host `Available` or keeps it `Pending`
  ([acquisition](#acquisition)). Where the account has its servers wait in
  the rescue system, the host stays `Pending` until a person moves the
  server there, or meshi, as follows.
- **Take new servers, with `newServers`.** Only where the account has its servers wait in
  the rescue system and has this turned on as well. Every sync keeps the list of
  the account's servers. A server that comes after that list was closed is acquired as
  above, and meshi asks its system how old it is, and whether anybody has used it. Where it proves
  that it is new and holds nothing but its fresh system, meshi writes the decision that
  this may be erased, and asks for the move: it has that system shut down, and starts the
  server into the rescue system, where it waits. Where anything is not certain, meshi
  restarts nothing, and the host says why it is left to a person. So it is after a move
  that failed, and then the account's next new server waits an hour as well
  ([new servers](#new-servers)).
- **Look at the disks, with both of these.** What they read of the disks
  is: their models and serial numbers, the partitions, volumes and file
  systems, their labels, sizes and mount points, what is encrypted, when
  a file system was last written, the name, version and host name of the
  system, and the sizes of a short list of folders where data usually
  is, such as `/srv` and `/var/lib/postgresql`. Where nothing is
  recognised, they read samples, to see whether they hold zeros. They
  never report the names or contents of files, users or passwords
  ([security](security.md#what-is-on-the-disks)).
- **Look whether a server still waits in the rescue system.** Somebody may
  have asked that a server stay there. Every 10 minutes, and as it
  starts, meshi logs in to each of these servers with the account's key,
  and only to the host key of the rescue system that it left the server
  in. It runs nothing there and asks the ISP nothing. What it finds is in
  the host's `status.waiting`, and a change is in its history. A server
  that left the rescue system is not looked at again
  ([hosts](hosts.md#what-the-host-says)). Where the account has its
  servers wait there, the host's phase follows what it finds. The look
  itself does nothing to the server.
- **Move a server back that waited and restarted.** Only where the account
  has its servers wait in the rescue system. When the look finds that such a
  server restarted and runs its old system again, meshi asks for the way back
  by itself: it has that system shut down, and starts the server into the
  rescue system again, at most 3 times in 24 hours. It leaves a server alone
  that somebody may use again, or whose data is to be kept
  ([hosts](hosts.md#when-a-server-that-waits-restarts)). This and the move of a new
  server are the only restarts that nobody asks for.
- **Start the moves that people asked for, one after another.** Not every
  `acquire-rescue` starts at once: at most three of an account run at a
  time, and on Hetzner Robot only as many an hour as the ISP's limit of
  requests leaves room for. The others wait for their turn, in the order
  they were asked for ([hosts](hosts.md#one-move-after-another)). Behind them come the
  moves that meshi asked for by itself, back after a restart before new servers.
- **Read ump's storage.** When someone lists the published OS profiles
  or looks at one, and when meshi checks a profile of your own, it reads
  the list, the named entries and the profile from ump's storage, over
  HTTPS and without credentials. It keeps what it read, so a replica
  reads each file at most once an hour, and at most once a minute after
  a failure; a published profile's file sooner, when someone looked at 64
  others since. A profile of your own is checked when it changes and
  every hour. meshi sends nothing about your servers there. At its start
  it reads the storage only to check the profiles of your own that
  exist; without any, it reads nothing until someone looks
  ([OS profiles](profiles.md#the-storage)).
- **Clean up after an operation of several steps.** When an operation of
  several steps fails, runs out of time, is cancelled, or its host is
  archived, meshi runs that action's cleanup
  without a new request, and only for the steps that started: it undoes
  what they left behind. `acquire-rescue`, `install` and `give-back` are such
  actions. The cleanup of the first two disarms the rescue system where the operation
  armed it, and where the operation restarted the server, resets it back to
  its disks, or switches it off again when it was off. A server that an
  `acquire-rescue` asked to shut down, and that did not, meshi watches until 30
  minutes after that, and starts it again if the ISP says that it went off.
  While the ISP refuses to start a server that meshi had shut down, meshi asks
  again at least every 5 minutes, for up to 6 hours, and for 30 minutes at least
  once it is back after a stop; every other cleanup has 30 minutes. A server that
  started its own system in place of the rescue system is left as it
  runs, also when it was off before, and so is one that answers with a
  system meshi does not know and cannot log in to, or refuses its
  connections. A server that was in the rescue system before the
  operation, or may have been, as nobody knows, is never started from its
  disks: it stays in the system that it runs, or off. Where the data is to
  stay and the server may run the system on its disks, it is only asked to
  shut down, and left on where it does not. A server that an install shut
  down and did not reset is
  started again once it is down; one that still runs, that runs a system
  meshi does not know, or of which nobody can say, is left as it is, and
  the message says so. An install's cleanup also takes its hold away, or
  puts back the one before it. Once its installer may have begun to
  write, an install's cleanup only disarms:
  the server stays in ump's rescue system, and the host stays held, so
  that nothing starts disks that may be half-written. An install again
  on such a host never starts them either, also where it ends before its
  own installer writes, and an `acquire-rescue` is refused there. Only a
  system that was written completely, and that the next install shut
  down, is started again like any other. The cleanup of a `give-back` ends the erase
  that runs. The server stays in the rescue system where nothing starts from its disks
  any more; else it is switched off hard, as the cluster's system would start again.
- **Take a host for a machine of a cluster, and have it installed.** Only in the
  namespaces that are listed, and only for a `MeshiMachine` that a `Machine` of Cluster
  API owns. meshi checks the machine configuration and the OS profile first. Then it
  takes a free host that the machine's selector finds, by writing its `spec.consumerRef`,
  and asks for an `install` in the machine's name. That erases what somebody
  decided may be erased there. An install that failed it asks for again on the
  same server, after 1 and after 5 minutes, and then it gives up and waits for a person.
  Every machine that waits for a host is looked at again at least once a minute, so a host that
  somebody frees may be taken, and written over, within moments
  ([clusters](cluster-api.md#7-clusters-on-your-servers)).
- **Order the host of a machine back, once its `Machine` is being deleted.** Whoever deletes
  the `Machine`, scales its group down, updates it or deletes the cluster causes that, and so
  does a `MachineHealthCheck`. It takes all of this: the `Machine`, found by its UID, is there
  and is being deleted; its `Cluster` is there; and Cluster API says that it waits for nothing
  but the server. A `MeshiMachine` that is deleted by itself, whose `Machine` is gone, or whose
  cluster is paused orders nothing, and neither does deleting the whole namespace or a CRD of
  Cluster API ([when a machine goes](cluster-api.md#when-a-machine-goes)).
- **Look for the machines of claimed hosts.** Once a minute meshi looks whether the machine
  that a host names is still there, and writes what it finds into the host's condition
  `ConsumerFound`. Nothing follows from it: a host whose machine is gone stays claimed, and its
  server runs on, until a person orders it back
  ([clusters](cluster-api.md#when-a-machine-goes)). After a restore it finds the host
  of a machine again by its name, and where that is missing, by the provider ID.
- **Give a claimed host back, once that is ordered.** The order is `spec.giveBack`
  of the host. meshi writes it as just said, or a person does. meshi cancels an install of the
  cluster that still runs, and waits for every other operation. Then it has the cluster's
  system stopped and what that left on the disks erased, or, with `Keep` or where the
  record of the disks is lost, switches the server off and holds the host. It ends the claim
  after that. When a try fails it tries again, after 1, 5 and 15 minutes and then every hour,
  until it went through or a person gives up ([hosts](hosts.md#giving-a-claimed-host-back)).
- **Check the decision about the disks.** meshi checks every look, its
  own included, against the decision about the server's disks, and a
  decision that loses something known runs out 30 days after it was
  made, or [later where the server waited in the rescue
  system](hosts.md#when-a-decision-holds); a decision to keep the data
  whose install failed while it wrote holds until that is finished. A
  host with the gate is `Pending` again when a look finds what its
  decision does not cover, or something on disks that looked empty, and
  when its decision runs out; a freed host is then no longer free
  ([what happens to the disks](#what-happens-to-the-disks)). A host
  whose data a person decided to keep stays `Pending` through that, unless its
  account has it wait in the rescue system and the install can start there. Nothing
  on the server changes. After an install that went through, meshi takes
  away the decision it used. It takes the one of the account's rule for [new
  servers](#new-servers) away once the server is no new one any more.
- **Remove a server's own login that is of no use any more.** After an
  install that took the server's old system away, and when somebody
  archives the host, meshi removes the login that somebody gave the
  server, and the password or key that it keeps for it. A Secret that you
  made yourself stays ([when meshi removes the
  login](hosts.md#when-meshi-removes-the-login)).

The requests for a refresh, an inspection and an acquisition that it makes
by itself, with the look at the disks that belongs to two of them, its looks
at the servers that wait in the rescue system, and its reading of ump's
storage, change nothing. Registering the key adds one public key at the ISP
and changes no server. The move back and the move of a new server restart a server,
write nothing to its disks, and run only in an account that wants its servers in the
rescue system, the second only where it has meshi take its new servers too. The cleanup
changes a server only after an operation that
someone asked for, or after such a move, and only to undo what that
operation started.

An install changes a server only when a person asks for it, or a machine of a cluster that
[took the host](hosts.md#installing-a-claimed-host). Giving a claimed host back changes the
server and its disks, and runs only once it is ordered for that host. So whoever may create
a `MeshiMachine` in a listed namespace may have free servers written over, and whoever may
delete a `Machine` there may have its server erased: list namespaces for people who may do
both ([security](security.md#clusters-and-who-may-take-servers)). While the cluster is paused
meshi begins neither.

## Step 2: hosts for clusters

Cluster API works with `MeshiCluster`, `MeshiMachine` and
`MeshiMachineTemplate`. In the namespaces that are
[listed](cluster-api.md#list-a-namespace), a `MeshiMachine` takes an
`Available` host: meshi sets the host's `spec.consumerRef`, with the API
server's optimistic concurrency, so that two machines cannot claim the
same host, and the host becomes `Claimed`. ump installs the operating
system that the machine template names, with the installation that
[`install`](hosts.md#installing-an-operating-system) runs, and meshi hands
over the bootstrap data that the cluster's bootstrap provider wrote. Once
the system runs, meshi reports the server to Cluster API; once the machine is
deleted, the host is [given back](hosts.md#giving-a-claimed-host-back)
([clusters on your servers](cluster-api.md#7-clusters-on-your-servers)). Only Talos goes
on the servers so far; other systems are to follow. Machines find
hosts with label selectors on the hosts' labels: the system labels
(`meshi.zhurko.de/location`, `/product`, `/arch`, ...), the accounts'
`hostLabels` and your own.

Hosts become control plane machines only where the control plane runs
on machines, as with Talos. With a control plane that runs
as pods in the management cluster, as Kamaji's does, every host of the
cluster is to be a worker; meshi does not look after such clusters yet.

What this means for the inventory:

- Label hosts the way you will want to select them.
- `Maintenance` keeps a host out of provisioning; `Pending`, `Missing`
  and `Claimed` hosts are not claimed either. With acquisition on, a
  host is `Available` only once meshi looked at the server, or somebody
  accepted it. Only in an account that has its servers [wait in the rescue
  system](#available-only-in-the-rescue-system) does it also say that the
  server is ready for an install.
- A claim needs more than `Available`: condition `DisksFree`
  `True`, that is, disks that look empty, or that a person, or the account's rule
  for [new servers](#new-servers), said may be erased by others ([what happens to the
  disks](#what-happens-to-the-disks)). Whatever the install would leave on the server,
  a volume of the provider for example, has to look empty too. The rule's word counts only
  while the server waits in the rescue system.
- A held host is never claimed: Kubernetes refuses a `spec.consumerRef`
  on a host with a `spec.hold`, and any hold but an install's on a claimed
  host, whoever writes them ([held hosts](hosts.md#held-hosts-and-release)).
- A claimed host is protected: power actions on it need `force`, meshi
  refuses to install, release or hold it for anybody but its machine, and the API
  to archive or delete it, or an account with one
  ([claimed hosts](hosts.md#claimed-hosts)). So it is with a host that somebody
  claimed with kubectl.

The [roadmap](roadmap.md) has what follows.
