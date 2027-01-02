<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Hosts

Every server of your ISP accounts is a `MeshiHost` (short name `mhost`),
created and kept current by meshi's sync worker. This page is about
working with them: reading the inventory, finding hosts, putting them in
maintenance, leaving servers alone, describing and labeling them, giving
them your price and date, running operations, getting hardware facts,
giving a server a login of its own, seeing what is on a server's disks
and deciding what happens to them, giving a claimed host back, getting hosts
acquired, dealing with hosts that went missing, and archiving servers you gave up. How meshi
thinks about hosts is in [concepts](concepts.md); every field is in the
[resource reference](reference.md).

The examples use the accounts `robot-main` (`hetzner-robot`) and
`cloud-main` (`hetzner-cloud`) in the namespace `default`. Add `-n
<namespace>` for another namespace, `-A` for all of them.

The API examples assume meshi installed as the Helm release `meshi` in
`meshi-system`, with [a token for scripts](install.md#a-token-for-scripts)
turned on, a port-forward to its Service and the admin token in
`$TOKEN`:

```sh
kubectl -n meshi-system port-forward svc/meshi 8080:80 &
TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
API=http://localhost:8080/api/v1
```

The `viewer` token is enough for the requests that only read. With
sign-in sessions, what a person may do depends on their role in the
host's namespace: `viewer` reads, `operator` runs operations, changes
labels, maintenance, descriptions, prices, dates and [a server's own
login](#a-server-with-a-login-of-its-own), archives and
restores hosts, and leaves servers alone and releases them, `admin` also
forces power actions on claimed hosts and deletes hosts
([roles](authentication.md#roles-and-permissions)). The API itself is
described in [REST API](api.md).

## Listing hosts

```console
$ kubectl get mhost
NAME                 SERVER      ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER     PHASE         AGE
cloud-main-100001    web-01      cloud-main   203.0.113.11   cpx31       fsn1        4       8Gi      on        Available     12d
cloud-main-100002    worker-01   cloud-main   203.0.113.12   ccx33       nbg1        8       32Gi     on        Available     12d
robot-main-2345678   worker-07   robot-main   192.0.2.17     AX41-NVMe   fsn1-dc14   6       64Gi     on        Available     12d
robot-main-2345679   db-01       robot-main   192.0.2.18     AX102       nbg1-dc3    16      128Gi    on        Maintenance   12d
robot-main-2345680   arm-01      robot-main   192.0.2.19     RX170       fsn1-dc14   80      128Gi    on        Available     12d
robot-main-2345681   build-01    robot-main   192.0.2.20     EX44        hel1-dc2    14      64Gi     off       Available     12d
robot-main-2345682   legacy-01   robot-main   192.0.2.21     EX44        hel1-dc2    14      64Gi     unknown   Missing       12d
```

| Column | Field | Notes |
|---|---|---|
| NAME | `metadata.name` | the account's name and the server's ID; kubectl always shows it first |
| SERVER | `status.provider.serverName` | the server's name at the provider ([names](#host-names-and-server-names)) |
| ACCOUNT | `spec.accountRef.name` | |
| IPV4 | `status.addresses.ipv4` | the primary public IPv4 address |
| PRODUCT | `status.provider.product` | the Robot product, the Cloud server type |
| LOCATION | `status.provider.location` | the datacenter or location, lower-cased |
| CORES | `status.hardware.cpu.cores` | physical cores; a cloud server's vCPUs |
| MEMORY | `status.hardware.memory` | |
| POWER | `status.power` | `on`, `off` or `unknown` |
| PHASE | `status.phase` | `Pending`, `Available`, `Maintenance`, `Held`, `Claimed`, `Missing` or `Archived` |
| TYPE | `status.provider.type` | with `-o wide` only: `hetzner-robot` or `hetzner-cloud` |
| RESCUE | `status.waiting.state` | with `-o wide` only: whether the server [waits in the rescue system](#what-the-host-says) |
| AGE | `metadata.creationTimestamp` | since the sync worker created the host |

CORES and MEMORY have no value until meshi knows the hardware: the
details of a new `Pending` host have not been read yet, and a Robot
server whose product is not in Robot's catalog has no hardware until
it is inspected or acquired ([hardware facts](#hardware-facts)). On an
account whose acquisition is on, a host with its hardware known can
still be `Pending`: it is not acquired yet ([acquisition](#acquisition)).

`-o wide` adds the provider type and the rescue system:

```console
$ kubectl get mhost -o wide
NAME                 SERVER      ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER     PHASE         TYPE            RESCUE   AGE
cloud-main-100001    web-01      cloud-main   203.0.113.11   cpx31       fsn1        4       8Gi      on        Available     hetzner-cloud            12d
robot-main-2345678   worker-07   robot-main   192.0.2.17     AX41-NVMe   fsn1-dc14   6       64Gi     on        Available     hetzner-robot   Ready    12d
...
```

Other ways to list:

- `kubectl get mhost -w` keeps the table open and prints hosts as they
  change.
- `kubectl get meshi` lists accounts, hosts and OS profiles together;
  `kubectl get cluster-api` lists them with every other Cluster API object.
- `kubectl get mhost --show-labels` adds the labels.

### Host names and server names

A host has two names. Its object name, `<account>-<server ID>`
(`robot-main-2345678`), is the one Kubernetes knows: it is unique in
the namespace and never changes, so kubectl, the API's paths and
scripts use it. The server's name at the ISP, `worker-07`, is the one
people know: meshi reads it again at every sync into
`status.provider.serverName`, shows it in the SERVER column right after
NAME, and the UI shows it first.

The object is not named after the server because a Kubernetes name
cannot change, while server names can: they repeat across accounts (two
accounts may each have a `web-1`), Hetzner Robot lets a server have no
name or one with spaces and capitals, and a server renamed at the ISP
would need a new object. So a rename at the ISP changes only the SERVER
column and the UI's title, at the next sync.

A Robot server without a name has no server name in meshi: its SERVER
column is empty and the UI shows it by its object name. (ump gives such
a server its number as its name; meshi drops that, and also a name that
is the server's own number, since the object name and the ID show it
already.)

Find a host by its server's name with a field selector; it matches
exactly, and may find a host in each account that uses the name:

```console
$ kubectl get mhost --field-selector status.provider.serverName=worker-07
NAME                 SERVER      ACCOUNT      IPV4         PRODUCT     LOCATION    CORES   MEMORY   POWER   PHASE       AGE
robot-main-2345678   worker-07   robot-main   192.0.2.17   AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   12d
```

The API's search (`q`) and the UI's search box find either name.

## Looking at one host

```console
$ kubectl describe mhost robot-main-2345678
$ kubectl get mhost robot-main-2345678 -o yaml
```

`describe` shows the labels, spec, status, conditions and, at the end,
the host's Kubernetes events; `-o yaml` is the whole object, field by
field in the [resource reference](reference.md#meshihost). Single
parts with jsonpath:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.hardware}{"\n"}'
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.lastOperation}{"\n"}'
$ kubectl get mhost robot-main-2345678 \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

`status.details` holds what the provider reports of the server beyond
the listing, in named sections for display: for a Robot server its
contract (product, traffic, paid until, cancellation), hardware,
addresses, features, power state and reset types, and rescue system;
for a Cloud server its server record, type, image, location, networks,
traffic and protection. The UI shows all of it on the host's
page; the API's `GET $API/hosts/default/robot-main-2345678` returns it
with the host.

## Finding hosts

### By system label

The sync worker labels every host with what the server is (the
[system labels](concepts.md#labels)), so label selectors find hosts by
account, provider, ID, kind, location, product and architecture:

```console
$ kubectl get mhost -l meshi.zhurko.de/account=robot-main
$ kubectl get mhost -l meshi.zhurko.de/provider=hetzner-cloud
$ kubectl get mhost -l meshi.zhurko.de/server-id=2345678
$ kubectl get mhost -l meshi.zhurko.de/kind=bare-metal
$ kubectl get mhost -l 'meshi.zhurko.de/location in (fsn1-dc14,nbg1-dc3)'
$ kubectl get mhost -l meshi.zhurko.de/product=AX41-NVMe
$ kubectl get mhost -l meshi.zhurko.de/arch=arm64
```

Label values are case-sensitive: the product is as the provider spells
it (`AX41-NVMe`), the location lower-case.

### By your own labels

Your labels and the accounts' `hostLabels` select the same way, and
everything combines:

```console
$ kubectl get mhost -l role=worker
$ kubectl get mhost -l 'env=prod,role!=db'
$ kubectl get mhost -l 'meshi.zhurko.de/arch=amd64,role=worker,!dedicated'
```

### By phase, power and other status

Phase, power and the other status fields are not labels, so `-l` does
not reach them. Filter the list instead:

```console
$ kubectl get mhost -o json | jq -r '.items[] | select(.status.phase == "Missing") | .metadata.name'
$ kubectl get mhost -o json | jq -r '.items[] | select(.status.power == "off") | .metadata.name'
```

or ask the API, which filters by phase, power, acquisition, [what is on
the disks](#what-is-on-the-disks), [where the server is, seen from the
rescue system](#what-the-host-says), provider, location and account
itself.

### With the API

`GET /api/v1/hosts` takes exact filters (comma-separated lists where
it makes sense), a search and a label selector, all combined:

```console
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?namespace=default&phase=Missing,Pending" | jq -r '.items[].name'
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?provider=hetzner-robot&power=off" | jq -r '.items[].name'
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?phase=Available&rescue=Ready" | jq -r '.items[].name'
$ curl -s -G -H "Authorization: Bearer $TOKEN" "$API/hosts" \
    --data-urlencode 'selector=meshi.zhurko.de/arch=arm64,role=worker' | jq -r '.items[].name'
$ curl -s -G -H "Authorization: Bearer $TOKEN" "$API/hosts" --data-urlencode 'q=ryzen' | jq -r '.items[].name'
```

`q` matches, ignoring case, part of the name, server name, server ID,
addresses, product, location, CPU model or description. The hosts come
by namespace, then by server name (the object's name where it is
empty), as the UI lists them.

```console
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?q=worker-07" | jq -r '.items[] | "\(.name) \(.serverName)"'
robot-main-2345678 worker-07
```

### In the UI

The hosts table has the same search and filters, sorts by any column
and lets you choose the columns; the summary cards above it count hosts
by phase. It shows each host by its server's name, with the object's
name under it where the two differ. The filters and the page (`?page=2`) are in the page's
address, so a link or the browser's Back returns to the same view. See
[web UI](ui.md).

## Maintenance

Maintenance takes a host out of provisioning: its phase becomes
`Maintenance` (unless it is `Missing`, `Claimed` or `Held`), and the
machines of a cluster do not claim it. It does not switch the server off, stop the
host's syncs or refuse operations; you can reboot a host in maintenance
as any other. Put a host in maintenance while you work on it. A server
that is in use is better [left alone](#held-hosts-and-release): that
says who left it alone and why, and ending it needs more than a switch.

```console
$ kubectl patch mhost robot-main-2345679 --type merge -p '{"spec":{"maintenance":true}}'
$ kubectl patch mhost robot-main-2345679 --type merge -p '{"spec":{"maintenance":false}}'
```

`--type merge` is needed: custom resources take no strategic merge
patches. For all hosts that match a selector:

```console
$ kubectl get mhost -l meshi.zhurko.de/location=hel1-dc2 -o name \
    | xargs -I{} kubectl patch {} --type merge -p '{"spec":{"maintenance":true}}'
```

With the API:

```console
$ curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"maintenance": true}' "$API/hosts/default/robot-main-2345679" | jq .phase
"Maintenance"
```

In the UI, the host's page switches maintenance on and off, and the
hosts table does it for the selected hosts.

## Held hosts and release

A server may already run something: an old shop, a backup, a machine a
customer rents. Leave such a server alone, and its host is `Held` until
somebody releases it:

- Nothing is installed on it, whatever else is asked, and no
  [cluster](concepts.md#step-2-hosts-for-clusters) claims it. An
  [install](#installing-an-operating-system) is refused, whatever `force`
  says, also [from the UI](#installing-a-system-from-the-ui): release the
  host first.
- meshi neither inspects nor acquires it by itself. You still can: both
  only read. An [acquisition through the rescue
  system](#acquiring-through-the-rescue-system) is refused, whatever
  `force` says, as it restarts the server: release the host first.
- It stays in the inventory. Its account's syncs go on, and it counts in
  the capacity and the monthly cost.
- Power actions stay allowed, without `force`. In the UI their dialogs
  say first who left the server alone and why.
- Its host cannot be archived or deleted, nor can its account be deleted,
  through the UI or the API.

In the UI, open the host, press **Leave this server alone…** in the menu
behind the three dots, and say why if you like (256 bytes at most). The
hosts table does it for the selected hosts, with one reason for all. With
the API, where `note` may be left out:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "hold", "params": {"note": "runs the old shop"}}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

It is a moment until the host is `Held`. `spec.hold` then says who, since
when and why:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.phase}: {.spec.hold.by}, {.spec.hold.at}: {.spec.hold.note}{"\n"}'
Held: user:bob, 2026-12-17T10:00:00Z: runs the old shop
```

An [install](#installing-an-operating-system) holds its host too, with
the reason `Install`, from its first step on; after it the host stays
`Held` until somebody releases it. Such a host can be installed again.
On a [claimed host](#installing-a-claimed-host) that hold stands beside the
claim, and goes by itself once the install went through.

A host that a cluster [gave back](#giving-a-claimed-host-back) is held with
the reason `GivenBack` where its disks were not erased, or not all of them. The
note says what is known of them. Nothing is installed on it, either, until
somebody released it.

A host that is `Pending`, `Available`, in `Maintenance` or `Missing` can be
left alone. A [claimed host](#claimed-hosts) cannot (what is on it is the
cluster's), nor can an archived one, one with an operation under way, or one that is held
already. The note is in the host's history and in the audit log, so write
no secret there.

Leaving a server alone needs `hosts.operate` and `hosts.update`,
releasing it `hosts.operate` and `hosts.install`: the careful direction
needs less. `operator` and `admin` have all three
([roles](authentication.md#roles-and-permissions)).

### Releasing a host

A release ends the hold: the server is not touched, and its disks stay as
they are. From then on the host is used as every other one. In the UI,
press **Release…** on the host's page: the dialog says whose hold it
ends, what the host's phase is afterwards, and asks what happens to the
disks: *Whoever uses it next decides what happens to them* (the
default), or *They may be erased, by others too, without asking again*
([releasing, and the disks](#releasing-and-the-disks)). With the API:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "release"}' "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

The phase is then what it would be without the hold: `Missing`,
`Maintenance`, `Pending` or `Available`
([phases](concepts.md#phases)); `Pending` also while the host [waits for
a decision](#the-condition-disksfree) about its disks, or while its server
does not wait in the rescue system and [its account wants it
there](accounts.md#servers-that-wait-in-the-rescue-system). Release one host
at a time: there is no release for a selection.

Both work whatever the host's account is, also while it is paused or
gone, and on a host that is `Missing`. When two people ask at once, the
first one counts, and the other is refused (`409`) with who was first.

### Holds and kubectl

`hold` and `release` are operations, so an annotation asks for them too
([with kubectl annotate](#with-kubectl-annotate)). You can also write
`spec.hold` yourself; only `reason` is required
([HostHold](reference.md#hosthold)):

```sh
kubectl patch mhost robot-main-2345678 --type merge \
  -p '{"spec":{"hold":{"reason":"InUse","by":"kubectl:jane","at":"2026-12-17T10:00:00Z","note":"runs the old shop"}}}'
kubectl patch mhost robot-main-2345678 --type json -p '[{"op":"remove","path":"/spec/hold"}]'
```

That is in no audit log of meshi's, and whoever may patch hosts in
Kubernetes may do it, whatever their role in meshi
([security](security.md#what-rights-on-meshis-objects-mean)). Kubernetes
refuses a hold on an archived host, any but an install's (`Install`) on a
claimed one, and a claim or an archive of a held one, whoever writes them.

A hold is part of the host object. `kubectl delete` does not ask for a
release: a held host that is deleted comes back with the next sync
without its hold.

## Claimed hosts

`spec.consumerRef` names the object of a cluster that has the host. Its
phase is `Claimed`, or `Missing` where the account does not list the server
any more. meshi claims a host for a [machine of a
cluster](cluster-api.md#7-clusters-on-your-servers), and for nobody else. Somebody
who may write `MeshiHost` objects can write the field with kubectl too. What is on
the server is the cluster's then:

| What | On a claimed host |
|---|---|
| look, `refresh`, `inspect`, labels, reverse DNS, maintenance | as on any other |
| `power-on`, `power-off`, `power-off-hard`, `reboot`, `reset` | with `force`, which needs `hosts.force`; once the host is [to be given back](#giving-a-claimed-host-back), what starts the server is refused, with `force` too |
| [cancel an operation](#cancelling-an-operation) | needs `hosts.force` besides the operation's own permission; nobody cancels a give-back |
| [a terminal](security.md#the-terminal) | with the host's name typed |
| `install` | refused to everybody, with `force` too, by the API and by the host controller; the controller lets the [machine that claimed the host](#installing-a-claimed-host) through |
| `acquire-rescue`, `hold`, `release` | refused, with `force` too, by the API and by the host controller |
| a decision about the disks, or taking one back | refused by the API |
| setting [a login of the server's own](#a-server-with-a-login-of-its-own), and so confirming a host key | as on any other; refused by the API while its cluster's install is asked for, runs, or left the host held |
| archive or delete the host, or delete its account | refused by the API; one that is deleted with kubectl stays until it was given back |

Kubernetes refuses an archive of a claimed host, and any hold but an
install's, whoever writes them. It does not refuse a change of its
`MeshiHostDisks`: do not do that with kubectl.

Delete the machine's `Machine` to get the server back: meshi orders the
[give-back](#giving-a-claimed-host-back) then. Who claimed a host with kubectl gives
it back with kubectl too.

**Where the machine is gone**, the host stays claimed and the server runs on. meshi
looks once a minute, and the host's condition `ConsumerFound` is `False` then. The
host's page says it below **Claimed by**: `its machine clusters/first-abc is gone, and
nothing was erased: the server may still run it`, with the command that gives the
host back. Only a person decides that
([troubleshooting](troubleshooting.md#a-claimed-host-says-that-its-machine-is-gone)).

### Installing a claimed host

A claimed host is installed only for the machine that claimed it. A [machine of a
cluster](cluster-api.md#the-install) asks for that by itself.
Whoever may write `MeshiHost` objects and Secrets in Kubernetes can do both too,
claim a host and have it installed. The machine that they name need not exist:
the install compares the name only. The API gives such a name to nobody, no user and
no token, and refuses the install to everybody.

By hand it goes like this, and only in the name of a machine in a namespace that is
[not listed](cluster-api.md#list-a-namespace), or meshi's own machines and you get in
each other's way. Claim an `Available` host, make the Secret with the [machine
configuration](#talos), and annotate the host:

```sh
ns=default
host=robot-main-2345678
id=$(openssl rand -hex 8)
kubectl -n "$ns" patch mhost "$host" --type merge -p '{"spec":{"consumerRef":{
  "apiVersion":"infrastructure.cluster.x-k8s.io/v1alpha1","kind":"MeshiMachine","namespace":"clusters","name":"first-abc"}}}'
kubectl -n "$ns" create secret generic "$host-install" \
  --from-file=machineConfig=worker.yaml --from-literal=operation="$id"
request=$(printf '{"id":"%s","action":"install","requestedBy":"%s","requestedAt":"%s","params":{"profile":"%s","hostname":"%s"}}' \
  "$id" "machine:clusters/first-abc" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" talos-1.15 first-abc)
kubectl -n "$ns" annotate mhost "$host" "meshi.zhurko.de/operation=$request"
```

- **`requestedBy`** is `machine:<namespace>/<name>`, letter by letter as
  `consumerRef` has it, whose `kind` is `MeshiMachine`. Anybody else is refused,
  whatever `force` says: `robot-main-2345678 is claimed by MeshiMachine
  clusters/first-abc, and machine:clusters/first-abd asked for the install: it
  runs only for the machine that claimed the host`.
- **The system** is [Talos](#talos). No other one is installed this way.
- **The decision.** Disks that look empty need none. For others somebody
  [decides](#what-happens-to-a-servers-disks) before the claim, and the request
  has the hash as the parameter `decision`. Where the account's rule for [new
  servers](#a-new-server-that-meshi-moves-there-by-itself) decided, that becomes
  the machine's own decision as the install starts. So a second attempt with the
  same hash is not refused while the server is in the rescue system. Each attempt
  looks for itself whether it is there, also where nothing answered during the one
  before. While nothing answers it is refused, and once the server runs its old
  system again, as nobody saw what that did since: `only the account's rule for new
  servers decided about ...`. Where nothing answers before the decision is the
  machine's own, the server counts as a new one no more, and somebody decides after
  the claim.
- **The Secret** is yours: delete it when the install has ended.

The [steps](#its-steps) are those of every install of Talos. This is different:

- **The claim has to stand.** meshi compares it at every step. Where it ended,
  or another machine has it, the install stops: `the claim of
  machine:clusters/first-abc on robot-main-2345678 ended during the install`.
  Before the installer starts nothing is written, and the host is not held.
  Later the host stays held, and an installer that runs already goes on to its end
  in ump's rescue system.
- **No volume of the provider** is a cluster's. Where the decision has the install
  write to one, nothing is written: `The decision erases 104233445, which is not the
  server's own disk: a cluster takes no volume of the provider`.
- **A disk that the install leaves alone has to look empty**, right before the
  first write: also a USB disk or a volume of the provider. What nobody can tell
  counts as data. Else nothing is written: `The install leaves a disk alone that
  does not look empty: ...`, with what is there.
- **What the cluster takes is written down first.** Before anything is sent or
  written, `status.claimed` of the host's `MeshiHostDisks`
  ([DisksClaimed](reference.md#disksclaimed)) names the server's own disks and the
  partition tables that the installer makes. Where that cannot be written, the
  install stops, and nothing was written. Later installs of the same machine only
  add to it, and no install takes it away.
- **The node gets a provider ID**, `meshi://hetzner-robot/2345678` here, in
  Talos's configuration of the kubelet. A file that has another one is refused.
- **The hold** (`Install`) stands beside the claim while the install runs. It
  goes when the install went through or wrote nothing. After one that failed
  while writing it stays: the server is half written, and the machine's next
  install goes on from there.
- **Persons.** To cancel it takes `hosts.force`. Nobody sets a login for the server
  through the API meanwhile, nor while the hold is there: the host key of a server that
  is being installed is not a person's to confirm.

### Giving a claimed host back

A claim ends when the server was given back. The order for that is in
`spec.giveBack` of the host. meshi's host controller does the rest: it stops the
cluster's system, erases what that left on the disks, and ends the claim. For a
machine of a cluster meshi writes the order [as its `Machine` is
deleted](cluster-api.md#when-a-machine-goes). For a host whose machine is gone, and
for one that somebody claimed with kubectl, a person orders it:

```sh
kubectl patch meshihost robot-main-2345678 --type merge -p '{"spec":{"giveBack":{"disks":"Erase","by":"anna","provisioned":true}}}'
```

**Drain the node first**: the server is reset without a shutdown. Then watch it:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.giveBack.state}, {.status.giveBack.done} of {.status.giveBack.total} bytes: {.status.giveBack.message}{"\n"}'
Erasing, 1240000000000 of 4000787030016 bytes:
```

In the UI it stands below **Claimed by** on the host's page: `being erased, 31 %`.

| In `spec.giveBack` | What it says |
|---|---|
| `disks` | `Erase`: the cluster's disks are erased, and the host can be used again. `Keep`: nothing on them changes; the server is switched off, and the host is `Held` for a person. Kubernetes refuses to change it later |
| `by` | who orders it, free text; the history and the audit log name them |
| `at` | when, if you like |
| `provisioned` | the cluster's system ran there. It matters only where the record of its disks is lost: then the server is switched off, and not taken for one that nothing was written to |
| `thenHold` | a note of up to 256 characters, such as `one drive is to be replaced`: the host ends `Held` with it, also when its disks were erased. It stands whole in the note of the hold, behind what meshi knows of the disks. Where there is no room for both, what meshi knows is cut there or left out; `status.giveBack.message`, the history and the audit log have all of it |
| `giveUp` | a person ends a give-back that [does not get through](#when-a-give-back-does-not-get-through) |

An install of the cluster that still runs is cancelled first; every other
operation is waited for. Then it depends on what meshi knows:

| What meshi knows | What it does |
|---|---|
| an install of this machine wrote down which disks it took (`status.claimed` of the host's `MeshiHostDisks`), and the order says `Erase` | erases these disks, as below |
| the same, and the order says `Keep` | presses the power button, and switches the server off hard where it is not off after 15 minutes. The host is `Held`: `its disks were kept: the old node of clusters/first-abc runs again when the server starts from them` |
| there is no such record, but the order says `provisioned`, an install of the cluster did not finish, or the claim is no `MeshiMachine`'s | switches the server off as well, **whatever runs on it**: without the record nothing says whose system that is. The host is `Held`: `nobody knows any more which of its disks clusters/first-abc took, so nothing was erased` |
| none of that | the cluster wrote nothing to the server: the claim ends, and the server is neither restarted nor erased. One that an install left in ump's rescue system is started into the ISP's, and waits there |

**Somebody else's system may run there by now.** So with a record meshi tries to log
in to the system that runs before it restarts the server or switches it off, for
`Erase` and for `Keep`. After an install of Talos, which lets nobody in, it tries
that only with [a login of the server's own](#a-server-with-a-login-of-its-own).
Where meshi gets in, it compares the disks with what the cluster left
([below](#what-is-erased)). If something else is there, the server goes on as it is,
and the host is `Held`. Where it gets in and cannot read the disks, or has nothing to
ask with, as the account has lost its SSH key, it does nothing to the server: the try
failed, and the message says why.

**An erase goes like this:**

1. meshi restarts the server into the ISP's rescue system, and compares the disks
   with what the cluster left.
2. The partition tables are overwritten, then the small partitions, where Talos
   has its keys. From here on nothing starts from these disks, and
   `status.giveBack.stoppedAt` says since when.
3. The disks are erased as a whole, side by side, and read back.
4. meshi looks at the disks and the hardware once more. The disks have to be
   empty. The rescue system is disarmed, and the server waits in it, ready for
   an install ([what waiting means](#a-server-that-waits-in-the-rescue-system)).
5. The claim ends. What was decided about the disks before goes too, and
   the cluster's record of them. The host is `Available`, or what it would be
   without a claim: `Pending` where another disk has data, for example.

`status.giveBack` stays after the end, until the next one:

| `state` | |
|---|---|
| `Stopping` | the cluster's system may still run, or start again |
| `Erasing` | it cannot start any more, and the disks are being erased |
| `Waiting` | meshi does nothing with the server now; `message` says what it waits for, or why the last try failed, and `nextAt` when the next one is. Whether the cluster's system has stopped is in `stoppedAt` |
| `Ended` | the claim is gone; `message` says what became of the disks |

`stoppedAt` is there as soon as one of these is sure: nothing starts from the
disks any more, the ISP says that the server is off, the account does not list
the server any more, or the give-back ended.

From the order on, `power-on`, `reboot` and `reset` are refused, with `force` too:
they would start the cluster's system again. While meshi works on the server
it takes no other operation. The order cannot be taken back while the claim is
there, nor can the claim be changed: `an order to give a host back goes only
together with the claim`.

#### What is erased

**Only disks that the cluster took**: the server's own disks as its installs
wrote them down before their first write, found again by their serial numbers,
wherever they are plugged in now. A new mainboard changes nothing. What is never
erased: a disk that came later, a disk on the network or on USB, a volume of
the provider, and a read-only disk.

A disk **without a serial number**, as some virtual servers have them, is known only
by its size and its partition table. It is erased where it has the table that it had
before the cluster's first install, or one that an install made. Any other one may have
come in its place: it is named, and not erased. One that looks empty is named as well
where the cluster's system ran: `it looks empty, but has no serial number, so it was not
overwritten`. The host is `Held` in both cases.

**Only while they still hold what the cluster left.** A server's number says
nothing about its disks: somebody may have restored a backup or installed another
system since. So one of these has to be true, or nothing is written:

- The disk with the cluster's system still has the partition table that one of
  its installs made. Talos keeps it, also when it is upgraded. The other disks of
  the record then count as the cluster's, whatever it put there.
- All disks of the record are empty.
- The machine's last install did not go through, and nothing is there but what it
  wrote, or, if it wrote nothing, what was there before it. What came later has another
  partition table, or names that the installer does not leave, such as those of
  partitions or of LVM. Once the installer may have written, a partition table from
  before counts as later too, on whichever of these disks it is: the installer wipes
  them all before it makes a new one, so somebody put it back. What came later is not
  erased for that install, also where the decision for it allowed to erase anything.
  An install that was cut off in the middle of that wipe looks the same: its host is
  `Held` too.
- An erase of these disks had begun, and nobody put another partition table,
  partitions or LVM on the system's disk since.

And **no other operating system** may be there: none on a disk of the record that the
cluster did not leave on it, and none that runs from another disk.

Else the host is `Held`: `there is something else on it than clusters/first-abc
left: nothing was erased`, with the name of the other system where meshi knows it, as
in `(Debian 13 on V1G0AAAA)`. None of the disks is erased then, also not one that has
the cluster's system still. The server stays in the rescue system, or,
where meshi saw that in the system that runs, is not restarted at all. Look at its
disks, and [release](#releasing-a-host) it.

**A disk that is missing** is named, and the others are erased. The host is
`Held` then: `not in the server any more, and not erased: V1G0AAAA: may hold the
secrets of clusters/first-abc`.

**What erased means.** Each disk is told to discard everything (TRIM). That counts
only when it is read back, past every cache: the small partitions as a whole, the
beginning, the end, and samples of the places that held data. Where one byte there
is not zero, where the disk knows no discard, and where nothing would prove one,
the whole disk is overwritten with zeros and read back. So `erased, and read back
empty` is what meshi says, and no more: a drive may keep copies in blocks that it
has put aside, which only a laboratory reads.

#### How long it takes

With a discard, seconds to minutes. A hard disk is overwritten whole: about 6
hours for 4 TB and 20 hours for 16 TB, which is reckoned from the speed of such
disks. An SSD that takes no discard is overwritten too, faster.

The erase runs in the rescue system by itself. meshi asks once a minute how far
it is, and works on other hosts meanwhile. It goes on when meshi is restarted or
updated; after a restart of the server it goes on from where it was. One try has
72 hours; the next one goes on as well.

#### When a give-back does not get through

After a try that failed meshi tries again: after 1, 5 and 15 minutes, then every
hour, without end. The host stays claimed, and `status.giveBack.message` says
why. If the cluster's system could still start, the server is switched off hard
meanwhile. Where the account is paused or was deleted, or does not list the
server any more, meshi waits, and the message says for what. (A try that has begun
goes on while its account is paused.)

- **Each try restarts the server.** Where the rescue system does not start, the
  server may start from its disks, and the cluster's system runs again for some
  minutes, until meshi sees that and has the server switched off. `stoppedAt` stays as
  it is then. So delete the node from its cluster, and do not only drain it.
- **Where the ISP does not say whether the server is on**, meshi has its power button
  pressed only if something answers at its address, as the button would start a server
  that is off. It has the server switched off hard, but nobody says that it went off:
  the host stays claimed until you have looked at the server, and give up.

Only a person ends that, with the claim:

```sh
kubectl patch meshihost robot-main-2345678 --type merge -p '{"spec":{"giveBack":{"giveUp":true}}}'
```

meshi ends an erase that runs first, or has the server switched off hard. The host
is `Held` then, with what is known of its disks: `not erased: may hold the
secrets of clusters/first-abc; 1 of 2 disks is done, V1G0AAAA to 31 %`. Where
nobody could make sure of the server, the note says so too: `an erase may still run
there`, or `its old node may still run`. See to it at the ISP before you use the
server. Until the claim has ended you can take that back with `"giveUp":false`: that
try fails, and the next one goes on with the erase.

What can stand in the way, and what to do, is in
[troubleshooting](troubleshooting.md#a-claimed-host-is-not-given-back).

#### When the host or its account is deleted

meshi keeps the finalizer `meshi.zhurko.de/claimed` on every claimed host. A host
that is deleted with kubectl therefore stays, claimed, and so does the host of an
account that is deleted: its record of the disks would go with it, and
nobody would know of the system that still runs there. The host says so in the event
`DeletionWaits` and in the condition `Deleting`: `it goes once its server was given
back: order that in spec.giveBack`. Order the give-back as above; the object goes with
the claim, and `kubectl delete` waits until then. An
account that is gone has to be created again with the same name and its Secret, as
meshi cannot reach the server without it, or you give up. Until that host has
gone, the new account shows `Synced` as `False` with its name and `it goes once it
was given back`; its other hosts are synced. The first sync after that makes the
host anew.

Do not take the finalizer off by hand: nothing would be stopped or erased.

#### Taking a claim away by hand

Where you know what is on the server, you can also end a claim without giving
the host back. Nothing is stopped or erased then:

```sh
kubectl patch mhost robot-main-2345678 --type merge -p '{"spec":{"consumerRef":null,"giveBack":null}}'
```

- The cluster's system goes on running. Switch the server off if its node is not
  to come back.
- Where its cluster had it installed, its disk keeps the machine configuration
  with the cluster's secrets, and what the node stored
  ([security](security.md#the-machine-configuration-of-talos)). The next install
  that erases writes over a part of it only.
- The host is `Pending` then until somebody decided about its disks, like every
  server [that Talos was installed on](#a-server-without-ssh). A decision from
  before the claim does not count, also not one that freed the host. After an
  install that failed while writing it is `Held` until somebody releases it.
- What somebody decided about the disks of a host that its cluster installed
  nothing on still stands.
- `status.claimed` stays as the record of which disks the cluster had. The next
  give-back of the same machine goes by it, and another machine's install
  replaces it.
- Where the host was being given back, meshi ends an erase that runs, and does no
  more to the server. `status.giveBack` says that the claim was taken away by hand,
  and whether the disks were erased in part: they may hold the cluster's secrets
  then.

The host needs no [release](#releasing-a-host), unless an install of its cluster
left it held: nobody holds it. The API refuses one then (`409`, `... is not
held`). One that is asked for with kubectl takes away what was decided about
the disks, or, with `disks` `free`, decides anew that they may be erased.

## Descriptions

`spec.description` is free text for the operators, up to 1024
characters (characters, not bytes: `é` is one):
why a host is in maintenance, what it is used for. The UI shows it and
the API's search finds it.

```console
$ kubectl patch mhost robot-main-2345679 --type merge \
    -p '{"spec":{"description":"disk 2 replaced on 2026-12-10, burn-in until 2026-12-14"}}'
$ curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"description": ""}' "$API/hosts/default/robot-main-2345679" > /dev/null
```

The second command clears it again.

## Your price and your date

Each host has a price and a date it has been yours since. By default
they come from the ISP and from meshi:

- **The price** is the provider's (`status.price`). Hetzner Cloud states
  the price of each server type; Hetzner Robot states none, so a Robot
  host has no price.
- **The date** is the day meshi first saw the server in a listing (the
  UTC date of `status.firstSeen`). For a server you had before meshi,
  that is the day you added its account.

Set your own where these are wrong or missing: `spec.price` and
`spec.since`. They win over the provider's price and first seen
everywhere: on the host's page, in the hosts table, in the API and in
the monthly cost. meshi never writes them, so syncs keep them. The UI
marks them `yours`; the API says `"source": "manual"` and
`"sinceSource": "manual"`.

```console
$ kubectl patch mhost robot-main-2345678 --type merge \
    -p '{"spec":{"price":{"amount":"39.90","currency":"EUR","period":"month"},"since":"2024-03-01"}}'
$ kubectl patch mhost robot-main-2345678 --type merge -p '{"spec":{"price":null,"since":null}}'
```

The second command removes both: the host shows the provider's price
(if it states one) and first seen again.

- `amount` is a string in Kubernetes: quote it, `"39.90"`. A number is
  refused. It has at most 6 decimals and no sign. `currency` is three
  capital letters, `period` is `month` or `hour`; all three are needed.
  `since` is a date, `YYYY-MM-DD` ([PriceSpec](reference.md#pricespec)).
- Use the same kind of price as the provider: Hetzner's are net,
  without VAT. meshi does not convert currencies; the monthly cost has
  one total per currency. Hourly prices count 730 hours a month.

With the API, where `amount` is a number and `null` removes:

```console
$ curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"price": {"amount": 39.90, "currency": "EUR", "period": "month"}, "since": "2024-03-01"}' \
    "$API/hosts/default/robot-main-2345678" | jq '{price, providerPrice, since, sinceSource}'
$ curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"price": null, "since": null}' "$API/hosts/default/robot-main-2345678" > /dev/null
```

The API answers `422` naming the field (`price.amount: ...`,
`since: ...`); it also refuses a date after today. Both need
`hosts.update` in the host's namespace. In the UI, the host's page has
**Price** in the Server panel and **Since** in the Timeline panel, each
with a pencil to change it ([a host's page](ui.md#the-panels)).

- Keep each host's price and date in one place. If a GitOps tool
  applies them from Git, a change in the UI or the API is overwritten
  at its next sync, or conflicts with it.
- Like labels, they are part of the host object: [deleting a
  host](#removing-a-host) loses them. A host the next sync brings back
  is first seen again that day, so set its date again.
- The MeshiHost CRD in the cluster must be as new as meshi. With older
  CRDs the API answers `500` and names the CRD
  ([upgrade](install.md#crds-and-new-fields)).

## Labels

Label hosts the way you will want to select them, here and for step
2's host selectors:

```console
$ kubectl label mhost robot-main-2345678 role=worker
$ kubectl label mhost robot-main-2345678 role=db --overwrite
$ kubectl label mhost robot-main-2345678 role-
$ kubectl label mhost -l meshi.zhurko.de/product=AX41-NVMe role=worker
```

The last command labels every host the selector matches. The API
merges label changes: a value sets a label, `null` removes it, labels
you do not name stay.

```console
$ curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"labels": {"role": "worker", "old": null}}' "$API/hosts/default/robot-main-2345678" | jq .labels
```

- Keys under `meshi.zhurko.de/` are meshi's [system
  labels](concepts.md#labels). The API refuses them (`422`). Do not set
  or remove them with kubectl either: the sync worker sets them back to
  what it observes at the next sync.
- A label every host of an account should have belongs in the
  account's `spec.hostLabels` ([ISP
  accounts](accounts.md#account-settings)), not on each host. Do not
  use the same key there and on single hosts: at every sync the
  account's value replaces the host's. The sync worker notes the keys
  it put from `hostLabels` in the host's `meshi.zhurko.de/host-labels`
  annotation, so that it can remove those the account no longer has;
  leave that annotation alone.
- Labels you set are part of the host object: [deleting a
  host](#removing-a-host) loses them, even if the next sync brings the
  host back.

## Operations

An operation is a request written into the host's
`meshi.zhurko.de/operation` annotation; meshi's host controller runs
it, records the outcome in `status.lastOperation` and removes the
annotation ([concepts](concepts.md#operations)).

### What each action does

| Action | `hetzner-robot` | `hetzner-cloud` | Needs |
|---|---|---|---|
| `refresh` | reads the server's record from Robot (contract, addresses, features, power state and reset types, rescue system), its product's hardware from Robot's product catalog and the [reverse DNS](#reverse-dns) entries of its addresses | reads the server from the Cloud API (type, image, location, networks, traffic, protection, reverse DNS entries) and its server type's hardware | the provider's `describe` capability |
| `inspect` | logs in over SSH, reads the hardware ([hardware facts](#hardware-facts)) and looks at [what is on the disks](#what-is-on-the-disks), with read-only commands | the same | inspection settings on the account, or [a login of the server's own](#a-server-with-a-login-of-its-own) |
| `acquire` | logs in over SSH, reads the hardware and the health of the disks and looks at what is on them, with read-only commands, and checks the hardware against what Robot's catalog names ([acquisition](#acquisition)); asks Robot for it only when no refresh has read it yet | the same, against the hardware the Cloud API names | the same as `inspect` |
| `acquire-rescue` | arms Robot's rescue system with the account's SSH key, has the server's system shut down, starts the server into the rescue system, reads there what `acquire` reads, and starts the server from its disks again ([acquiring through the rescue system](#acquiring-through-the-rescue-system)), or with the parameter `then=wait` leaves it there ([a server that waits in the rescue system](#a-server-that-waits-in-the-rescue-system)) | the same with Hetzner Cloud's rescue system | the `rescue` and `power` capabilities, an SSH key on the account (not a password only), on Hetzner Cloud also that it [trusts a rescue system's first host key](accounts.md#a-rescue-systems-first-host-key), an IPv4 address, a host that is listed and not claimed, the host's name to confirm, and the permission `hosts.update` besides `hosts.operate` |
| `accept` | takes a host that is not acquired as it is, for the reason its `note` gives ([accepting a host](#accepting-a-host)); asks neither the server nor Robot anything | the same | a host that waits for its acquisition, failed it or is ruled out, the parameter `note`, and the permission `hosts.update` besides `hosts.operate` |
| `power-on` | presses the power button; nothing when the server is on | the `poweron` action | the `power` capability |
| `power-off` | presses the power button, which asks the operating system to shut down (ACPI); nothing when the server is off | the `shutdown` action (ACPI) | the `power` capability |
| `power-off-hard` | holds the power button, which cuts the power; nothing when the server is off | the `poweroff` action, which cuts the power | the `power` capability |
| `reboot` | Robot's software reset (`sw`), which asks the operating system to reboot; a server that is off is switched on instead | the `reboot` action (ACPI) | the `power` capability |
| `reset` | Robot's hardware reset (`hw`); a server that is off is switched on instead | the `reset` action (hard) | the `power` capability |
| `hold` | leaves the server alone, for the reason its `note` gives: the host is `Held` ([held hosts](#held-hosts-and-release)); asks neither the server nor Robot anything | the same | a host that is neither claimed nor held, and the permission `hosts.update` besides `hosts.operate` |
| `release` | ends the hold of a held host; the server and its disks stay as they are ([releasing a host](#releasing-a-host)); asks neither the server nor Robot anything | the same | a held host that is not claimed, and the permission `hosts.install` besides `hosts.operate` |
| `set-rdns` | sets, changes or removes the reverse DNS entry of one address with Robot's `/rdns` API, then reads the account's entries again | the `change_dns_ptr` action; removing the entry of an IPv4 address gives it Hetzner Cloud's default name again | the `rdns` capability, the parameters `ip` and `name`, and the permission `hosts.update` besides `hosts.operate` ([reverse DNS](#reverse-dns)) |
| `give-back` | takes a claimed server out of its cluster: starts it into Robot's rescue system, erases there what the cluster left on its disks and leaves it there, or has it switched off, and ends the claim ([giving a claimed host back](#giving-a-claimed-host-back)) | the same with Hetzner Cloud's rescue system | nobody asks for it: meshi does by itself, once `spec.giveBack` of a claimed host orders it; to erase, the same of the account and the server as `acquire-rescue` |
| `install` | arms Robot's rescue system with the account's SSH key, restarts the server into it, starts ump's rescue system there, compares the disks with the decision about them once more, writes a new system from an [OS profile](profiles.md) to the disks the decision names, and starts it ([installing an operating system](#installing-an-operating-system)) | the same with Hetzner Cloud's rescue system | the `rescue` and `power` capabilities, an SSH key on the account, on Hetzner Cloud also that it [trusts a rescue system's first host key](accounts.md#a-rescue-systems-first-host-key), an IPv4 address, a host that is listed, not claimed and not left alone, the parameters `profile` and `hostname`, the host's name to confirm, and the permission `hosts.install` besides `hosts.operate` |

Both Hetzner providers have the `describe`, `power`, `rescue` and
`rdns` capabilities (see the account's `status.capabilities`). A
[Hetzner Cloud token](accounts.md#create-an-api-token) needs Read &
Write permission for the power actions, `acquire-rescue`, `install` and
`set-rdns`; with a Read token the account lists and refreshes, power
actions and `set-rdns` fail with Hetzner's message, and
`acquire-rescue` and `install` fail with one of meshi's that says so.

Robot accepts a power action and returns, and the server then takes its
time; on Hetzner Cloud meshi follows the action until Hetzner reports it
finished. After a power action meshi reads the server's power again; if
a Robot server has not changed yet, the next sync shows where it ended.

`refresh`, `inspect` and `acquire` only read, and `accept`, `hold` and
`release` change nothing but meshi's own record. Power actions act on
the server whatever runs on it: `power-off-hard` and `reset` do not let
the operating system shut down. `acquire-rescue` presses the power button as
`power-off` does, starts the server into the rescue system once it is off, and
resets it back to its disks, unless it is to stay there. It writes nothing on
its disks. `install` resets the server twice, or restarts it once where it
[waits in the rescue system](#an-install-on-a-server-that-waits), and
writes to the disks its decision names. `give-back` resets the server into the
rescue system without a shutdown, and erases the disks that the cluster took.
`set-rdns` changes one entry at the ISP and nothing on the server.

### When an operation is refused

The API refuses a request at once:

| Answer | When |
|---|---|
| `403` | the caller lacks `hosts.operate` in the host's namespace, `hosts.update` for `set-rdns`, `accept`, `acquire-rescue` and `hold`, `hosts.install` for `install`, `release` and an `inspect` with `folders`, or `hosts.force` for a request with `force`; the answer names the permission and the namespace |
| `404` | the caller may not read the host's namespace: the host is not found, as if it did not exist |
| `409` | the host has a request that is not done yet (its annotation is there); for an `acquire-rescue` that [waits for its turn](#one-move-after-another): `meshihost default/robot-main-2345678 has an acquire-rescue request (id ...) that waits for its turn and has not started: withdraw it, then ask again`. A move, an install, a power action or a `hold` [takes the place](#when-a-server-that-waits-restarts) of one that meshi asked for itself |
| `409` | the host cleans up after an operation of several steps that was cancelled (its request is gone) (`... is cleaning up after <action>; wait for it`) |
| `409` | a power action on a [claimed host](#claimed-hosts) without `force`; `acquire-rescue` and `install` on a claimed host, with `force` too |
| `409` | `power-on`, `reboot` and `reset` on a host that is [to be given back](#giving-a-claimed-host-back) (`... is being given back, and reboot would start the cluster's system on it again: ...`), with `force` too; every other action while meshi works on it (`... is being given back, and takes no other operation while meshi works on it: its disks are being erased, 31 %`); and cancelling the give-back |
| `409` | `acquire-rescue` on a `Missing` host; `install` on one the account does not list (`meshiaccount default/robot-main does not list the server of worker-07; install needs it listed`) |
| `409` | the host's account is paused, or does not exist; not for `hold` and `release` |
| `409` | `accept` on a host that neither waits for its acquisition, nor failed it, nor is ruled out (`... needs no accept: it is acquired`) |
| `409` | `hold` and `release` on a claimed host (`... is claimed by ...: what is on it is the cluster's`), with `force` too; `hold` on one that is held already (`bob left worker-07 alone on 17 Dec: it is in use`) |
| `409` | `acquire-rescue` or `install` on a host that somebody left alone (`bob left worker-07 alone on 17 Dec: it is in use. Release it first`), with `force` too |
| `409` | `install` on a host that waits for its acquisition, failed it or is ruled out (`worker-07 is Pending: acquire or accept it first`), or one whose details nobody has read yet |
| `409` | `install` where the [decision about the disks](#what-happens-to-a-servers-disks) does not let it: nobody decided about a server with data (`worker-07 has data, and nobody decided what happens to it`), or about one whose disks looked empty until an install wrote to them (`an install wrote to the disks of worker-07 since meshi last looked at them: look again, or decide without a look`), the request names no decision and there is one (`anna decided about worker-07 2 minutes ago: install with that decision`), or another one than there is (`anna decided something else about worker-07 2 minutes ago`), the decision was taken back, it no longer holds (the condition's message, as for `Changed` and `RunOut`), or another install has taken it |
| `409` | `install` where the decision [keeps the data](#keeping-the-data), on a server that [waits in the rescue system](#a-server-that-waits-in-the-rescue-system) and whose old system [did not shut down before that](#keep-on-waiting), as far as meshi knows (`worker-07 waits in the rescue system, and an install that keeps its data cannot start there: nobody knows whether its old system was shut down cleanly: ...`, and what to do) |
| `409` | `release` on a host that is neither held nor claimed (`... is not held`, and who released it last) |
| `409` | `release` with `disks=free` on a host whose disks nobody looked at (`nobody has looked at the disks of worker-07: look at it first, or release it with disks=ask`), whose disks looked empty until an install wrote to them (`an install wrote to the disks of worker-07 since meshi last looked at them: look at it first, or release it with disks=ask`), or whose disks cannot all be erased |
| `422` | `release` with `disks=free` on a host whose [data somebody decided to keep](#keeping-the-data) (`a server whose data is kept is not for others: take the decision about the disks of worker-07 back first, or release it with disks=ask`) |
| `409` | `hold` or `release` while an operation is requested or under way (`an operation is under way on worker-07: cancel it or wait for it`, and which, asked for by whom) |
| `422` | an action that is not one of the fourteen that somebody may ask for; `give-back` (`action: nobody asks for give-back but meshi itself, once spec.giveBack of a claimed host orders it`) |
| `422` | `acquire-rescue` and `install` without the host's name in `confirm` (`confirm: type the host's name to confirm (robot-main-2345678)`), and `release` with `disks=free` without it where something known is lost |
| `422` | `params` the action does not take: any for an action other than `set-rdns`, `accept`, `hold`, `release`, `inspect`, `acquire-rescue` and `install`, or another name than theirs; a `set-rdns` without both `ip` and `name`, an `accept` without a `note`; a `release` whose `disks` is neither `ask` nor `free`, an `inspect` whose `folders` is not `true`; an `acquire-rescue` whose `then` is neither `wait` nor `back`, or whose `hard` is not `true`; an `install` without `profile` or `hostname`, with a `hostname` that is none, a `profileSource` other than `published` and `own`, a `decision` that is no hash, or a `networkFromConfig` that is not `true` |
| `422` | an `install` whose profile cannot be installed on the host: one the storage does not publish, or the namespace does not have, one that does not resolve, one for another architecture than the server's, or one ump's installer does not cover (the profile's reason, as the [list of profiles](profiles.md#whether-a-profile-can-be-installed) shows it); where the decision [keeps the data](#keeping-the-data), also one whose system cannot take the old one's place (`NixOS cannot be put into existing partitions yet: choose disk by disk`) |
| `422` | an `install` of [Talos](#talos) without a machine configuration, or with one that ump cannot read, that names the host otherwise, or whose network does not name the server's address; and a machine configuration for another system or another action ([the answers](api.md#hosts)) |
| `409` | an `install` of [Talos](#talos) whose decision gives it more than one disk, or while a Secret `<host>-install` is there that somebody made by hand |
| `422` | an `accept` or a `hold` whose `note` is longer than 256 bytes, or has control characters |
| `422` | a `set-rdns` whose `ip` is not one of the host's public addresses, or whose `name` is no host name |
| `422` | `inspect` or `acquire` on a host that meshi has nothing to log in to with: its account has no inspection settings and it has no [login of its own](#a-server-with-a-login-of-its-own), or that login uses the account's key and the account has none |
| `422` | `acquire-rescue` or `install` on a host without an IPv4 address, of an account without an SSH key, or of a Hetzner Cloud account that does not [trust a rescue system's first host key](accounts.md#a-rescue-systems-first-host-key) |
| `422` | an action whose capability the account's provider lacks (`describe` for `refresh`, `power` for the power actions, `rescue` and `power` for `acquire-rescue`, `rdns` for `set-rdns`); checked once the account has synced and reported its capabilities |

A request written with kubectl skips these checks, and meshi's
permissions too: whoever may patch the host in Kubernetes may ask for
any action, `set-rdns`, `acquire-rescue` and `install` included, the
latter two without the name to confirm. The host controller checks the
request itself (the action, its parameters, the address, the capability,
for `acquire-rescue` and `install` also that nobody claimed the host or
left it alone, and what its account needs; an `install` runs on a claimed host
for [the machine that claimed it](#installing-a-claimed-host); for `hold` and
`release` that nobody claimed it; for `install` the decision
about the disks and the profile, and the disks again right before the
first write), and a request it refuses ends as `Failed` with a message
saying why. The exception is a paused account: there the
request waits as `Pending`, with a message saying so, and runs once you
resume the account; a `hold` or a `release` runs at once. An `inspect`
or `acquire` of a host without an IPv4 address passes the API and fails
when it runs: meshi logs in at that address only.

A `refresh`, power or `set-rdns` operation that the ISP refuses for its
rate limit, or an `acquire` that has to ask the provider for the
hardware, is not failed either: it goes back to `Pending` with a message such as
`reboot hit the provider's rate limit (...): the operation runs again
in 5m0s`, and runs again 5 minutes later. Its annotation stays until
then, so the API refuses other requests for the host meanwhile. An
`acquire-rescue` stays `Running` at its step, which runs again 5 minutes
later.

The one exception is an action the ISP accepted where only checking on
it hit the limit (Hetzner Cloud runs reboot, reset and power actions
in the background, and meshi polls until they finish). Sending it again
could reboot the server twice, so the operation ends `Failed` instead,
with a message such as `hetzner-cloud: action reboot was accepted, but
waiting for it to finish failed: ...; meshi does not send it again:
check the power before asking again`.

### From the UI or the API

In the UI, the host's page has the operations, and the hosts table runs
`refresh`, `acquire`, `hold`, `power-on`, `power-off` and `reboot` on
the selected hosts, moves their servers [to the rescue
system](#many-servers-at-once) (`acquire-rescue`), and looks at them there
(**Check again**, an `inspect`). `acquire` and `accept` are in the page's
**Acquisition** panel ([acquisition](#acquisition)), `hold` in the menu
behind the three dots, and `release` next to who holds the host ([held
hosts](#held-hosts-and-release)). `acquire-rescue` is in the same menu
as `hold`, and asks for the host's name; so does **Make ready for an
install…** in the *Rescue system* panel. `install` is in that menu too, as
**Install OS…** ([installing a system from the
UI](#installing-a-system-from-the-ui)); the hosts table does not offer
it. The reverse DNS entries are
edited next to the addresses in the **Server** panel ([reverse
DNS](#reverse-dns)); the hosts table does not set them. When the API
refuses a power action, its dialog stays open with the reason; on a
claimed host, tick **Force it** there and confirm again. With the API:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "reboot"}' "$API/hosts/default/robot-main-2345678/actions" | jq .
{
  "operation": {
    "id": "6f1c0f3e9b2a4d1e",
    "action": "reboot",
    "state": "Pending",
    "message": "",
    "requestedBy": "token:admin",
    "requestedAt": "2026-12-12T10:01:00Z",
    "startedAt": null,
    "finishedAt": null
  }
}
```

The API answers `202` with the operation as `Pending` and the ID it
gave the request; `requestedBy` is the name of who asked:
`token:admin` for the admin token, `user:alice` for a person signed in
with a session, `proxy:<name>` behind an authenticating proxy that
names the person. Add `"force": true` to run a power action on a
claimed host; that needs the permission `hosts.force` (`admin`) in the
host's namespace. `set-rdns` takes its parameters in `params`:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "set-rdns", "params": {"ip": "192.0.2.17", "name": "mail.example.com"}}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

### With kubectl annotate

Write the request yourself as the value of the annotation. Its fields:

| Field | Required | Value |
|---|---|---|
| `id` | yes | a new ID for every request; the API uses 16 random hexadecimal digits |
| `action` | yes | `refresh`, `inspect`, `acquire`, `acquire-rescue`, `accept`, `power-on`, `power-off`, `power-off-hard`, `reboot`, `reset`, `set-rdns`, `install`, `hold` or `release` |
| `requestedBy` | no | who asked, free text; it shows in `status.lastOperation`. The API writes the principal's name here (`token:admin`, `user:alice`); a name of your own, such as `kubectl:alice`, keeps the two apart. `machine:<namespace>/<name>` is the [machine that claimed the host](#installing-a-claimed-host) |
| `requestedAt` | no, but give it | when, in RFC 3339 (`2026-12-12T10:01:00Z`); it shows in `status.lastOperation` |
| `force` | no | `true` lets a power action through on a `Claimed` host |
| `params` | for `set-rdns`, `accept` and `install`; `hold`, `release`, `inspect` and `acquire-rescue` may have them | the action's parameters, an object of strings: `{"ip": "192.0.2.17", "name": "mail.example.com"}`, where `name` `""` removes the entry; `{"note": "one drive is known to be missing"}`, also for `hold`; `{"disks": "free"}` or `{"disks": "ask"}` for `release`; `{"folders": "true"}` for `inspect`; `{"then": "wait"}` or `{"then": "back"}` for `acquire-rescue`; `{"profile": "debian-13", "hostname": "web-01.example.com", "decision": "5a0c…"}` for `install`. Other actions take none. A `release` with `disks` `free` written here frees the disks without the host's name that the API asks for, and an `install` written here runs without it. Never put a secret here: anyone who reads the host reads them, and the API's audit log records those it gets |

Ready to paste; set the host, the action and your note in the first
lines:

```sh
ns=default
host=robot-main-2345678
action=reboot   # refresh, inspect, acquire, acquire-rescue, power-on, power-off, power-off-hard, reboot, reset, hold, release; accept and set-rdns need params, see below
by=kubectl      # free text for requestedBy
id=$(openssl rand -hex 8)
request=$(printf '{"id":"%s","action":"%s","requestedBy":"%s","requestedAt":"%s"}' \
  "$id" "$action" "$by" "$(date -u +%Y-%m-%dT%H:%M:%SZ)")
kubectl -n "$ns" annotate mhost "$host" "meshi.zhurko.de/operation=$request"
```

Without `openssl`, `id=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')`
makes the same kind of ID. For a power action on a claimed host, add
`,"force":true` before the closing brace of the format; for `set-rdns`,
add `,"params":{"ip":"192.0.2.17","name":"mail.example.com"}`, for
`accept`, and for `hold` if you like,
`,"params":{"note":"one drive is known to be missing"}`.

Do not use `--overwrite`. `kubectl annotate` refuses to replace an
annotation that is there, and an annotation that is there is a request
that is not done yet: wait for it, as the API would make you.

Use a new ID every time. A request whose ID is the one of the last
finished operation is taken as already done: the host controller
removes the annotation and runs nothing.

If meshi stops while an operation runs (an upgrade, a new leader, a
crash), the annotation stays and the next leader takes the request up
again. `refresh`, `inspect`, `acquire`, `accept`, `power-on`,
`power-off`, `power-off-hard`, `set-rdns`, `hold` and `release` simply
run again: a second run does what the first did. Every other action is
not sent a second time, since the first may have reached the ISP. A
`reboot` or `reset` ends `Failed` with `interrupted: meshi stopped or
lost its connection to the API server while the reboot ran, after it may
have reached the provider; check the server and ask again if it is still
needed`. An
`acquire-rescue` or `install` goes on at the step it was at and looks at
the server first. It never arms the rescue system or resets the server
into it a second time where the first may have gone out. The reset back
to the disks is sent again only when the server shows that the first did
nothing, and an installer that was started is followed, never started
again. A `give-back` goes on the same way, and an erase that runs is followed
until it has ended.

To annotate hosts you need `patch` on `meshihosts` in their namespace;
[security](security.md#what-rights-on-meshis-objects-mean) has the RBAC.

### Following an operation

`status.lastOperation` is the last operation asked of the host:

| Field | |
|---|---|
| `id`, `action` | the request's |
| `state` | `Pending`, `Running`, `Succeeded` or `Failed` |
| `message` | what happened; the error when it failed |
| `requestedBy`, `requestedAt` | the request's; for a `give-back` it is who ordered it (`spec.giveBack.by`), and `meshi` where the order does not say. Else `meshi` is what meshi asked for by itself: an acquisition or an inspection, a [move back](#when-a-server-that-waits-restarts) and the move of a [new server](#a-new-server-that-meshi-moves-there-by-itself) |
| `reason` | why meshi asked for a move by itself: `restarted` for a move back, `new server` for that of a new one; else absent |
| `startedAt`, `finishedAt` | when it ran |
| `step` | for an operation of several steps: the step under way, forward or of its cleanup; the one it ended at afterwards |
| `progress` | for an operation of several steps, while it runs: its last progress line, such as how far a copy got, or why a step waits |
| `cleanup` | while an operation of several steps cleans up: why (`Failed`, `TimedOut`, `Cancelled`, `Archived`, `Interrupted`), how its forward steps ended, and the cleanup's steps |

`acquire-rescue`, `install` and `give-back` are the actions with several steps;
every other has one. An operation of several steps stays `Running` from its
first step to its end, through its cleanup. The API adds `stepIndex` and
`stepCount`, and the UI shows where it is (`step 4 of 7: starting the rescue
system`) and its progress.

Watch it change:

```console
$ kubectl get mhost robot-main-2345678 -w -o custom-columns=\
NAME:.metadata.name,ACTION:.status.lastOperation.action,STATE:.status.lastOperation.state,MESSAGE:.status.lastOperation.message
```

Until the host controller has taken your request up,
`status.lastOperation` still shows the operation before it. The API
and the UI show the request as `Pending` at once, whoever made it (the
UI, another user, or kubectl): they read it from the annotation. To
wait for your own request in a script that reads the host with
kubectl, compare the ID (`$id` from the script above):

```sh
until kubectl -n "$ns" get mhost "$host" -o jsonpath='{.status.lastOperation.id} {.status.lastOperation.state}' \
    | grep -Eq "^$id (Succeeded|Failed)\$"; do sleep 2; done
kubectl -n "$ns" get mhost "$host" -o jsonpath='{.status.lastOperation.state}: {.status.lastOperation.message}{"\n"}'
```

Other places to follow it:

- The UI shows the operation on the host's page as it runs.
- `GET $API/hosts/default/robot-main-2345678` has it as `lastOperation`;
  the API's event stream (`curl -sN -H "Authorization: Bearer $TOKEN"
  "$API/events"`) sends the host each time it changes.
- `kubectl describe mhost robot-main-2345678` shows it with the
  conditions and the host's [events](#events).

A `refresh` that went through sets condition `Described` and
`status.detailsUpdated`; an `inspect` sets `Inspected` and
`status.inspection.lastInspected`, or `status.inspection.lastError`
when it failed. An `acquire` sets the same and, like `acquire-rescue`
and `accept`, the condition `Acquired` and `status.acquisition`
([acquisition](#acquisition)). [Troubleshooting](troubleshooting.md#an-operation-failed)
lists the usual failures.

### Events

meshi records Kubernetes events on a host as its operations go:
`OperationStarted`, `OperationWaiting` (the request waits for its
paused account, or after a rate limit), `OperationSucceeded`, and
`OperationFailed` as a warning (also for a cancelled or interrupted
request), each with the action and the message. An operation of
several steps gets `OperationWaiting` too when a step hits the ISP's
rate limit. A host that drops
out of its account's listing gets a `NotListed` warning, unless it is
[archived](#archiving-a-host). `Archived` and `Restored` say when a
person archived or restored the host (the note says who and why, or
the phase after). `InRescue` and `LeftRescue` say that a server [waits in
the rescue system](#a-server-that-waits-in-the-rescue-system), or left
it; a warning where nobody asked for that. `NewServer` says that a server came that
meshi [moves there by itself](#a-new-server-that-meshi-moves-there-by-itself), and
`NewServerLeft` why it leaves one to a person. `GivenBack` says that a claim
ended, and what became of the disks; `DeletionWaits`, a warning, that a host was deleted
and [stays while it is claimed](#when-the-host-or-its-account-is-deleted). The host controller reports as
`meshi.zhurko.de/host-controller`, the sync worker as
`meshi.zhurko.de/sync-worker`.

```console
$ kubectl describe mhost robot-main-2345678
$ kubectl get events --field-selector involvedObject.kind=MeshiHost,involvedObject.name=robot-main-2345678
```

`describe` lists the events at the end. Kubernetes keeps events for
about an hour by default; `status.lastOperation` keeps the last
operation until the next one replaces it, and the host's
[history](#history) keeps the last 100 changes.

### Cancelling an operation

An operation is cancelled by removing its request from the host. In the
UI, **Cancel…** on the host's last operation asks what is meant and
does it. With the API, give the operation's ID (`lastOperation.id`):

```console
$ curl -s -X DELETE -H "Authorization: Bearer $TOKEN" "$API/hosts/default/robot-main-2345678/actions/6f1c0f3e9b2a4d1e"
```

With kubectl, remove the annotation:

```console
$ kubectl annotate mhost robot-main-2345678 meshi.zhurko.de/operation-
```

What happens depends on where the operation is:

- **A request that has not started**, for example one that waits for
  its paused account to be resumed, for its turn [among the moves of its
  account](#one-move-after-another), or after a rate limit, is
  withdrawn. `status.lastOperation` then ends as `Failed` with the
  message `cancelled: the request was removed before the operation
  ran`, and the host gets an `OperationFailed` warning event. A request
  the host controller had not taken up yet leaves `lastOperation` as it
  was.
- **An operation of several steps** stops after the step under way and
  runs its cleanup for the steps that started. It stays `Running` until
  the cleanup ended, then ends as `Failed` with a message beginning
  `cancelled:` and saying what the cleanup did. The cleanup itself
  cannot be cancelled; the API answers `409`.
- **An operation of one step that runs** runs to its end and records
  how it went; the API answers `409`. (If `lastOperation` shows
  `Running` because meshi stopped during the operation, removing the
  annotation ends it as `Failed` with `interrupted: the request was
  removed while the operation ran and meshi was stopped; how it went is
  unknown`.)

Writing another request over the annotation (`kubectl annotate
--overwrite`) cancels the same way; the new request runs once the
cleanup ended.

A `give-back` cannot be cancelled: a part of the disks may be erased already.
The API answers `409`, and says what a person can do instead. Where somebody
removes its annotation with kubectl, that try ends as one that failed, and [the
next one](#when-a-give-back-does-not-get-through) follows a minute later at the
earliest.

With `?waiting=true` the API withdraws a request that waits, and nothing
else: one that has begun meanwhile goes on (`409`).

Cancelling through the UI or the API needs `hosts.operate`, and the
action's own permission: `hosts.update` for `set-rdns`, `accept`,
`acquire-rescue` and `hold`, `hosts.install` for `install` and `release`. It does not
need `hosts.force`, also for a request that had `force`. On a [claimed
host](#claimed-hosts) it needs `hosts.force` too, whatever the operation: what runs
there is the cluster's. The `api.write`
audit event has the operation's `id` and `action`. Removing the
annotation with kubectl bypasses meshi's authorization: whoever may
patch the host may cancel any operation on it.

## Reverse DNS

A host's `status.reverseDNS` lists the reverse DNS (PTR) entries the
ISP has for the server's addresses: the primary IPv4 first, then the
other addresses that have one. meshi reads them at every `refresh`
where the account's provider has the `rdns` capability (both Hetzner
providers have it), and again after a `set-rdns`. A sync does not
touch them: it rewrites `status.addresses`, and the entries are kept
apart from those.

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{range .status.reverseDNS[*]}{.address} {.name}{"\n"}{end}'
192.0.2.17 worker-07.example.com
```

If reading them fails, the refresh still succeeds: its message says
`reading the reverse DNS failed, the entries read before stay: ...`,
and the entries read before stay. The refresh's message otherwise ends
with how many names it found, such as `reverse DNS: 2 names`.

What the two ISPs keep:

- **Hetzner Robot** keeps the entries for the whole account. meshi
  reads the account's list and keeps it for 10 minutes; a `set-rdns` on
  any host of the account makes it read the list again, and no other
  read of the list runs while the change is sent. If the list read right
  after the change does not show it, or cannot be read, meshi drops what
  it keeps, so that the next refresh reads the list again. An entry you
  change in Robot's web interface shows in meshi at the first refresh 10
  minutes after meshi last read the list. An address of the IPv6 prefix,
  an additional IPv4 address or one of a subnet shows only once it has
  an entry.
- **Hetzner Cloud** always has an entry for the IPv4 address: where
  none was set, its default name, such as
  `static.17.2.0.192.clients.your-server.de`. Removing the entry of
  the IPv4 address gives it that default name again (the UI offers no
  removal of an entry that has it already); an entry of an IPv6
  address is gone once removed. Hetzner applies a change in an
  action that takes a moment: meshi reads the entries again for up to
  20 seconds until the change shows, and when it does not, the
  operation's message ends with `the provider does not show it yet: a
  refresh reads the entries again` (for a removal, `the provider still
  shows <name> for it: a refresh reads the entries again`). An action
  that fails at Hetzner after it was accepted shows only that way.

### Setting an entry

`set-rdns` sets the entry of one address, or removes it. It takes two
parameters, both required:

| Parameter | Value |
|---|---|
| `ip` | the host's primary IPv4 address, an address of its IPv6 prefix, or another address `status.reverseDNS` lists for it. Any form of the address; meshi keeps the canonical one (`2001:DB8::1` becomes `2001:db8::1`) |
| `name` | a fully qualified host name, such as `mail.example.com`: labels of 1 to 63 letters, digits and hyphens, none starting or ending with a hyphen, at most 253 characters, not ending in a number; one trailing dot is dropped. `""` removes the entry |

It needs `hosts.operate` and `hosts.update` in the host's namespace
(the roles `operator` and `admin` have both), and an account whose
provider has the `rdns` capability. It runs on a claimed host without
`force`: it changes nothing on the server. With a [Hetzner Cloud
Read token](accounts.md#create-an-api-token) it fails with Hetzner's
message (`insufficient permissions`).

In the UI, the **Server** panel of the host's page shows the name
under each address (`PTR mail.example.com`, or `PTR none`), or `PTR
not read yet: refresh the host` for a host whose entries meshi has not
read (one not refreshed since the upgrade that brought reverse DNS; an
archived host, which cannot be refreshed, shows no such line).
Who may set it gets a pencil next to it, which opens a dialog to set
or remove the entry, and **Add a reverse DNS entry** under the IPv6
prefix for an address of it that has none yet; both are off while an
operation runs on the host. Everyone else sees the names only.

With the API or kubectl, see [from the UI or the API](#from-the-ui-or-the-api)
and [with kubectl annotate](#with-kubectl-annotate). The operation's
message says what it did: `set the reverse DNS of 192.0.2.17 to
mail.example.com`, or `removed the reverse DNS entry of
2001:db8:10:7::25`. It is recorded as every operation is: in
`status.lastOperation`, the host's history and events, and, when asked
through the API, its audit log with the parameters.

Mail servers often check that the name points back to the address
too. Set that record (`A` or `AAAA`) at your DNS provider: meshi does
not.

## Hardware facts

`status.hardware` is what meshi knows of the server's hardware, and
`status.hardware.source` says where it comes from: `catalog` (Robot's
product catalog), `api` (the Hetzner Cloud API) or `ssh` (an inspection
or an [acquisition](#acquisition)). What a login found ranks above the
API's facts, and the API's above the catalog's; a `refresh` never
replaces facts of a higher source.
[Concepts](concepts.md#hardware-facts) has what each source knows.

A Robot host's hardware from the catalog:

```console
$ kubectl get mhost robot-main-2345678 -o yaml
...
  hardware:
    arch: amd64
    collectedAt: "2026-12-01T09:00:05Z"
    cpu:
      cores: 6
      model: AMD Ryzen 5 3600
    description:
    - AMD Ryzen 5 3600 Hexa-Core
    - 64 GB DDR4 RAM
    - 2 x 512 GB NVMe SSD
    disks:
    - size: 512G
      type: nvme
    - size: 512G
      type: nvme
    memory: 64Gi
    source: catalog
```

The catalog describes the product as Hetzner sells it, not the server:
a drive added later is not in it, and a server from the server auction,
of a product no longer sold, or of a product whose catalog entry names
no CPU, memory or disk has no hardware at all (the refresh succeeds and
says that the provider does not say what hardware the server has). An
inspection reads the server itself.

### Getting facts over SSH

1. Give the account inspection settings: a key meshi makes (the
   default for an account added in the UI or the API; its public half
   is on the account's card), or a Secret with an SSH private key
   without a passphrase (key `ssh-privatekey`), a Secret with a
   password (key `password`), or both, and the account's
   `spec.inspection` naming them, with the login user (`root` by
   default) and port (22). Authorize the matching public key for that
   user on the servers, or let them take the password. [ISP
   accounts](accounts.md#ssh-inspection) walks through it, and says
   when meshi sends a password
   ([a password instead of a key](accounts.md#a-password-instead-of-a-key-or-as-well)).
   A server that needs another user, port, key or password gets [a login
   of its own](#a-server-with-a-login-of-its-own).
2. Ask for an inspection: `inspect` from the UI, the API or kubectl
   ([operations](#operations)). Or set `auto: true` in the account's
   inspection settings, and meshi inspects by itself every host that
   is listed, on, has an IPv4 address, has had its details read, has no
   facts from an inspection yet, is not archived, is not claimed, is
   not [held](#held-hosts-and-release), has no request waiting, is not
   kept `Pending` by its acquisition, is not a server that [was there
   before](concepts.md#servers-that-were-there-before) and whose last
   inspection did not
   fail within the hour; the account's
   syncs ask for these inspections. With the account's
   [acquisition](#acquisition) on, meshi reads the same facts of each
   new host by itself, and more, whatever `auto` says.
3. The inspection logs in to the host's IPv4 address, runs one shell
   script of read-only commands ([what it
   runs](accounts.md#what-an-inspection-runs)) within 60 seconds, and
   replaces the host's hardware with what it found (a host without a
   `meshi.zhurko.de/arch` label gets one too). Then it looks at [what is
   on the disks](#what-is-on-the-disks), for at most 75 seconds more. A
   server that [waits in the rescue
   system](#a-server-that-waits-in-the-rescue-system) is read there:

```yaml
  hardware:
    arch: amd64
    collectedAt: "2026-12-12T10:05:12Z"
    cpu:
      cores: 6
      model: AMD Ryzen 5 3600 6-Core Processor
      threads: 12
    disks:
    - firmwareRevision: GXA7801Q
      model: SAMSUNG MZVL2512HCJQ-00B00
      name: nvme0n1
      serial: S675NX0T100001
      size: "512110190592"
      type: nvme
      wwn: eui.002538b111b00001
    - firmwareRevision: GXA7801Q
      model: SAMSUNG MZVL2512HCJQ-00B00
      name: nvme1n1
      serial: S675NX0T100002
      size: "512110190592"
      type: nvme
      wwn: eui.002538b111b00002
    dmi:
      biosDate: 09/27/2021
      biosVendor: American Megatrends Inc.
      biosVersion: P4.30
      boardProduct: X470D4U
      boardSerial: M80-C1000100001
      boardVendor: ASRockRack
      systemUUID: a1b2c3d4-0000-1000-8000-d05099000001
    firmware: bios
    memory: 64Gi
    nics:
    - mac: 00:00:5e:00:53:11
      name: enp35s0
      speedMbps: 1000
    source: ssh
```

Disks are `nvme`, `ssd` or `hdd`, one entry per whole disk, with their
World Wide Name (`wwn`) and firmware revision where `lsblk` has them;
loop, RAM, zram, network block, optical, floppy, software RAID (`md`)
and device-mapper devices are left out. Memory is what `lsmem` counts
installed (`MemTotal` of `/proc/meminfo`, a little less, where `lsmem`
is missing). NICs are the physical interfaces (those with a device in
`/sys/class/net`), with the link speed when the link is up.

`dmi` is what the firmware says of the machine, from
`/sys/class/dmi/id`: the system's maker, model, serial number and UUID,
the board's maker, model and serial number, the BIOS's maker, version
and date. Values a maker leaves as placeholders ("To Be Filled By
O.E.M.", "Default string", "Not Specified") are left out: in the
example, the maker filled in the board's fields and left the system's
maker, model and serial number as placeholders. The serial numbers and
the UUID need a login as root; logged in as another user, they are left
out. `firmware` is `uefi` when the server booted by UEFI, `bios`
otherwise. An inspection leaves a disk's `health` and the `bmc` empty:
it runs no `smartctl`, `nvme` or `ipmitool`; an
[acquisition](#what-an-acquisition-reads-and-checks) does. A host
inspected by an earlier meshi, which read no `dmi`, `firmware`, `wwn` or
firmware revision, gets them at its next inspection; `auto` does not
inspect it again, so request `inspect` where you want them.

The first inspection of a host records the SHA256 fingerprint of the
server's SSH host key in `status.inspection.hostKey` (for a server that
presents a host certificate, the fingerprint of the certificate's key,
so renewing the certificate changes nothing). Later inspections refuse
a server that answers with another key, and say so in the operation's
message and `status.inspection.lastError`; meshi never accepts the new
key by itself. After a reinstall, check the new key and
clear the recorded one as [ISP accounts](accounts.md#host-keys) shows;
[security](security.md#ssh-inspection) explains the trust model. For a
server with a login of its own, the key is in
`status.inspection.loginHostKey` instead
([the server's host key](#the-servers-host-key)). Of a system that runs
from memory, such as a rescue system, meshi records no key, and the
message says so. It also says so when meshi recorded the first key of a
system that cannot tell whether it runs from memory ([host
keys](accounts.md#host-keys)).

## A server with a login of its own

meshi logs in to all servers of an account in the same way: with the
[SSH settings of the account](accounts.md#ssh-inspection). Sometimes one
server is different. The ISP handed it over with a user and a password,
and it does not know the account's key. Or its SSH answers on another
port. Give such a server a login of its own:

- **a user and a port**: `root` and `22`, unless you say otherwise;
- **what to log in with**: a password, a private key for this server, or
  the account's key, for a server that only needs another user or port.

The other servers of the account keep the account's settings. For this
one they do not count any more: a login counts as a whole, and what you
leave out of it has its default, not the account's value. The account
needs no SSH settings for it, unless the login uses the account's key.
With a password, meshi first tries the account's key, where there is
one; with a private key, it tries only that one.

If the account has a password, meshi never sends it with this login. It
must be able to read it all the same: it [looks for it in what the server
says](security.md#ssh-inspection), and does not log in without that.

**What meshi uses it for.** To look at the running system: for `inspect`
and `acquire`, when you ask for them and when meshi runs them [by
itself](#acquisition), and for the look before an
[install](#installing-an-operating-system). meshi only reads with it. It
does not put the account's key on the server either. A person's
[terminal](ui.md#a-terminal-on-the-server) logs in with it too, where [terminals are
on](install.md#terminals-on-hosts): what they do there is up to them.

**What it is not for.** A rescue system does not know it. So
`acquire-rescue` and `install` need an SSH key on the account all the
same. An install that [keeps the data](#keeping-the-data) looks at the
running system and shuts it down with the account's key too: of the
server's own login it takes only the user, the port and the host key.

You need the permission `hosts.update` to set, change or remove a login:
the role `operator` has it. While a [claimed host is being
installed](#installing-a-claimed-host) nobody sets one. Everybody who may see the host sees the user,
the port, the kind and the host key of its login. meshi never shows the
password or the key again. On Kubernetes, whoever may read the Secrets of
the namespace can read them there.

### Setting the login in the UI

1. Open the host's page. While the host waits to be acquired, or its
   acquisition failed, press **Enter login…** in the panel
   **Acquisition**. Otherwise press **Set login…** in the panel **SSH
   inspection**.
2. Type the password. Change the user or the port if they are not `root`
   and `22`.
3. The dialog shows the server's host key. Compare it with what the
   server's console says, if you can ([why](#the-servers-host-key)).
4. Press **Trust this key and log in**. When meshi knows the key already,
   the button says **Save and log in**.

meshi stores the login and uses it at once. It acquires a host that is
not acquired yet, and inspects any other. A server that [was there
before](concepts.md#servers-that-were-there-before) it inspects as well:
whether to take it you decide after the look. [The web
UI](ui.md#a-servers-own-login) describes the dialog.

### Setting the login with the API

Ask first which host key the server shows. meshi sends no password for
that:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"port": 22}' "$API/hosts/default/robot-main-2345678/login/host-key" \
    | jq '{hostKey, keyType, known, problem}'
```

Compare the `hostKey` with the server's, and send it back with the
password. Here the password is in the file `pw`, so that it does not end
up in the history of your shell. Delete the file afterwards:

```console
$ jq -n --rawfile pw ./pw --arg hostKey 'SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E' \
    '{auth: "Password", user: "root", port: 22, password: ($pw | rtrimstr("\n")), hostKey: $hostKey}' |
  curl -s -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    --data-binary @- "$API/hosts/default/robot-main-2345678/login" | jq .login
```

For a private key, send `"auth": "Key"` and `sshPrivateKey` in place of
`password`; for the account's key, `"auth": "AccountKey"` and neither.

Setting a login starts nothing by itself. Ask for `acquire`, or for
`inspect` where the host is acquired already ([operations](#operations)).
Where the account's [acquisition](accounts.md#acquisition) is on, meshi
also comes by itself: to a host that waits, at the latest with the
account's next sync, and to one whose acquisition failed, after an hour.
To a server that [was there
before](concepts.md#servers-that-were-there-before) it does not come.
A `DELETE` of the same address removes the login. The
[API](api.md#a-login-for-one-server) says when it refuses.

### Setting the login with kubectl

A login is in two places: the host's `spec.login`, and a Secret with the
password. The Secret's name is the host's name and `-login`. Make the
Secret first, then change the host. The password is in the file `pw`
here, which you delete afterwards:

```console
$ kubectl create secret generic robot-main-2345678-login --from-file=password=pw \
    --from-literal=login='Password root 22 SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E'
$ kubectl patch mhost robot-main-2345678 --type merge \
    -p '{"spec":{"login":{"auth":"Password","user":"root","port":22,"hostKey":"SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E"}}}'
```

- **Both must name the same login.** The Secret's `login` has the kind, the
  user, the port and the host key of `spec.login`, with one space between
  them. If they differ, meshi does not log in, and the message has the
  text that belongs into the Secret. So nobody who may change the host,
  but not its Secret, can have the password sent somewhere else.
- **A private key** goes into the Secret's key `ssh-privatekey`
  (`--from-file=ssh-privatekey=<file>`), without a passphrase, and the
  kind is `Key`. Without a host key, leave the last word of `login` out:
  `Key root 22`.
- **The account's key** needs no Secret, only `spec.login` with the kind
  `AccountKey`.
- **A change** with `--type merge` keeps what it does not name, an old
  `hostKey` too. Name all four fields; `"hostKey": null` takes the host
  key away.
- **The Secret is yours.** meshi neither changes nor deletes a Secret that
  you made. While it is there, the UI and the API refuse to set another
  login for this host (`409`). When the login goes, delete the Secret
  yourself.
- **A login set in the UI** has a Secret of the same name, which meshi made.
  To go on with kubectl, remove that login first; meshi then deletes its
  Secret.

This removes a login:

```console
$ kubectl patch mhost robot-main-2345678 --type json -p '[{"op": "remove", "path": "/spec/login"}]'
$ kubectl delete secret robot-main-2345678-login   # only one that you made
```

[Without Kubernetes](install.md#without-kubernetes), the UI and the API
do all of this. The [reference](reference.md#hostlogin) has the fields.

### The server's host key

Every SSH server has a host key: it proves that you talk to that server
and not to somebody in between. A password that goes to the wrong machine
is lost. So meshi sends one only to a host key that a person confirmed,
and shows you the key before you do.

meshi cannot tell whether the key is the right one. If the ISP offers a
console for the server, or shows its host keys, compare them. On the
server, this lists them:

```console
# for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done
```

A server usually has several keys, one per type. meshi uses the first
that the server has of these: ECDSA, RSA, ED25519. The dialog says which
type it shows. For a login with kubectl, take the key of that type from
the list. Without a console, `ssh-keyscan 203.0.113.11 | ssh-keygen -lf -`
shows the keys that your machine sees; like the dialog, it cannot tell
whether they are the right ones. The API's answer
([above](#setting-the-login-with-the-api)) is always the key that meshi
uses, also for a server with a host certificate.

A login with a private key or the account's key may go without a
confirmed host key, since such a key never leaves meshi. meshi then
holds the server to the host key it knows already, or trusts the first
one it sees and records it in `status.inspection.loginHostKey`.

**When the server shows another key later**, meshi does not log in, and
the operation fails (`HostKeyMismatch`). If the server was reinstalled or
replaced, set the login again, with the new key and the new password. If
nobody did that, find out first: somebody may be in between.

**A login set for a rescue system**, with the host key confirmed, is good
only until the server restarts: a rescue system has another host key each
time it starts, and often another password. It is enough to look at a
server that the ISP hands over like this, and to take it. The message of
each `inspect` and `acquire` then ends with `this host's login is good only
until the server restarts`. An
[install](#installing-an-operating-system) removes the login. Otherwise set
it again for the system that runs next; meshi sends nothing to the new key
before that.

### A password that must be changed first

Some ISPs set a password that only opens the server once: it asks for a
new one at the first login. meshi does not do that for you. It says `the
server wants this password changed at the first login`, and the inspection
or the acquisition fails. Log in once by hand, set a new password, and
enter that one in meshi.

### When meshi removes the login

- **After an install.** The new system knows the account's key, and the
  old password is gone with the old system. An install that failed or was
  cancelled removes the login too, if it may have begun to write to the
  disks. One that ended before that leaves it, and so does one after which
  the server runs its old system again.
- **When you archive the host.** A restored host uses the account's
  settings; set the login again if it still needs one. With kubectl, a
  host can be archived while an operation of several steps runs: the login
  then goes once that has cleaned up.
- **When the host is deleted**, also with its account.

meshi then deletes the password as well, where it made the Secret itself.
Nothing else removes a login: neither `acquire-rescue`, nor maintenance,
nor a hold or its release, nor a server that goes
[missing](#missing-hosts). The login of a missing host cannot be set,
because its address may be another server's by now; it can be removed.

When a login does not work,
[troubleshooting](troubleshooting.md#the-login-of-one-server-does-not-work)
has the messages. What a login of a server's own protects, and what it
does not, is in [security](security.md#a-login-of-the-servers-own).

## What is on the disks

Each `inspect`, `acquire` and `acquire-rescue` also looks at what is on
the server's disks. Looking writes nothing on them, and what it finds
decides nothing by itself: a person [decides what happens to
them](#what-happens-to-a-servers-disks), or for a [new
server](#a-new-server-that-meshi-moves-there-by-itself) the rule that a person set for its
account. Until then a host that an
acquisition made ready since meshi has decisions is `Pending`; the
others keep their phase, unless somebody decides to [keep their
data](#keeping-the-data).

The host page shows it in the panel
[**Disks**](ui.md#the-panels). With kubectl, `status.disks` has it in
short:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.disks}{"\n"}' | jq .
{
  "at": "2026-12-17T08:14:09Z",
  "count": 3,
  "from": "Running",
  "sentence": "Debian 13, and a volume group \"data\" with 5 volumes, at least 772 GB used",
  "shape": "297e05db314372d9",
  "size": 5025007411200,
  "word": "HasData"
}
```

`word` is one of five, the first of these that is true:

| In the UI | `status.disks.word` | In the API | Means |
|---|---|---|---|
| not looked at | `NotLooked`, or no `status.disks` | `not-looked` | nobody looked yet, or no look went through, or an install wrote to the disks since, and the look had found them empty |
| has data | `HasData` | `has-data` | there is something besides a system: a file system, an array or a volume group that is not the system's, a folder with data on the system's disk, or more than 10 GiB used there |
| cannot tell | `CannotTell` | `cannot-tell` | something could not be read or recognised, such as a locked volume, a file system meshi does not know, or a partition table with nothing in it. It may be data |
| old system only | `OldSystem` | `old-system` | only a system, its boot partitions and swap |
| looks empty | `Blank` | `blank` | no partitions, no file systems, and every place that was read holds zeros |

Take the word for what it is:

- **It is what the server said at that time.** A server that runs writes
  on. The UI says so when a look is older than a week.
- **"Looks empty" is not a proof.** On a disk without partitions and
  file systems, the look reads the first and the last 4 MiB and 64
  places of 1 MiB between them, not the whole disk.
- **Volumes of the provider, USB disks and read-only disks** are listed,
  but do not count for the word.
- **A folder counts as data** when it is one of those where data
  usually is, such as `/srv`, `/home`, `/var/www` or
  `/var/lib/postgresql`, and holds more than an installation alone puts
  there. Data elsewhere on the system's disk shows only in how much is
  used.

### Looking again, and through the rescue system

Ask for an `inspect` to look again; **Look again** in the panel does
that. A look needs root. As another user, meshi uses `sudo` where that
asks for no password; otherwise the disks stay not looked at, with the
reason `not root: the look needs root or sudo without a password`. The
hardware is read all the same.

On a running system, the look reads what that system has open. It
starts no array, activates no volume, unlocks nothing and mounts
nothing, so parts of other systems can stay `cannot tell`. An
`acquire-rescue` sees more: in the rescue system that meshi started
itself nothing uses the disks, so there the look starts arrays and
activates volumes read-only, mounts file systems read-only and without
their journal, and takes all of it back at the end. meshi looks this way
only in a rescue system that it started itself: in the same operation, or
in an earlier one that [left the server
there](#a-server-that-waits-in-the-rescue-system). It never does in one
that somebody else booted.

**What would write to the disks when it is started stays closed**, there
too. meshi then does not see what is in it, and a note in the panel says
which one it is:

- an array with a journal or a partial parity log, or one whose shape was
  being changed;
- in LVM, a RAID, mirrored or cached volume, one with snapshots, one that
  `pvmove` was moving, and a thin volume whose pool lies on such a one.

**A look that fails fails nothing else.** The operation goes on and ends
as it would without it, and `status.disks.reason` says why the look
failed. What the last look found that went through stays, with its time,
beside the reason; when the reading of the hardware shows that another
machine stands there now (its DMI UUID differs), it is dropped. The
reasons are in [troubleshooting](troubleshooting.md#not-looked-at).

### Everything that was found

The whole of it is in the host's `MeshiHostDisks` (short name `mdisks`),
an object with the host's name:

```console
$ kubectl get mdisks
NAME                 LOOKED   FROM      AGE
robot-main-2345678   12m      Running   3d
$ kubectl get mdisks robot-main-2345678 -o jsonpath='{.status.survey.text}' \
    | jq -r '.things[] | "\(.name) \(.holds) \(.size)"'
```

`status.survey.text` is the answer of ump's `pkg/disks` as JSON; its
fields are ump's. The API gives the same in meshi's form, and says
whether the look is older than a week (`stale`):

```console
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts/default/robot-main-2345678/disks" \
    | jq -r '.survey.word, .survey.sentence, (.survey.disks[] | "\(.kind) \(.size) \(.name)")'
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?disks=has-data,cannot-tell" | jq -r '.items[].name'
```

It names the disks with model and serial number, the partitions, arrays
and volumes with their labels, sizes and mount points, the systems with
their host names, and the sizes of the folders where data usually is.
After an `inspect` with `folders` it also names the 64 largest folders
up to two levels deep on each system's root, home folders and so user
names among them. It holds no contents of files and no names of files.
Who may read the inventory may read it, but the API shows the folders of
an `inspect` with `folders` only to people with `hosts.install`; whoever
may `get` the object reads them all ([security](security.md#what-is-on-the-disks)).

The host controller writes the object, makes it with the first look that
goes through, and deletes it when its host is gone. An archived host
keeps it. You may delete it yourself: the next look that goes through
makes it again. Until then the host keeps the short form, but a look
that fails first leaves it as not looked at.

## What happens to a server's disks

A server with anything on its disks waits for a person. (Of a [new
server](#a-new-server-that-meshi-moves-there-by-itself) with nothing but a fresh system
meshi decides by its account's rule, where somebody turned that on.) The person sees
what is there and chooses what may happen to it; the choice is stored as
the server's **decision**, a list of what may be lost and what must
stay. A decision starts nothing: it is what an
[install](#installing-an-operating-system) that a person asks for may
do, and the install keeps to it, [from the UI](#installing-a-system-from-the-ui)
too. Nothing is erased because of it alone, and no answer of the API
about the disks erases anything either.

### Deciding in the UI

The host's page has, under **Disks**, the panel **What happens to its
disks**. It asks *What should happen to it?*:

- **Keep the data, replace the system.** The new system takes the old
  one's place: its root is formatted, and every other volume and
  partition stays and is mounted where it was. [Keeping the
  data](#keeping-the-data) has the whole of it. Where it is not
  possible, the choice is grey, with ump's reason under it: `Not
  possible here: the server starts with UEFI, and no EFI system
  partition was found: …`.
- **Erase everything and start over.** Every disk of the server is
  erased, and a new system may go on any of them. Below it a line says
  how much that is: `All 3 disks. 7 things are lost, about 772 GB.`
  Volumes of the provider (a Hetzner volume, for example) stay unless
  you tick them; USB disks and read-only disks always stay.
- **Choose disk by disk.** Each disk gets *New system*, *Leave as it
  is* or *Erase*. A disk with data starts at *Leave as it is*: it stays
  as it is, and the new system does not mount it. Where a choice cannot
  be kept, the problem stands at the disk, in ump's words, such as
  `"md1" lies on nvme0n1 and nvme1n1: choose the same for both`, and
  *Do that* makes the choice that solves it. When an old system would
  stay on a disk that is not erased, the panel warns that the server may
  start that one, and *Erase it too* erases it.
- **Leave this server alone: it is in use.** That is a
  [hold](#held-hosts-and-release): nothing is installed on it, whatever
  else is asked, until someone releases it. It needs the rights to leave
  a server alone.

Beside the choice, two columns say what is **gone** and what **stays**:
the systems, volumes and file systems, with how much they hold. A line
that begins with `!` is a folder with data on a system's own disk, such
as `/srv`: data that goes with that system, and that people forget. For
*Keep the data, replace the system* a third column says what is **new**,
and [the choice has switches of its own](#choosing-it-in-the-ui). The
columns come from the API, which asks ump, again 300 ms after the last
change and whenever a look changed what is kept; only the line under
*Erase everything* is counted by the page from the look.

Where there is data, or something that nobody can tell, *Keep the data,
replace the system* is chosen when it is possible and something stays,
and one click on **Save the decision** decides. Where it is not
possible, nothing is chosen in advance. For a server with an old system
only, *Erase everything* is chosen. For a server whose disks look empty,
the panel says `Nothing to decide: its disks look empty.`; *Decide
anyway* shows the choices.

**Others may use this server without asking again** is off. Turned on,
the decision frees the server: whoever uses it next, a person or later
a cluster, may erase what the decision lists without another question.
When that loses something known, the host's object name is typed to
confirm, and the button says **They may be erased**. It is not offered
with *Keep the data, replace the system*: a server whose data is to stay
is not for others.

After saving, the panel says what holds:
`Decided: erase everything. anna, 17 Dec 19:12. Until 16 January.`,
with *Change…* and *Take back*, and `It starts nothing.` Deciding needs
the right to install (`hosts.install`); taking a decision back needs
`hosts.update`. Whoever may only read sees everything, and no buttons.

### When a decision holds

A decision is checked against every later look at the server
(`inspect`, `acquire`, `acquire-rescue`), with ump's rules:

- **Something changed.** When a look finds something the decision does
  not cover, such as a new volume, a file system where nothing was, or
  much more data, the decision no longer holds. The host's condition
  `DisksFree` says `Changed`, `status.lastCheck` of the `MeshiHostDisks`
  lists the differences, and the history gets one entry `DisksChanged`
  for them; a later look that finds the same again under the same
  decision adds none. The panel shows it in yellow:
  `Something changed since anna decided: data/mail (40 GB) is new`, with
  *Look at it and decide again*. The decision is kept, so that the page
  shows what it was; when a later look shows no difference again, it
  holds again.
- **It runs out.** A decision that loses something known holds 30 days
  (the line says until when); then the condition says `RunOut` and the
  history gets `DisksRunOut`. One that loses only an old system, or
  nothing, does not run out. To renew one, look at the server again and
  save the same choice. While meshi sees the server [ready in the rescue
  system](#a-server-that-waits-in-the-rescue-system), a decision has no
  end: nothing writes to those disks there. So it is while a move there is
  under way that began before the decision ran out. Once meshi does not
  see the server ready there any more, the decision holds until 30 days
  after it last did, or to its own end where that is later: the server
  left, nothing answers there, or its host is archived or `Missing` and
  meshi does not look. A move that fails, or an install that ends before
  it wrote, may leave the server in another rescue system than the one
  that it was ready in. That ends this at once: from then on the
  decision's own end counts, and one that is older than 30 days has run
  out. A decision that has run out stays run out, also when the server is
  moved there, or seen there, after that.
- **Not finished.** Neither of the two holds for a decision that [keeps
  the data](#keeping-the-data) and whose install failed once it may have
  written: the old system that it was made from is gone, so nobody could
  make it again. It holds until that system is written, or the installer
  finds nothing of the old one any more. The next install compares what
  is to stay before it writes, as always.
- **Older than an install.** Once an install wrote to disks that the last
  look had found empty, that look counts no more, and neither does a
  decision that was made from it: the condition says `NotLooked`. Only the
  decision by which that install wrote stays, for [installing
  again](#installing-again).
- **Taken back.** *Take back*, or a `DELETE` of the API, removes it; the
  history gets `DisksDecisionRemoved`.
- **The rule's own.** The decision that meshi makes for a [new
  server](#a-new-server-that-meshi-moves-there-by-itself) holds only as long as the server
  is one. It ends with the first look that finds more than it covers, for good, and as soon
  as somebody takes the server; meshi removes it then. You can take it back or decide
  otherwise like any other: the server is left to you from then on.
- **Used.** An install that reached its step `take-decision` marks the
  decision as used (`usedBy`). From then on the API neither takes it
  back nor replaces it (`409`, `an installation is under way on
  worker-07: cancel it first`) until the install ended. An install that
  went through removes it once it looked at the new system: it was for
  that install. One that keeps the data and stays, because nobody could
  look, does no second install: it reads `Changed`, with `ax41-05 was
  installed with this decision already: look at it and decide again`.

A decision belongs to the machine it was made for. It is in the spec of
the `MeshiHostDisks`, so an archived host keeps it, and a backup that
restores the object without its status brings it back: the host counts
as not looked at until the next look, which the decision then holds for
again.

### Deciding without a look

Where meshi could not look at the disks, or an install wrote to them since
the look that found them empty, the panel says why, offers to look through
the rescue system, and has *Decide without looking…*:

> The server is looked at when it is installed, before anything is
> written. Install only if
> (o) it is blank,
> ( ) it is blank or has an old system and nothing else,
> ( ) whatever is on it. Everything is lost, and nobody will have seen it.
> If it is not so, nothing is written and the server starts its old system again.

The third choice needs the host's object name typed, and so does a
decision without a look that frees the server.

### The condition `DisksFree`

The host controller writes the condition `DisksFree` on the host after
every look and every change of the decision:

| Status | Reason | Message |
|---|---|---|
| `True` | `Blank` | its disks look empty |
| `True` | `Freed` | anna said on 17 Dec that its disks may be erased |
| `True` | `Policy` | free by the account's rule for new servers: what the last look found may be erased |
| `False` | `Undecided` | there is something on its disks: decide what happens to it |
| `False` | `Decided` | decided by anna: ready to install |
| `False` | `KeepsData` | its data is to be kept: it can be installed, not claimed; of a server that [waits in the rescue system](#keep-on-waiting), its data is to be kept: it can be installed from the rescue system that it waits in, not claimed; or, where that is not so, its data is to be kept, and an install cannot start in the rescue system: ..., with why, and what to do |
| `False` | `Changed` | the disks changed since anna decided: data/mail (40 GB) is new; or, where [the data was kept](#keeping-the-data) or a [cluster](#installing-a-claimed-host) had the server, ax41-05 was installed with this decision already: look at it and decide again |
| `False` | `RunOut` | the decision is older than 30 days |
| `Unknown` | `NotLooked` | meshi has not read its disks; or, where an install wrote to them since, and the look had found them empty, an install wrote to its disks since meshi last looked at them |

`status.disks` of the host has it in short: `decision` (`None`,
`Decided`, `Free`, `Changed` or `RunOut`), `way`, `by`, `decidedAt` and
`gate`.

**The gate.** When an acquisition whose look went through ends well on a
host of an account with acquisition, and so takes the host out of
waiting for its acquisition, it sets `status.disks.gate`. From
then on the host is `Pending` until `DisksFree` is `True`, and its phase
says why: `there is something on its disks: decide what happens to it`.
Nothing unsets the gate. An acquisition never sets it for a host that is
acquired or accepted already, nor for hosts of accounts without
acquisition, hosts that were `Available` when acquisition was turned on,
or hosts acquired before meshi had decisions, and an `inspect` never
does: those hosts keep their phase whatever is on their disks, and the UI
says `decide about its disks` beside it when nobody decided.

Where the account has its servers [wait in the rescue
system](concepts.md#available-only-in-the-rescue-system), the gate does not
matter: every host is `Pending` until its disks look empty or somebody
decided about them. A decision for an install of your own (`Decided`) is
enough there; that does not free the server for others. So is one that keeps the
data (`KeepsData`), as long as an install can [start in the rescue
system](#keep-on-waiting) that the server waits in. Once the setting is off, the
gate counts again.

In every other account one decision keeps a host `Pending` without the gate too:
that [its data is kept](#keeping-the-data). A cluster would erase the data, so the
host is `Pending` from the decision on, also when it has changed or run out
since, until somebody takes it back. An install that kept the data, or
that failed once it may have written, sets the gate on any host: the data
outlasts the decision, which goes with the install or with the release.
Once released, such a host is `Pending` until somebody frees its disks.

To find the hosts that wait for a decision, use the filter *Disks* →
*waits for a decision about its disks*, or the line `31 servers wait for
a decision about their disks` of the hosts page's summary. Claimed and
archived hosts, and servers a person left alone, do not wait. With
kubectl:

```console
$ kubectl get mhost -o json | jq -r '.items[]
    | select(.spec.archive == null and .spec.consumerRef == null and (.spec.hold == null or .spec.hold.reason == "Install"))
    | .metadata.name as $name | .status.conditions[]?
    | select(.type == "DisksFree" and (.reason == "Undecided" or .reason == "Changed" or .reason == "RunOut"))
    | "\($name) \(.reason): \(.message)"'
robot-main-2345678 Undecided: there is something on its disks: decide what happens to it
```

### With the API

Ask what a choice does; this stores nothing and reaches no server:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"way": "erase"}' "$API/hosts/default/robot-main-2345678/disks/plan" \
    | jq '{hash, resourceVersion, loses, needsName, gone: [.gone[].name]}'
```

Then save it, with the `hash` and `resourceVersion` of that answer: the
API makes the decision again from the stored look, and takes it only
when it is the one you saw.

```console
$ curl -s -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"way": "erase", "hash": "…", "resourceVersion": "48213", "free": false, "note": "for the new shop"}' \
    "$API/hosts/default/robot-main-2345678/disks/decision" | jq .condition
$ curl -s -X DELETE -H "Authorization: Bearer $TOKEN" \
    "$API/hosts/default/robot-main-2345678/disks/decision?resourceVersion=48214"
```

`{"way": "keep"}` keeps the data and replaces the system
([keeping the data](#with-the-api-and-kubectl)).

When somebody decided or looked meanwhile, the answer is `409` and says
who and what, for example `bob decided about ax41-05 2 minutes ago: erase
everything. Look at it again`. A decision that keeps the data needs a
look that is newer than the last install that wrote (`an install wrote
to the disks of ax41-05 after this look: look at the server first`). The
[API](api.md#deciding-about-the-disks) has the rest.

### Releasing, and the disks

A [release](#releasing-a-host) says what happens to the disks with the
parameter `disks`:

- `ask` (the default) takes a decision away: whoever uses the server
  next decides.
- `free` decides that everything on the disks then may be erased, by
  others too (`source: Release`). It needs a look at the server, and,
  where there is data or something nobody can tell, the host's object
  name in `confirm`. A look that found the disks empty is none for it once
  an install wrote to them (`409`). It is refused (`422`) while a decision
  [keeps the server's data](#keeping-the-data): take that one back first.

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "release", "params": {"disks": "free"}, "confirm": "robot-main-2345678"}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
```

### Decisions and kubectl

The decision is `spec.decision` of the host's `MeshiHostDisks`
([reference](reference.md#diskdecision)); `kubectl get mdisks` shows when
it was made. Its `text` is ump's decision as JSON. The API writes it;
whoever may patch `meshihostdisks` in Kubernetes may write one too,
whatever their role in meshi, and such a decision can allow the loss of
anything. The typed name and the rule for `free` are the API's, not the
object's ([security](security.md#deciding-about-the-disks)). A decision
that meshi cannot read counts as none: the condition says `Undecided`,
with the reason.

## Installing an operating system

`install` puts a new operating system on a server, from an [OS
profile](profiles.md): one that ump publishes, or one of your own. It
writes to the disks that the [decision about
them](#what-happens-to-a-servers-disks) names, and to no others. A
server with anything on its disks is refused without a decision; one
whose disks look empty needs none. **It restarts the server twice, with
a hard reset, and whatever runs on it stops**: stop your databases and
whatever else writes first. Where the decision [keeps the
data](#keeping-the-data), the server is shut down before the first of
them. A server that [waits in the rescue
system](#a-server-that-waits-in-the-rescue-system) is restarted once, into
its new system: the install [starts where the server
waits](#an-install-on-a-server-that-waits). meshi never does this by
itself: somebody asks for it, for one host, with the host's name.

On the host's page, **⋮ → Install OS…** asks for all of it
([installing a system from the UI](#installing-a-system-from-the-ui)).
With the API, give the profile, the new system's hostname, the `hash`
of the decision you saw (`decision.hash` of `GET .../disks`) and the
host's object name as `confirm`:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "install", "params": {"profile": "debian-13", "hostname": "web-01.example.com", "decision": "5a0c…"}, "confirm": "robot-main-2345678"}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

- `profile` is the name of a published profile, or, with
  `"profileSource": "own"`, of a `MeshiOSProfile` in the host's
  namespace ([OS profiles](profiles.md)). The API refuses one that it
  [cannot install](profiles.md#whether-a-profile-can-be-installed) on
  this server.
- `hostname` is the new system's: lower-case letters, digits and
  hyphens, labels of at most 63 characters joined by dots, at most 253
  in all.
- `decision` is left out only for a server whose disks look empty and
  that nobody decided about. meshi then decides in your name to write
  only to blank disks, and checks that in the rescue system. If an install
  wrote to the disks since that look, look again, or [decide without a
  look](#deciding-without-a-look).

It needs `hosts.operate` and `hosts.install` (`operator` and `admin` have
both). The account needs an SSH key: the rescue system is armed with it,
and the new system's administrator gets its public half. A Hetzner Cloud
account needs one setting more, as for [acquiring through the
rescue system](#acquiring-through-the-rescue-system). It does not run on a
claimed host ([but for the machine that claimed
it](#installing-a-claimed-host)), on one somebody left alone, on one the account does not
list, or on one whose details were not read or that waits for its
acquisition ([when an operation is
refused](#when-an-operation-is-refused)). It does run on a host that is
`Pending` only because its server does not wait in the rescue system.

The server fetches ump's rescue system and the image from ump's storage
([the storage](profiles.md#the-storage)): it must reach it over the
network, and a Robot firewall must let the answers in. What Robot says
of the server's firewall before the restart shows in the operation's
progress, and in its message when the server could not fetch from the
storage.

### Talos

[Talos](profiles.md#talos) is the system for Kubernetes. An install of it
needs a machine configuration as well: the file that `talosctl gen config`
writes for a control plane or for a worker. The
[dialog](#installing-a-system-from-the-ui) has a field for it, and the API
takes its text beside `params`:

```console
$ jq -n --rawfile config worker.yaml '{action: "install", confirm: "robot-main-2345678", machineConfig: $config,
      params: {profile: "talos-1.15", hostname: "web-01", decision: "5a0c…"}}' \
    | curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d @- \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

With `?dryRun=true` behind `actions` meshi checks the same request, says
what is wrong with the file, and starts nothing ([checking an
install](api.md#checking-an-install)).

- **The file holds the secrets of the cluster.** meshi keeps it in a Secret
  until the install has ended, and shows it nowhere
  ([security](security.md#the-machine-configuration-of-talos)). The next
  install needs it again.
- **One file for several servers** works as long as it has no host name and
  no address of one server in it. The name comes from `hostname`, a new one
  for each server.
- **The network.** meshi writes the server's address into the configuration.
  Where the file sets up the network itself and does not name that address,
  the install is refused, as the server might not come back. If you know
  that the file is right, add the parameter `networkFromConfig`, `"true"`.
  At Hetzner Cloud nothing is written and nothing is checked: Talos asks
  the provider for its address.
- **Other disks.** Talos goes on one disk, and the
  [decision](#what-happens-to-a-servers-disks) covers what meshi writes. But
  a file can give Talos volumes of its own, in documents such as
  `UserVolumeConfig` or in `machine.disks`. Talos makes them itself when it
  starts, on any disk that the file chooses, and no decision covers them.
  The selector `!system_disk` alone takes a disk with data on it. The check
  says whether a file has such volumes.
- **Port 50000.** Talos has no SSH. meshi knows the new system by the
  certificate that it shows on port 50000, which the cluster's authority has
  to have signed. So meshi must reach that port of the server. The chart's
  [network policy](helm.md#network-policy) lets it.
- **A worker answers late.** It shows itself only once it has reached its
  control plane. A worker that nobody could ask for 15 minutes counts as
  installed, and the message says that nobody has seen it run. For a control
  plane the install has [failed](#how-it-ends) then. So install the control
  plane first. Workers that wait take their turns with everything else that
  meshi does: to install many at once, raise
  [`--max-concurrent-operations`](reference.md#flags).

With kubectl you make the Secret with the file yourself, for the ID of your
[request](#with-kubectl-annotate), and then annotate the host:

```sh
kubectl -n "$ns" create secret generic "$host-install" \
  --from-file=machineConfig=worker.yaml --from-literal=operation="$id"
```

Take `create` and not `apply`, which keeps the whole file a second time, in
an annotation. meshi uses the Secret for the request with that ID and for no
other, and never deletes it: delete it when the install has ended. Until
then the API refuses an install of Talos on this host.

### Its steps

An install that [keeps the data](#keeping-the-data) has the same steps,
and some of them [do something else](#how-it-runs). On a server that waits
in the rescue system there is no `enter-provider-rescue`, and an install
that ends before the first write leaves the server [in a rescue
system](#an-install-on-a-server-that-waits).

| Step | What it does | When it fails, or is cancelled |
|---|---|---|
| `hold` | holds the host, with the reason `Install`: no cluster claims it from here on | nothing happened |
| `check` | reads the account's key, the profile, the decision about the disks and for Talos the machine configuration as they are stored now, and asks ump's storage whether its installer is of a version that can do this. A storage that does not answer is asked again after a minute, three times | the hold goes |
| `look` | logs in to the system that runs, as an `inspect` does, and compares its disks with the decision (the first look) | the hold goes; the server was not restarted |
| `enter-provider-rescue` | [registers the account's public key at the ISP](accounts.md#the-key-at-the-isp) where it is not there yet, arms the ISP's rescue system with it (one that somebody else armed is disarmed and armed again with the account's key), and resets the server into it (a server that is off is switched on) | the rescue system is disarmed, the server starts from its disks again or is switched off again, and the hold goes. Where the server started its own system in place of the rescue system, it [stays as it runs](#where-the-server-starts-its-own-system) |
| `load-image` | starts ump's rescue system, of the version `--ump-rescue-version` names, from the ISP's. meshi does this for one server at a time; other installs wait here | as above |
| `wait-image` | waits until ump's rescue system answers with the host key it was started with | as above |
| `check-disks` | looks at the disks there and compares them with the decision once more (the second look) | as above |
| `take-decision` | marks the decision as used by this install (`usedBy`) and records in `status.written` of the `MeshiHostDisks` which disks it writes to. From here on the decision cannot be taken back | as above |
| `run-installer` | writes the new system: ump's installer runs in its rescue system, and meshi follows it. `status.installs` of the host gets the install's entry before it starts | before the installer began to write: as above. After: the server stays in ump's rescue system, and the host stays held |
| `boot-from-disks`, `reboot`, `verify` | starts the server from its disks and waits until the new system lets its administrator in; records the new system's host key. Of [Talos](#talos): waits for up to 15 minutes until it shows a certificate of its cluster on port 50000 | the server stays as it is, and the host stays held |
| `look-after` | logs in to the new system and checks that what the decision keeps is there. Not on Talos, which has no SSH | the install has succeeded all the same; the message says what is missing, or that nobody could look. Cancelled here, or at the deadline, the operation fails, and the install's entry still says that the system is installed |

An install takes some minutes, on dedicated hardware longer than on a
cloud server, and one that [keeps the data](#how-it-runs) of a running
server at least two minutes more. After 90 minutes meshi gives up and
cleans up. The
operation's progress shows the installer's lines as it writes. The steps
are those of ump's installation library, which meshi runs; [cancelling
it](#cancelling-an-operation) works as for every operation of several
steps.

### The two looks

The disks are looked at twice before anything is written:

- **Before the restart** (`look`), in the system that runs. Anything
  there that the decision does not cover ends the install before the
  server is restarted: `Nothing was written and robot-main-2345678 was
  not restarted. Since anna decided: data/mail (40 GB) on V1G0AAAA is
  new. It would be lost`. Where
  meshi cannot log in, the server is off, or the user is not `root`,
  it goes on: the second look counts. On a server that waits in the rescue
  system it is a look there. After an install that failed while writing, the
  server may still run a rescue system. That system does not count, and what is
  on the disks is compared as [below](#installing-again).
- **Right before the first write** (`check-disks`), in ump's rescue
  system, with ump's rules. Any difference ends the install with nothing
  written, and the server starts its old system again: `Nothing was
  written. robot-main-2345678 starts its old system again. Since anna
  decided: …`. The look and its comparison are stored in the
  `MeshiHostDisks` (`status.survey`, `status.lastCheck`) before the
  install goes on or ends, and the condition `DisksFree` says `Changed`.

Some things only the second look finds: what is on a server that lets
nobody in, a disk replaced since, another machine behind the same
address, and a disk layout of the profile that does not fit the disks.
Each of them costs two restarts and writes nothing; on a server that
waits in the rescue system it costs none, and leaves the server in ump's
rescue system. An install waits for
nobody: after a difference, look at the server, decide again, and ask
again. Where the data is kept, there is [a third
comparison](#how-it-runs): what the installer says it would write.

With the way `erase`, the provider's volumes, such as a Hetzner Cloud
Volume, are written to only where the decision names them, and USB and
read-only disks never.

### How it ends

| End | What it leaves | Its message, for example |
|---|---|---|
| it went through | the new system runs, and the host is `Held` until somebody [releases](#releasing-a-host) it. The decision it used is gone, and `status.afterwards` of the `MeshiHostDisks` says `Passed`, or `NotLooked` after every install of Talos | `Debian GNU/Linux 13 is installed as web-01.example.com. Held until someone releases it` |
| it went through, and something that was to stay is not there | the same, and `status.afterwards` says `Failed` with what is missing | `Installed, but not mounted or not there: data/vm1 was to stay, and it is not there` |
| Talos went through, and nobody has seen it run: a worker answers only once it reaches its control plane | the same. The server may wait for its control plane, or not have started | `Talos (v1.15.0) is installed as web-01, and nobody has seen it run: a worker answers once it reaches its control plane at https://203.0.113.10:6443. If it does not come up, try one hard reboot, then look at the network in its machine configuration and at a firewall before port 50000. Held until someone releases it` |
| stopped before the restart | the server as it was; no hold, or the one there was before | `Nothing was written and robot-main-2345678 was not restarted. Since anna decided: …` |
| stopped in the rescue system, before the first write | the server back on its old system, or off again; no hold, or the one before | `Nothing was written. robot-main-2345678 starts its old system again. Since anna decided: …` |
| the same, on a server that [waited in the rescue system](#an-install-on-a-server-that-waits) | the server in a rescue system; no hold, or the one before | `Nothing was written. robot-main-2345678 stays in ump's rescue system. Since anna decided: …` |
| the installer refused before it wrote | the same | `run-installer of install failed: refused on the server: the installer stopped before anything was written to the disks (exit status 2): install.sh: …; nothing was written: robot-main-2345678 starts its old system again; cleanup: done` |
| failed while writing | the server in ump's rescue system, the host held, the decision still used by this install | `Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release` |
| Talos is written completely, and meshi did not see it run: a control plane did not answer for 15 minutes, another cluster's Talos answers, or one without a configuration | the server as it is, the host held, the decision still used by this install | `verify of install failed: another cluster's Talos answers at 203.0.113.10 (where the server's screen stands still, one hard reboot helps); cleanup: done; the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release` |
| the server started its old system after writing | that system runs, and the host stays held | `The new system is installed, but robot-main-2345678 started the old one from S675NX0T123456. Nothing is lost` |

meshi never starts a server from disks it may have written half: after
the installer began, a failure leaves the server in ump's rescue system,
which runs from memory until the next restart. The old system's message
names the disk it started from, by its serial number, where that disk
was not written to.

### Installing again

A host held with the reason `Install` can be installed again, with a
decision about what is on its disks now. After an install that failed
while writing, the same decision counts again, without a new question,
and with what the first install wrote to: ask for `install` once more,
with the same `decision`. The server is reset into the ISP's rescue
system again for it, which ends the ump rescue system that waits; one
that keeps the data [goes on in it
instead](#when-it-fails-while-writing). Or [release](#releasing-a-host)
the host and decide anew; the disks stay as they are. If they looked empty
before that install, the look counts no more: the host is as one that nobody
looked at.

What the first install wrote counts only as it left it: a disk whose
partition table has another GUID than the install gave it, or a system
that starts from it, is a difference like any other. So is a partition of it
that is mounted in the rescue system when meshi looks there; where meshi knows
the host key of the server's own system, it does not log in there. What somebody
adds under the partition table of the install counts as the install's, and the
next one writes over it. So after a server was repaired by hand, decide again.

Looking at the server in between (`inspect`) does the decision no harm. Where
something changed, undo it (unmount the partition, put the disk back) and
`inspect` again: the same decision holds then.

Only an install that did not go through leaves half-written disks. One
whose new system answered, and which was cancelled or ran out of time
while it looked at the disks afterwards, leaves its decision and what it
wrote behind; an install with that decision compares the disks with it
like any other. The new system on them is a difference: nothing is
written, and the server runs, or is switched off, as before. Decide
again.

An install again that ends before its own installer writes (it is
cancelled, its rescue system is refused, the disks differ) never starts
the server from the half-written disks either. It disarms the rescue
system and leaves the server where it is, in a rescue system, or [shut
down](#when-it-fails-while-writing) by an install that keeps the data;
the host stays held for the first install, which keeps the decision and
what it wrote to. Its message adds `the disks may be half-written: install
again, or release`; where the disks differ, it says `Nothing was
written. robot-main-2345678 stays in ump's rescue system. Since anna
decided: …`.

### What meshi records

`status.installs` of the host keeps the last 10 installs that reached
the installer: the profile, the hostname, the system, the administrator,
the versions of ump's rescue system and of the image, the decision's way
and hash, how many volumes it kept (`kept`) and where the old system's
files are (`keptRoot`), who asked, when, and how it ended
([HostInstall](reference.md#hostinstall)). The history gets an entry
`Installed` with the system, the hostname, the profile and the new host
key. The operation's event in the audit log carries the decision's hash
and way, how many things were lost and how much they held, and whether
the install removed [the server's own
login](#when-meshi-removes-the-login).

An install may leave the server the system that it ran before: the
installer refused, somebody cancelled it in time, or the server started
its old system again. The install's entry says so then (`oldSystem`). If
meshi installed that system, it still [logs in
there](#logging-in-to-an-installed-server) as before, and the entry of
that install stays, however many come after it.

### Logging in to an installed server

meshi logs in to a system it installed as the profile's administrator
(`ump` for the published profiles), on port 22, with the account's key
only (not to [Talos](#a-server-without-ssh), which has no SSH); the account's port, user and password are for other servers. A
`look`, an `inspect` and an `acquire` do the same. When the account's key
changes, put its new public key on the installed servers yourself: meshi
writes it to none. A [login of the server's
own](#a-server-with-a-login-of-its-own) that the server had before is gone
with the old system. One that you set later goes before all of this.

### A server without SSH

[Talos](#talos) has no SSH, no users and no shell: `talosctl` is the way to
it. So meshi treats a server that it installed Talos on differently, until
the server gets another system or a [login of its
own](#a-server-with-a-login-of-its-own):

- `inspect`, `acquire` and the [terminal](ui.md#a-terminal-on-the-server)
  are refused, and the answer says that Talos has no SSH. The hardware facts
  of the host stay.
- Nobody can look at its disks while it runs. What the last look found went
  with the old system, so the disks count as [not looked
  at](#what-is-on-the-disks).
- Its disk holds the cluster's keys, and perhaps its database. So the host
  is `Pending` after the [release](#releasing-a-host) until somebody decides
  about its disks. [Look through the rescue
  system](#acquiring-through-the-rescue-system) (`acquire-rescue`), then
  decide, or decide [without a look](#deciding-without-a-look). After such a
  look the server starts Talos again. meshi waits 5 minutes for a system
  with SSH there, and the message ends with `the server was started from its
  disks, and does not answer yet`. With Talos that is no fault.
- Power, reverse DNS, holds, archives and refreshes work as on every host:
  the ISP does them. The shutdown before the rescue system presses the power
  button, and Talos obeys it.
- Another system goes over Talos as over any other: look, decide, install.
  From then on the server has SSH again.
- A release, an archive and a deletion erase nothing. The disk keeps the
  machine configuration with the cluster's secrets
  ([security](security.md#the-machine-configuration-of-talos)).

## Keeping the data

A server whose system is to be renewed, and whose data is to stay, need
not be emptied first. With the decision **Keep the data, replace the
system** an [install](#installing-an-operating-system) puts the new
system in the old one's place: no disk is wiped, no partition table,
array or volume group is changed, and the profile's disk layout is not
applied. The old root is formatted, and a separate `/boot`; every other
volume and partition of the old system stays as it is and is mounted
where the old system had it. It needs ump v0.12.0 or newer in [the
storage](profiles.md#the-storage).

**Keeping data is no backup.** meshi compares three times what will be
written with what you decided, but a disk may fail while it is read, and
a program that is not stopped leaves its files as they are at that
moment. Have a copy of what matters.

### What goes and what stays

| | What happens to it |
|---|---|
| the old root | formatted, with everything on it: the system, `/etc`, `/root`, and every folder that is no volume of its own, such as `/srv`, `/home` or `/var/lib/postgresql`. The columns name the larger folders with data, with a `!`; they are a reminder, not a complete list |
| a separate `/boot` | formatted; one under 300 MB stays unused, and the new `/boot` is on the root |
| the EFI system partition | stays, and gets the new system's boot loader |
| volumes and partitions that the old system mounts (its `/etc/fstab`) | stay, and are mounted where they were |
| a separate `/var`, `/var/lib` or `/var/cache` | stays, but the new system has its own: it is found at `/var.old`, `/var/lib.old` or `/var/cache.old` |
| a separate `/usr`, or another folder of the system itself | stays, and is not mounted: the new system has its own |
| an encrypted volume | stays locked. Where the old system opened it with a key file, the new one does; else it is mounted once somebody gives its passphrase |
| ZFS pools | stay untouched. Ubuntu imports them when it starts; on Debian that is yours to do |
| what else the old system does not mount: other volumes, partitions and disks | stays untouched, and the new system does not mount it |
| what lies in a file, or on a disk that was not found | counts as gone: nobody can say whether it stays |

Files on a volume that stays keep their numeric owners, and the new
system gives its accounts numbers of its own: compare them before a
service such as a database starts on them. What ump does with each line
of the old `/etc/fstab`, with LVM, RAID, LUKS, btrfs and ZFS, and with
owners is in ump's [Keeping the
data](https://github.com/ofzhur/ump/blob/main/docs/keep-data.md).

Two things can be switched:

- **Erase** beside a volume that stays: it is formatted too, and the new
  system mounts it where it was, empty. It is offered for what the old
  system mounts in one place; ump has the last word. **Keep it** takes
  that back.
- **Keep the old system's files too.** The root is not formatted: the old
  system's files move to a folder of the new one, such as
  `/old-root-20261217-113000` (of a btrfs subvolume: the subvolume
  `NAME-old-DATE`), and the new system goes beside them. The root needs
  room for it: the new system's own size and 1.1 GB. Remove the folder
  yourself once you have what you need from it.

### Choosing it in the UI

The choice stands first in the panel [**What happens to its
disks**](#deciding-in-the-ui) and in the dialog of [Install
OS…](#installing-a-system-from-the-ui):

```
 (o) Keep the data, replace the system
       The old root is formatted. Partitions, "data" and its volumes stay
       and are mounted where they were.
 GONE                       STAYS                              NEW
 Debian 13 on md1           data/pg      xfs, 280 GB used      the system you choose
   ! /srv  96.5 MB            at /var/lib/postgresql  [Erase]  when installing, in the
                            data/vault   encrypted, locked (1) old root's place
 (1) data/vault stays locked, and is mounted at /srv/vault once somebody opens it
 Keeping data is no backup
 [ ] Keep the old system's files too, in /old-root-DATE
```

The choice is grey where the look does not say what the old system
mounts: `this look does not say where the old system mounts its volumes:
look at the server again`. So it is with every look from v0.1.0-rc.4 or
older: [look](#what-is-on-the-disks) once more after the update. Where
the new look says the same, the old system's `/etc/fstab` names nothing,
and only *disk by disk* is left.

A number at a line leads to the note about it. Where the server has two
old systems, the panel asks `Which system is replaced?`; the other one
stays, and the server may start that one, which a note says. After
saving, the panel says `It can be installed, and no cluster claims it:
its data is to be kept.`

Such a decision never frees the server: the host's condition `DisksFree`
says `KeepsData`, the host is `Pending` from then on, also [without the
gate](#the-condition-disksfree), and no cluster claims it. That stays so
after the install and its release, until somebody frees the disks. Where the
account has its servers wait in the rescue system, the host is `Available` while
the install [can start there](#keep-on-waiting): it is ready for that install,
and for nobody else. Like
any other, it runs out after 30 days where something known is lost, such
as a folder with data on the old root.

### With the API and kubectl

The wish is `{"way": "keep"}`. `keep` says more, with the keys of the
things in `survey.things` of `GET .../disks`:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"way": "keep", "keep": {"root": "", "keepRoot": false, "format": ["t9"]}, "profile": "debian-13"}' \
    "$API/hosts/default/robot-main-2345678/disks/plan" \
    | jq '{hash, resourceVersion, problems, gone: [.gone[].name], stays: [.stays[] | {name, mounts}]}'
```

`root` picks the old system where there are two, `keepRoot` keeps its
files, `format` names volumes to format too, and `profile` asks whether
that system can be installed so. Then [save the
decision](#with-the-api) and ask for the `install` with its `hash`, as
for any other. `free` is refused with `422`: `a server whose data is
kept is not for others`.

With kubectl, `status.lastCheck.plan` of the `MeshiHostDisks` has what
the installer said it would write, as ump's JSON, and `status.disks.way`
of the host is `keep`:

```console
$ kubectl get mdisks robot-main-2345678 -o jsonpath='{.status.lastCheck.plan}' | jq '.format, .keep'
```

### Before you install

- **Stop your databases** and whatever else writes to the volumes that
  stay. The shutdown ends them, ready or not. On a server that [waits in the
  rescue system](#keep-on-waiting) nothing of its own runs any more.
- **Copy what you need from the root**: `/etc`, crontabs, `/root`, home
  folders and databases that are no volume of their own. Or keep the old
  system's files.
- **Let meshi in as `root`, or as a user whose `sudo` asks for no
  password.** The server is shut down over SSH, always with the account's
  key. If the server has [a login of its
  own](#a-server-with-a-login-of-its-own), meshi takes the user and the
  port from it, but not its password or private key: put the account's
  public key on the server for that user. A server that lets nobody
  in is not installed this way, unless it is off.
- **Name volumes in `/etc/fstab` by `UUID=` or `LABEL=`**, not as the
  kernel names them (`/dev/sdb1`): the rescue system may name them
  otherwise.

### Which systems can

Ubuntu and Debian take an old system's place. NixOS, Arch Linux, CachyOS
and Talos cannot yet: for them choose *disk by disk*, with *Leave as it
is* for the disks with the data; the new system does not mount those.
The API refuses an install of such a profile, the dialog shows it grey,
and [`keepReason`](api.md#os-profiles) of a profile says why.

The old system may be any Linux whose `/etc/fstab` mounts the file
system that it is on at `/`. ump does nothing that it cannot do with
certainty. It refuses, among others:

- an encrypted root, a root on ZFS or on a USB disk;
- a server that starts with UEFI without an EFI system partition, and a
  server that starts with BIOS from a disk without room for a boot
  loader;
- a root smaller than twice the new system, or, with the old system's
  files kept, without room beside them;
- a btrfs root whose file system holds other data at its top, or that
  lies on several disks: there, keep the old system's files, or choose
  disk by disk;
- a file system that was not unmounted cleanly and shows no system (xfs).

Most of it shows in the panel, as the reason under the grey choice. What
only the installer can tell ends the install with nothing written. The
whole list, with what to do about each, is in ump's [What is
refused](https://github.com/ofzhur/ump/blob/main/docs/keep-data.md#what-is-refused).

### How it runs

The steps are [those of any install](#its-steps). These differ:

| Step | With the data kept |
|---|---|
| `check` | the installer in ump's storage must be able to say what it would write (the capability `keep-plan`, ump v0.12.0); else the install ends here, with nothing changed |
| `look` | must go through: the server is off, or its own system runs and lets meshi in as somebody who can shut it down, and its disks can be read. A rescue system that somebody started at the ISP is not its own system: nobody knows how that ended ([what to do](#keep-on-waiting)). Otherwise the install ends with `Nothing was written and robot-main-2345678 was not restarted.` or `robot-main-2345678 lets nobody in, so it cannot be shut down cleanly: meshi shuts it down with the account's key only. …` |
| `enter-provider-rescue` | arms the rescue system, **shuts the running system down** over SSH and waits until it is down: it has 5 minutes to go down, and counts as down once nothing has answered there for 2 minutes. Only then the provider resets the server, so that the volumes that stay are unmounted first |
| `check-disks` | compares the disks with the decision, then asks the installer what it would write, compares that with the decision too, and stores it in `status.lastCheck.plan`. Anything it would format that you did not agree to, or not keep that you were promised, ends the install with nothing written |
| `run-installer` | writes only while the installer's plan is still the one that was compared |
| `look-after` | checks that every volume that was to stay is there **and mounted where the decision says** |

**A server that does not shut down is not reset.** A reset would cut off
what still writes to the volumes that stay. After 5 minutes the install
ends with `robot-main-2345678 did not shut down. Nothing was written, and
it was not reset. Stop what hangs there, or look through the rescue
system`; the rescue system is disarmed and the hold goes. The shutdown
that the server was told may still go through later, and then nobody
starts it again: the message adds `its system took the shutdown and may
still go down: once nothing has answered there for 2 minutes, reset it`.
Wait for that long: a server that has just gone silent may still write.
One that is down is halted with its power on, so `power-on` does nothing
there; a [`reset`](#what-each-action-does) starts it. The note is of the
last look at the server: it is not there where somebody started it
meanwhile, and where that was into the rescue system, it says so
([troubleshooting](troubleshooting.md#the-server-did-not-shut-down)).

**What meshi cannot see.** From outside, a server that is down only
answers nothing. A system may take its network down first, and still
stop its services and unmount its volumes. So meshi waits for 2 minutes
of silence, which is longer than the 90 seconds that systemd gives a
service to stop. A service whose unit has a longer `TimeoutStopSec`, as
some databases and virtual machines have, may need more. Where the
network goes before such a service has stopped, the reset may still cut
it off, and the volumes are not unmounted cleanly. Stop it yourself
before you ask for the install, or shut the server down and switch it
off: a server that is off needs no shutdown.

**Nor is one that meshi does not know.** Before the shutdown the server
must show a host key that meshi has recorded, or that of a system which
an earlier install started there: another machine at the same address
could take the shutdown in its place. Otherwise the install ends with
`could not be shut down: what answers there is not known as its system`,
with nothing written and nothing reset. The look at the running system
records the key, so this happens only where something else answers than
before, or where a server that meshi never logged in to was off when it
was to be looked at, and somebody switched it on since. The host key that
somebody confirmed for a [login of the server's
own](#a-server-with-a-login-of-its-own) does not count until meshi has
logged in to a system that shows it.

Cancelled, or ended by a difference, before the first write, the server
starts its old system again, as in every install, also where it was
cancelled during the shutdown: once the server is down, which takes the
same 2 minutes of silence, meshi resets it. Do not start it yourself
meanwhile: a server that boots answers nothing either, and meshi would
reset it again. meshi does not reset it where something answers there
that it does not know, or where the server, once it was reset into the
rescue system, refuses connections for 5 minutes: `it runs a system that
meshi does not know, which may be the provider's rescue system: look at
it, and reset it if it is`. That is so on Hetzner Cloud also where
somebody started the server during the shutdown into the rescue system
that meshi had armed, for Hetzner Cloud does not say which host key that
one has. Nor does it after [an install that failed while it
wrote](#when-it-fails-while-writing): nothing starts the half-written
system.

A server that was off before is switched off again. Its power is cut only
while it shows that it is in the rescue system. Where its firmware
started its old system in place of the rescue system, it [stays
on](#where-the-server-starts-its-own-system). Where somebody started its
old system meanwhile, or nothing says what runs there, it is asked to
shut down, and asked again where the provider did not take the request,
or where nothing answered then and something does now. When it is still on
5 minutes after the provider took it, it stays on: `the server was off
before, and its system still runs: meshi does not cut its power; log in
there and shut it down`
([troubleshooting](troubleshooting.md#the-server-did-not-shut-down)).
Another host key than the recorded one does not say that this is the
rescue system: the server may have been installed anew since meshi last
logged in to it. Hetzner Cloud reports no host key of its rescue system.
So after a cancel before meshi got in there, the rescue system is asked
to shut down as well.

After it went through, the message is the same as for any install. A
volume that is there but not mounted reads `Installed, but /srv/vm1 is
not mounted: data/vm1 is there and unchanged`. An encrypted volume that
waits for its passphrase counts as kept.

<a id="keep-on-waiting"></a>
### Where the server waits in the rescue system

A server that [waits in the rescue system](#a-server-that-waits-in-the-rescue-system)
has shut its old system down before it was moved there, as a rule. Then nothing is
left to shut down, and an install that keeps the data starts from there, as [one
that erases](#an-install-on-a-server-that-waits) does: meshi looks at the disks in
that system and loads ump's rescue system from it. The server is not restarted
before that, and the ISP is asked for nothing. You can also decide there to keep
the data: the look that the server was moved with is enough.

It starts there where both hold:

- the server is `Ready` there, or `NoAnswer` and it answers again;
- [`clean`](#what-the-host-says) is `true`: the old system shut down before the
  move, and nothing ran from the disks since.

Otherwise the install is refused, by the API and again in `check`, before anything
happens to the server: `robot-main-2345678 waits in the rescue system, and an
install that keeps its data cannot start there: ...`, and then why. (In `check`
meshi looks at the server first, and the message begins with `Nothing was written
and robot-main-2345678 was not restarted.`)

| `clean` | Why |
|---|---|
| `false` | `its old system was not shut down cleanly, as it was reset, or its power cut, while it ran`. That is so where the move [was allowed to reset the server](#when-the-server-does-not-shut-down), by its request or by a decision that the disks might be erased, and did |
| absent | `nobody knows whether its old system was shut down cleanly`: the server was off before the move, or went off since, or is in a rescue system that meshi did not see start; or meshi did not know the system that shut down for the move, by its host key |

**What to do then**: `start it from its disks, and install once its system runs: the
install shuts it down cleanly itself`. Choose **Start from its disks…** in the panel
*Rescue system*, or ask for a `reset`. The old system starts, and repairs its file
systems from their journals as after any power cut. Look whether it is all right.
Then ask for the install, with the same decision: it goes [the usual
way](#how-it-runs), and shuts the system down first. You need not wait for the start:
an install that you ask for right after it looks again until 5 minutes after that,
and the progress says `its own system does not answer yet, ...`.

`Where the account's key does not get in there, have it wait in the rescue system
again first, without a reset`: such an install cannot log in to shut the system down.
The move can shut it down with the ISP's button, which needs no login. Do not allow the
reset in that move. The install starts in the rescue system then, if meshi saw one of
the old system's host keys as the move began: where nothing there answers meshi,
`clean` is absent after the move, and the server has to be in its reach once. A server
that is in a rescue system which is not ready can be moved there again at once, with
`then=wait`, where `clean` is `true`.

**When such a server restarts while it waits**, its own system runs with the data
again, and meshi [does not move it back by itself](#when-a-server-that-waits-restarts).
Install as it is: the install shuts that system down first. Or move it there once
more, and install there. In an account that has its servers wait there, the host is
`Pending` until then. Decide to keep the data only after meshi moved a server back,
and `clean` says whether the install can start there, as after any other move.

**What meshi checks there.** Whoever has the account's key may have logged in to
the rescue system, and the jump into ump's ends it without a shutdown. So `look`
asks that system first what uses the server's disks:

- a file system that is mounted for writing, in any container or `chroot` too, or
  that is still in use after it was unmounted;
- swap, a pool of ZFS, an array or a volume that rebuilds, checks itself or moves;
- a program that has a disk or a volume open for writing, such as a repair or a
  copy, in a `chroot` too.

A loop device that lies on one of the server's volumes, such as the disk of a virtual
machine, counts as that volume.

If there is one, the install ends, and the server waits on: `Nothing was written
and robot-main-2345678 was not restarted. Its disks are in use in the rescue system
that it waits in: /dev/mapper/data-pg is mounted at /mnt (ext4). Unmount or stop
that there, or let it finish, then install again`. So it does where meshi cannot
find that out. In some rescue systems, such as Hetzner Cloud's, a disk that is mounted
only for reading ends the install too: ump's look at the disks cannot tell such a
system from one that runs from that disk. Right before the jump meshi asks once more,
and has that system refuse from then on whatever would write to the disks, partitions,
arrays and volumes that are there. So leave the rescue system alone while an install runs: a volume that
somebody starts there after that can be written to until the jump. The refusal is a
setting in its memory and changes nothing on a disk. If the install ends there, meshi
takes it back. Only where the rescue system does not answer any more then, its disks stay
read-only until it ends.

**A file system that was not unmounted cleanly.** `look` also reads whether the
file systems were (ext4, xfs and btrfs). Where the old system had mounted one that
was not, it did not shut down as the ISP said. The install ends, and the host says
`clean: false` from then on: `Its old system did not unmount data/pg
(/var/lib/postgresql) cleanly before it was moved to the rescue system: start it
from its disks, and install once its system runs: ...`. One that the old system does not mount says
nothing about its shutdown: the install goes on, and leaves it as it is. A warning
about it is in the progress and in the message at the end. A file system in an
array or a volume group that the rescue system has not started is not seen here.
For the old root, ump's installer looks once more after the jump: where it was not
unmounted cleanly, the install ends before it writes. On a server that the install
shut down itself, or that was off, it goes on, and says so in the same two places.

`check` also finds out when the server is not there any more. It never restarts
the server for that:

| It finds | The install |
|---|---|
| the server's own system, by its host key | goes the usual way: it looks there, shuts the system down, and only then restarts the server. The progress says `its own system runs again: meshi shuts it down first, as on any server that runs` |
| nothing that answers there, for 2 minutes | ends: `Nothing has answered for 2 minutes in the rescue system that it was in. ...`. The host is `NoAnswer` from then on |
| the same, and the ISP says that the server is off | ends: `It is off: the rescue system went with its power, and nobody knows what ran there before. ...`. The host says so from then on, without a `clean`. If nothing ran there since the move, install again: there is nothing to shut down on a server that is off. Else switch it on, so that it starts from its disks, and install then |
| a system that meshi does not know, or, for 2 minutes, one that takes no SSH connection | ends, as [an install that erases](#an-install-on-a-server-that-waits) does |
| the rescue system, which refuses the account's key, or for which the account has another key by now | ends: `It does not wait ready any more: ...` |
| nothing, as meshi itself has no network for 2 minutes | ends, and the server waits on |

It ends with `Nothing was written and robot-main-2345678 was not restarted.` in
each of these.

An install that started there and ends before it wrote leaves the server where it
is, and starts nothing: it waits on, or stays in ump's rescue system after the
jump. The old system and its data are as they were, `clean` stays as it was, and
the message says so: `its old system and its data are as they were: start it from
its disks, or have it wait in the rescue system again`. One that ends after the
jump, before ump's rescue system answered, does not know that: somebody may have
restarted the server meanwhile. Then `clean` is absent, and the message says `nobody
saw whether that is ump's, or whether its old system ran before it`, and what to do.
Where ump's installer found that the old root was not unmounted cleanly, `clean` is
`false`, and the message says that and what to do, also when the install ended for
another reason: `nothing was written; its old system did not shut down cleanly before
it was moved to the rescue system (...): start it from its disks, and install once its
system runs: ...`.
Once the installer has written, what comes next holds, as for a server that ran.

### When it fails while writing

`Writing had begun: mkfs.ext4 failed. The old root is gone. "data" (5
volumes) was not touched; cleanup: done; the new system may be
half-written: install again, or release; the server stays in the rescue
system`: the volumes that stay were not written to, and the server stays
in ump's rescue system, held. Where the installer was not seen to write,
the message says `Writing may have begun` and `The old root may be gone`.
Its end says where the server is, by a look after the failure: somebody
may have started it from its disks meanwhile
([troubleshooting](troubleshooting.md#an-install-failed)).

Ask for the `install` again, with the same decision. It goes on in that
rescue system, without a restart: before the installer formats the root
it saves what it knows of the old system, and for some seconds that is
in the rescue system's memory alone. So **do not restart the server**
between the two. The decision [holds until
then](#when-a-decision-holds): you may look at the server in between,
and saving the same decision again changes nothing.

Where that is lost, because the server was restarted meanwhile, no
install with this decision gets further. The message says so: `The
installer finds no old system on md1 any more: what it saved of it went
with the rescue system it was in. "data" (5 volumes) was not touched.
No install with this decision gets further: use ump's command line
(--keep-data --root), or decide disk by disk and leave them as they
are`. The two ways out:

- **Decide again, disk by disk**, with *Leave as it is* for the disks
  with the data. That works where the data is on other disks than the
  old root; the message names what it would erase (`which erases "data"
  (5 volumes): it is on the old system's disk`).
- **ump's command line**, `ump server reinstall NAME --keep-data --root
  DEVICE`, which installs onto the root and leaves everything else as it
  is; the lines of the new `/etc/fstab` are then yours to write.

A server that was moved into the ISP's rescue system after such a failure is the
same: what was saved went with ump's. An install that keeps the data does not
start there: `an earlier install may have left its disks half-written, and what the
installer saved of its old system is not in the rescue system that it is in: switch
it off, then install again`. Do not start it from its disks. Where an install finds
such a server off, it ends with `It is off, and the rescue system went with its
power: install again`, and the next one goes on as on any server that is off.

A server that somebody started again by hand after such a failure may
run half a system, or none. When an install says that it could not be
shut down, look at its console. Where its old system runs, shut it down
there; then switch the server off at its provider: an install of a server
that is off shuts nothing down.

meshi does not start a server from half-written disks, also where an
install shut it down and was cancelled before the restart. The message
then ends in `install again, or release; its system took the shutdown and
may still go down: switch it off at its provider only once nothing has
answered there for 2 minutes, then install again`, or in `the server may
be shut down: switch it off at its provider before you install again`
where nothing says that the system took the shutdown. Wait for the 2
minutes there too: the volumes that stay may still be mounted.

**Written, but not seen.** Where the installer was done, and the new
system then did not answer, or the install was cancelled, the message
ends in `the new system is written completely, but meshi did not see it
run: look at the server; to install again, decide about its disks again;
or release`. It goes on with `; the server stays in the rescue system: a
reset starts the new system` where the install ended before the server
was restarted. The new system is in the old one's place, with its data, and
another install with the same decision does not replace it: it ends with
`The system that the last install wrote runs there, in place of the one
that anna decided about` (or `... is on md1, in place of ...`, where it
looked in the rescue system). So look at the server's console. Where the
new system runs, release the host. Where it does not, or you want another
one, look at the server and decide again: the choice *Keep the data,
replace the system* is then about the new system. An install with that
decision shuts the new system down first, and starts it again where you
cancel it then. Once the server is in the rescue system it stays there
when the install ends before it writes: `the server stays in the rescue
system: install again, or release the host and reset it`.

Somebody may start the server into the new system before the install does.
The install then does not restart it again: it goes on with the look at
the new system.

## Installing a system from the UI

On a host's page, **⋮ → Install OS…** installs an operating system on
the server: one that ump's storage publishes, or a profile of your own
([OS profiles](profiles.md)). It is the `install` of [installing an
operating system](#installing-an-operating-system), and needs
`hosts.operate` and `hosts.install` in the host's namespace. What it
looks like, in words:

**The disks first.** The dialog opens on what happens to the server's
disks. Where nobody decided, it holds the choice of [deciding in the
UI](#deciding-in-the-ui): *Keep the data, replace the system*, *Choose
disk by disk* or *Erase everything and start over*, with what is gone
and what stays beside it. **Next**
saves the decision, and the dialog goes on. Where somebody decided, it
shows that decision as the panel does (`Decided: erase everything.
anna, 17 Dec 19:12. Until 16 January.`), what is gone and what stays,
and **Change…**; **Next** takes it as it is. Where the disks look
empty, it says `Its disks look empty.` and that meshi checks once more
in the rescue system before it writes anything. Where nobody has looked
at the disks, it says `Nobody has seen what is on its disks. Look at
them first, or decide without looking.` with **Decide without
looking…**, the choice of [deciding without a
look](#deciding-without-a-look). To see the two columns instead, close
the dialog and let meshi [look](#what-is-on-the-disks) first. A decision
that [no longer holds](#when-a-decision-holds) is not taken: the dialog
says what changed and asks again. Nobody has to know that the decision
and the install are two steps.

**Then the system.** The profiles meshi offers come first, then the
other published ones under **Other published profiles**, then your own.
A profile meshi cannot install is greyed out, with the reason under it,
such as a system ump installs in two steps, or, where the data is kept,
one that [cannot take the old one's place](#which-systems-can). Under the list, **Host name
of the new system** starts as the server's name, where that is a host
name. [Talos](#talos) has one field more, **Machine configuration**: paste
the file, or take it with **Choose a file…**. **Next** has meshi check it
first, which starts nothing.

**Then one page with everything.** Its title is `Install Debian 13 on
ax41-05`. Two columns say what is gone (`5 volumes, about 740 GB` and
the system `"Debian 12"`) and what stays (`"data/backup"`). Under
**What happens now**:

1. meshi looks at the disks again.
2. The server restarts into a rescue system. What runs on it stops.
3. There it is checked once more. If anything else would be lost,
   nothing is written and the old system starts again.
4. Debian 13 is installed, and the server starts it.

Where the server waits in the rescue system, the first two steps are
`meshi looks at the disks again, in the rescue system where the server
waits.` and `The install goes on from there: the server is not restarted
before ump's rescue system runs.` Below the steps the page says when it
restarts the server after all ([an install on a server that
waits](#an-install-on-a-server-that-waits)).

Where the data is kept there are five steps. The second says that the
system on the server is shut down, and that it is not reset when it is
not down after 5 minutes; the third that the server restarts into a
rescue system; the fourth that what the installer says it would write is
checked too; the last that Debian 13 is installed in the old root's
place, and that what stays is mounted where the old system had it.

Nobody saw the disks of a decision taken without a look, so the column
of what is gone says what the decision allows: `whatever is on its
disks: nobody looked at them`, `an old system, if that is all there is:
nobody looked`, or `nothing: the disks must be blank`. Where it allows
anything, the third step says `There nothing on the disks stops it:
whatever is on them is lost, and nobody will have seen it.`

Then: `Afterwards the server is held until someone releases it.`,
`meshi registers the account's key at the ISP if it is not there, and
replaces a rescue system someone else armed.` and `Stop your databases
first: the restart ends them, ready or not.` At the bottom: `Type
robot-main-2345678 to confirm`, a field, **Back** and the red button.
The button says what it does: **Erase 4 disks and install**, **Erase 2
disks and install**, **Replace the system, keep the data**, or
**Install** on empty disks. For a decision without a look it says **Install** where the server must be blank, and
**Erase the disks and install** where it may hold an old system or
anything. It stays off until the host's object name is typed, also for
empty disks. A Hetzner Cloud
Volume attached to the server is erased only where the decision names
it.

When something changed while the page was open, a yellow box says what
(`anna decided something else meanwhile.`) with **Look again**. When
the API refuses the install, the page stays open with its sentence,
such as `anna decided something else about ax41-05 2 minutes ago` or
`bob left ax41-05 alone on 17 Dec: it is in use. Release it first`, and
**Look again** goes back to the disks.

**While it runs**, the host's last operation shows the install in six
groups, the one under way marked:

```
looked again > rescue system > checking the disks | installing > starting > looking after
                                                  | from here on the disks are written
Nothing has been written yet.                     [ Cancel: the old system starts again… ]
```

Left of the line nothing is written: cancelling there cleans up, the
server starts its old system again (or is switched off again, if it was
off), and the decision stays. A server that was in the rescue system
before stays in one: **Cancel…** says so. Once the installer runs, the
strip says `Writing since 20:41.` (UTC), and **Cancel…** says `The disks are
half-written: the server stays in the rescue system until you install
again or release it.` Of an install that keeps the data it says that the
new system may be half-written, and that what was to stay is not
touched.

After an install that wrote and failed, there is no old system to go
back to. The next install says so left of the line too: `This install
has written nothing yet, but an earlier one wrote to the disks.`, and
**Cancel…** says that the server stays in the rescue system. An install
that keeps the data shuts the server down first. Up to its restart
**Cancel…** says that the server stays as it is, and may stay shut down.
Its last page says that if anything else would be lost, nothing more is written
and the server stays in the rescue system.

**How it ended** stands in the strip, with the operation's message
([how it ends](#how-it-ends) has them) and a next step:

| How it ended | The strip says | Next step |
|---|---|---|
| stopped before the restart, or in the rescue system before the first write, or the installer refused before it wrote | `Not installed.` | **Look at it and decide again** where the disks changed, else **Install again…**; after an earlier install that may have half-written the disks, with its system filled in |
| failed while writing | `Failed while writing.` | **Install again…**, with the same decision and system filled in; or release the host. **Look at it and decide again** where the data was to be kept and [no install with that decision gets further](#when-it-fails-while-writing) |
| the data was to be kept, the installer was done, and the new system did not answer | `Written, but meshi did not see the new system run.` | **Look at it and decide again**, or **Release…** where it runs ([written, but not seen](#when-it-fails-while-writing)) |
| the server started its old system after writing | `Installed, but the old system started.` | **How to change the start order** ([the old system started again](troubleshooting.md#the-old-system-started-again)) and **Release…** |
| it went through, and something that was to stay is not there | `Installed, but not everything that was to stay is there.`, and what is missing | **Release…** |
| it went through | `Debian 13 is installed.` | **Release…** |

The strip tells the two first apart by the message: where it says that
the disks may be half-written, writing had begun. An installer that
stopped before it wrote leaves the host its entry under **Installs**,
but nothing on the disks. An install whose new system answered counts
as installed, also where it was cancelled, or ran out of time, while it
looked at the disks afterwards. **Install again…** and **Look at it and
decide again** are off, with the reason beside them, where the menu
item would be, such as on a paused account.

After an install that went through, the host is `Held` (`held after an
install`) until someone releases it, and a decision that kept something
says so too: `Everything that was to stay is there.` The panel
**Installs** lists each install of the host, newest first: the system,
how it ended, the profile, the host name, the administrator, the
versions of the rescue system and of the image, what it kept (`5
volumes, and the old system's files in /old-root-20261217-113000`), who
asked and the message ([what meshi records](#what-meshi-records)). After an install
that went through with a fully qualified host name such as
`web-01.example.com`, it offers **Point 203.0.113.10's reverse DNS to
web-01.example.com…**, where the entry is another, to those with
`hosts.operate` and `hosts.update`, on an account whose provider sets
[reverse DNS](#reverse-dns). The host's history says `Installed, asked by
user:anna`. [Troubleshooting](troubleshooting.md#an-install-failed)
says what each failure leaves and what to do.

## Acquisition

With an account's [acquisition](accounts.md#acquisition) on, each of its
servers is looked at before the host is `Available`: meshi logs in
over SSH, reads the hardware, what the disks say of their health and
[what is on them](#what-is-on-the-disks), and compares the hardware
with what the provider says the server has. Until
then the host is `Pending`, and the condition `Acquired` says why
([concepts](concepts.md#acquisition)). Nothing is written on the
server, and nothing is switched.

meshi does this by itself for the servers that come after acquisition was
turned on; in an account that has meshi [take its new
servers](accounts.md#new-servers-by-themselves) only for those that may be new. On [the servers that were there
before](concepts.md#servers-that-were-there-before) something may run, so
meshi logs in to one of them only when somebody asks for it:

1. **Look**: ask for `inspect`. It reads the hardware and what is on the
   disks, and the host's page shows both. Where the server refuses the
   account's key, the message names the ways on: put the key on the
   server, give the server [a login of its
   own](#a-server-with-a-login-of-its-own), or look at it [through the
   rescue system](#acquiring-through-the-rescue-system), which restarts it.
2. **Take it or leave it alone**: ask for `acquire`, or [leave the server
   alone](#held-hosts-and-release) (`hold`). You may ask for `acquire`
   without a look before it: it looks as well.

These are the hosts that nobody has decided about yet:

```console
$ kubectl get mhost -A -o json | jq -r '.items[]
    | select(.status.acquisition.arrival == "Before" and .status.phase == "Pending")
    | "\(.metadata.name) \(.status.conditions[] | select(.type == "Acquired") | .message)"'
robot-main-2345678 this server was there before: look at it, then take it or leave it alone
robot-main-2345679 this server was there before, and has been looked at: take it or leave it alone
```

With the API, a host's `acquisition` has `arrival` (`Before`, `New` for a [new
server](#a-new-server-that-meshi-moves-there-by-itself), or `""` for the others) and the
same `message`. Of a server that came as a new one, and that meshi left to a person,
`arrivalMessage` says why.

The hosts of an account that are not acquired, and why:

```console
$ kubectl get mhost -l meshi.zhurko.de/account=robot-main -o json | jq -r '.items[]
    | .metadata.name as $name | .status.conditions[]?
    | select(.type == "Acquired" and .status == "False") | "\($name) \(.reason): \(.message)"'
robot-main-2345680 Waiting: the server is off: meshi acquires it once it is on
robot-main-2345681 RuledOut: the server has 1 disk, the provider names 2
$ curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?account=robot-main&acquisition=waiting,inProgress,failed,ruledOut" | jq -r '.items[].name'
```

In the UI, such a host says so beside `Pending` (`waiting for
acquisition`, `acquiring`, `acquisition failed`, `ruled out`; `look at it
first` or `looked at: take it or leave it alone` for a server that was
there before; `a new server: meshi makes it ready by itself` for one of those; [all of them](ui.md#the-words-beside-the-phase)), and its
page has an **Acquisition** panel with the checks.

### What an acquisition reads and checks

An acquisition reads what an [inspection](#getting-facts-over-ssh)
reads and replaces the host's hardware with it. It also reads what each
disk says of its health (`health` and `healthMessage` of a disk: `ok`,
`failed` or `unknown`, and why) and whether the server has a BMC
(`bmc`: its MAC and IP address). Both need a login as root, and
`smartctl`, `nvme` or `ipmitool` on the server; meshi installs nothing.
[What an acquisition runs](accounts.md#what-an-acquisition-runs) lists
the commands. [What is on the disks](#what-is-on-the-disks) it sees as
well, but that is none of its checks: a server full of data is
`Acquired` like an empty one. It checks:

| Check | Fails when | Says nothing when |
|---|---|---|
| `diskHealth` | a disk's own health check says it fails, or an NVMe drive has a critical warning | the login is not root, or no disk says how it is (no `smartctl` or `nvme`, a disk in standby, a virtual disk) |
| `diskCount` | the server has fewer disks than the provider names; more are fine | the provider names no disks, or the server's disks could not be read |
| `memory` | the server has less than 95% of the memory the provider names, as `lsmem` counts it | the provider names no memory, or the server has no `lsmem` and `MemTotal` is below 95% |

A check that says nothing is `notChecked` and rules nothing out. A
server from the server auction, or one of a product no longer sold, is
in no catalog: there only the disks' health is checked. The host is
`RuledOut` when a check failed, and `Acquired` otherwise.

What the provider names is in `status.acquisition.expected`, apart from
the hardware a login found; every `refresh` writes it. How the last
acquisition ended and what it checked are beside it:

```console
$ kubectl get mhost robot-main-2345681 -o jsonpath='{range .status.acquisition.checks[*]}{.name}: {.result}, {.message}{"\n"}{end}'
diskHealth: passed, no disk fails its health check
diskCount: failed, the server has 1 disk, the provider names 2
memory: passed, the server has 64 GB of 64 GB of memory
```

### What to do with a host that is not acquired

| `Acquired` | What to do |
|---|---|
| `Waiting` | Read the message. When nothing is in the way, it says that meshi logs in to the host by itself, at most 2 hosts of the account at a time: wait, or ask for `acquire` to have it at once. For a server that was there before it says that you look at it and decide. Otherwise it says what is missing ([hosts stay Pending](troubleshooting.md#hosts-stay-pending)). |
| `InProgress` | Wait: an acquisition takes a little over 4 minutes at most, one through the rescue system longer. When it has to ask the provider for the hardware and hits the rate limit, it waits 5 minutes first (the host's `lastOperation` says so). |
| `Failed` | The login or the script failed; the message says how. Put it right and ask for `acquire`. meshi also tries again by itself after an hour, but not on a server that was there before: one like that is `Waiting` again after an `inspect` that went through, and you can still leave it alone. Where the server does not let the account in, but you have a user and a password for it, give it [a login of its own](#a-server-with-a-login-of-its-own). Where meshi cannot log in to the server's system at all, ask for [`acquire-rescue`](#acquiring-through-the-rescue-system). |
| `RuledOut` | The message names what was found and what was expected. Have the drive or the memory replaced, or the server put right at the ISP, then ask for `acquire`. meshi does not try again by itself. When the host is fine as it is, [accept it](#accepting-a-host). |

Where the account has its servers [wait in the rescue
system](concepts.md#available-only-in-the-rescue-system), a host that is
acquired or accepted is `Pending` all the same until its server waits
there: ask for `acquire-rescue` with `then=wait`, which acquires it as
well.

`acquire` works on any host but an archived one, also on one that is
`Available`. If it finds something wrong there, the host is `RuledOut`
and `Pending` until an acquisition goes through or somebody accepts it;
if it fails, the host stays `Available`. With the account's acquisition
off, `acquire` records the facts and the checks, and the phase does not
change.

A hardware RAID controller often shows its drives as one disk. The
server then has fewer disks than the provider names and is ruled out,
although nothing is missing: accept it.

### Acquiring through the rescue system

`acquire` logs in to the system the server runs. A new dedicated server
may run none, or one that does not let meshi in. `acquire-rescue` reads
the same in the ISP's rescue system, which both Hetzner Robot and
Hetzner Cloud have: a small Linux that the server loads from the
network, for one boot, and that lets the account's SSH key in. **It
restarts the server twice, and whatever runs on it stops.** meshi has the
server's system [shut down first](#the-old-system-shuts-down-first), and cuts it
off only where you allow that. With
`then=wait` it restarts the server once and [leaves it
there](#a-server-that-waits-in-the-rescue-system). Somebody asks for it, for
one host, with the host's name. There are two exceptions, both in an account that wants
its servers there. After a restart meshi [moves a server
back](#when-a-server-that-waits-restarts) that waited there. And it moves [new
servers](#a-new-server-that-meshi-moves-there-by-itself), where the account says so.

A server that is in the ISP's rescue system already, for example because
it was ordered without an operating system, does not need this. Where that
system lets meshi in, `acquire` reads the same there and restarts nothing
([a server in the ISP's rescue
system](accounts.md#a-server-in-the-isps-rescue-system)). Only parts of old
systems on the disks can stay `cannot tell`: meshi [starts no
arrays](#looking-again-and-through-the-rescue-system) in a rescue system
that it did not start itself. `acquire-rescue` sees those, and restarts the
server for it.

In the UI, open the menu next to the host's buttons, choose **Acquire
through rescue…** and type the host's object name. With the API, give
the name as `confirm`:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "acquire-rescue", "confirm": "robot-main-2345678"}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

It needs `hosts.operate` and `hosts.update` (`operator` has both). It
does not run on a claimed host or on a server [somebody left
alone](#held-hosts-and-release), whatever `force` says, nor on one the
account does not list. Nor does it run on a host held for an install
that did not go through: its disks may be half-written, and
`acquire-rescue` ends by starting the server from them ([installing
again](#installing-again)). The account needs an SSH key, as the rescue
system is armed with it, also where the server has [a login of its
own](#a-server-with-a-login-of-its-own). A Hetzner Cloud account also needs
`acquisition.rescue.trustFirstHostKey`: Hetzner Cloud does not say which
host key its rescue system has, and the setting has meshi trust the first
one it shows ([accounts](accounts.md#a-rescue-systems-first-host-key)). An
account with the older `inspection.passwordToNewHostKey` has that already.

It may not start at once: see [one move after
another](#one-move-after-another).

Its steps:

| Step | What it does |
|---|---|
| `check` | reads the account's key and the server's power. It refuses what cannot work before anything is changed, also [a server that could not be seen to shut down](#where-meshi-cannot-see-whether-it-shuts-down) |
| `arm-rescue` | [registers the account's public key at the ISP](accounts.md#the-key-at-the-isp) where it is not there yet, and arms the rescue system with it, for the server's next start. The server runs on: when the ISP refuses, nothing has happened to it |
| `shut-down` | asks the server's system [to shut down](#the-old-system-shuts-down-first), and waits until the ISP says that the server is off |
| `enter-rescue` | switches the server on, which starts the rescue system, or resets it where it runs and [may be reset](#when-the-server-does-not-shut-down). It waits until the rescue system lets meshi in, at most 15 minutes, or until [the server's own system](#where-the-server-starts-its-own-system) answers instead |
| `collect` | logs in as `root` on port 22, runs what an [acquisition](#what-an-acquisition-reads-and-checks) runs, within 3 minutes, and looks at [what is on the disks](#looking-again-and-through-the-rescue-system), for at most 3 minutes and 15 seconds more |
| `leave-rescue` | disarms the rescue system where it is still armed |
| `stay` | only with `then=wait`, in place of `boot-back`: turns password logins off in the rescue system and [leaves the server there](#a-server-that-waits-in-the-rescue-system) |
| `boot-back` | resets the server back to its disks. A server that was off before is switched off again instead. One that answers nothing gets 5 minutes first, and is then brought back [without cutting off a system of its own](#a-server-that-answers-nothing) |

All of it takes a few minutes, on dedicated hardware longer than on a
cloud server; after an hour meshi gives up and cleans up. (The time
that it waited for its turn does not count.) The
operation ends once the server's own system answers, or once the server was
started from its disks and has answered nothing for 5 minutes, as it may have no
system of its own. The
operation's message says what it found and how the server was left:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.lastOperation.message}{"\n"}'
acquired through the rescue system: AMD Ryzen 5 3600 6-Core Processor, 6 cores, 64 GB RAM, 2 disks; the server starts from its disks
```

`the server starts from its disks` stands there only where it answered. One
that did not has `the server was started from its disks, and does not answer
yet`.

The host is then `Acquired` or `RuledOut` as after an `acquire`, its
hardware is what was found, and `status.acquisition.via` is `rescue`
(`running` after an `acquire`). The SSH host key meshi recorded of the
server's own system stays as it was: the rescue system has a key of its
own, new at each boot, which meshi keeps for the operation only.

<a id="the-old-system-shuts-down-first"></a>
**The old system shuts down first.** meshi presses the power button that the
ISP has for the server, once. That needs no login, so it works also where the
server lets meshi in with nothing.

| ISP | What is pressed |
|---|---|
| Hetzner Cloud | the `shutdown` action, which sends the server an ACPI signal, as the button of a computer does |
| Hetzner Robot | a short press of the power button (`power`), as for `power-off` |

Only the ISP's word that the server is off counts. A server that answers no
more may still write: often the network goes before a database is done. meshi
looks every 15 seconds, and asks the ISP for the power every 30 seconds, and only
while the server answers nothing. Robot [counts the
requests](#one-move-after-another): meshi asks it 6 times so, and every 5 minutes
after that, so a server that goes off late there may be off for up to 5 minutes.
Once the server is off, meshi switches it on, which starts the armed rescue
system.

Right before the press, and right before the start, meshi asks the ISP whether
the rescue system is still armed, where it armed it more than 5 minutes ago: a
restart that meshi did not see uses that up. One that is gone is armed again.
Else the server would shut down for nothing, and start its own system again.

On Hetzner Cloud this was tried on 23 and 24 December 2026 with the ISP's
images of Debian 12 and 13, Ubuntu 24.04 and 26.04, Rocky Linux 9 and 10,
AlmaLinux 10 and Fedora 45, freshly installed. Each was off 5 to 9 seconds
after the press, its file systems were clean, and its rescue system let in about
half a minute after that. A server with work to finish takes longer. **It was
not tried on a Robot server**: whether a dedicated server heeds the button is up
to its system, and some do not say whether they are on.

Nothing is pressed where there is nothing to shut down: the server is off
already; it runs a rescue system; or it answers nothing, and its disks were
empty at the last look, however old that is, and meshi began no install since.
The first is switched on, the others are reset at once. So where somebody may
have installed a system by hand since, shut that down yourself first. A server
that restarted by itself into the armed rescue system is not reset: meshi goes
on there.

Nobody may know which system runs on a server that somebody left in the rescue
system: its host says [`runs: Unknown`](#what-the-host-says) then. meshi takes it
for the server's own, which may have something to lose. It asks the system that
answers what it runs from. Unless that says that it runs from memory, meshi
presses the button, and resets the server only where it [may be
reset](#when-the-server-does-not-shut-down).

<a id="when-the-server-does-not-shut-down"></a>
**When the server does not shut down**, it runs on, and meshi does not cut it
off. After 15 minutes the operation ends:

```text
ax41-05 was asked to shut down, and still ran 15 minutes later. Shut it down yourself and try again, or allow the reset; cleanup: done; the server did not go off, and runs on: meshi does not watch it any more, so whoever shuts it down now starts it as well, or tries again
```

The ISP may answer the press with an error of its own (a status of 5xx). Nobody
knows then whether the server got it: meshi looks at the server, and presses a
second time where it is still on 90 seconds later. Where the ISP does not take
that one either, the message says so, with the ISP's last answer: `ax41-05 was
asked to shut down, but the provider did not say that it took the request to shut
down (...): it still ran 15 minutes later. ...`.

Until 30 minutes after the press the operation stays there and cleans up, and
says `the server was asked to shut down: meshi watches it until 14:32 UTC, and
starts it again if it goes off`. When the server goes off after all, meshi
starts it from its disks, and the end of the message is `the server went off,
and its own system runs again`. Somebody may restart it at the ISP meanwhile,
into the rescue system that was armed. Where that lets meshi in, or the ISP says
which host key it has, meshi resets the server back to its disks. Else the end
is `it runs a system that meshi does not know, which may be the provider's
rescue system: look at it, and reset it if it is`.

There are two ways to have it reset. Both cut the system off after 5 minutes,
and what it has not written by then is lost:

- **Allow the reset**, with the parameter `hard`: `"params": {"then": "wait",
  "hard": "true"}`, or in the UI with [the box in the
  dialog](ui.md#a-server-that-does-not-shut-down). It is for this operation
  only. `true` is its one value; without it no reset is allowed.
- **Decide that [the disks may be
  erased](#what-happens-to-a-servers-disks).** While that decision holds, nobody
  wants what is on them, and meshi asks no more. It has to come from what the
  last look found, and leave no data on another disk, or be for whatever is on
  the disks. A decision to keep the data, one that holds only for an old system
  or for empty disks and was made without a look, and one that ran out do not
  count.

<a id="where-meshi-cannot-see-whether-it-shuts-down"></a>
**Where meshi cannot see whether it shuts down**, nothing is pressed: some Robot
servers do not tell their power. `check` refuses such a server before anything
was armed, unless one of the two holds, or there is nothing to shut down: `the
provider does not say whether ax41-05 is on, so meshi cannot see whether its
system shuts down: nothing was armed, and the server runs on. Allow the reset,
which loses what that system has not written yet, or decide first that
everything on its disks may be erased`. With one of them the server is reset at
once. Where the ISP stops to say it only after the check, as it may while a server
goes down, meshi asks again for 5 minutes first.

**A server that meshi had shut down is started again**, also when a step after
that fails, with three exceptions:

- a server that was off before you asked is switched off again;
- [one that waited in the rescue system](#when-a-server-that-waits-is-moved-again),
  or may have been there, stays off;
- one of which the ISP does not say whether it is off, as some Robot servers. The
  start is a press of the same button, and would shut down a system that still
  runs. The operation ends with `the server may be off: look at it at its provider,
  and switch it on there if it is`.

When the ISP refuses the start, as it does for its rate limit, the
operation stays open and says `it is off: the ISP takes no requests now; meshi
starts it as soon as it does`. It asks again at least every 5 minutes, for up to
6 hours after the operation failed or was cancelled. So it does where the ISP
answers the start with an error of its own and goes on calling the server off; at
Hetzner Robot up to 10 minutes lie between two such starts. After these hours it
ends, with `the server is off: switch it on, or try again`. A meshi
that was stopped meanwhile goes on once it is back, however long that took, for
30 minutes at least.

Where the server answers nothing after the start, meshi asks the ISP 5 minutes
later whether it is on, and not sooner: the ISP's word may be some minutes old,
and at Robot a second start of a server that runs would shut it down. One that is
off then is started again, and once more 10 minutes after that. If it is off 20
minutes later too, it stays off, with the same message.

Where the operation ends before meshi knows how the server is, as with an account
that is deleted meanwhile, the message ends in `meshi asked the server to shut
down, and it may be off: look at it at its provider, and switch it on there if it
is`.

The operation's [audit event](security.md#the-audit-log) has `hard`, and with
`clean` whether the server's own system had shut down before meshi started the
server into the rescue system. While it waits, its host says so too
([`clean`](#what-the-host-says)).

**A rescue system that is armed already is left alone.** Somebody else
armed it, and the next restart of the server is theirs. The operation
fails with `a rescue system is armed already; meshi leaves it: disarm it
at the ISP or wait for whoever armed it`, and the server is not
restarted.

<a id="where-the-server-starts-its-own-system"></a>
**Where the server starts its own system** in place of the rescue
system, as its firmware tries the disks before the network, meshi leaves
it alone. It tells that system by its host key, or by what the system
says itself: it runs from a disk, and a rescue system does not. That
takes up to 3 minutes after the start, or as long as the system boots.
Then the operation ends, and the rescue system is disarmed: `ax41-05
started from its own disks again, not into the rescue system: its own system
answers there. Nothing was
written or changed there, and it runs on. Look at its console at the
provider: its firmware has to try the network before the disks. Then try
again; cleanup: done`. After a reset it says `not into the rescue system, or the
reset did not restart it`. meshi does not reset or shut down that system,
also after a cancel. A server that was off before is therefore on
afterwards, and the message says so. An
[`install`](#installing-an-operating-system) ends in the same way, with
nothing written and the hold gone; one that [keeps the
data](#keeping-the-data) shut that system down before the reset, and the
reset started it again
([troubleshooting](troubleshooting.md#a-server-that-started-its-own-system)).

The system that starts may be another one than ran before, with a host
key that meshi does not know, and refuse the account's key. A rescue
system was given that key, so this one is most likely the server's own.
meshi waits the 15 minutes for the rescue system then, looks at the server
for 5 minutes more while it cleans up, and leaves it as it runs: `...;
cleanup: done; it runs a system that meshi does not know, which may be the
provider's rescue system: look at it, and reset it if it is`. It does the
same with a server that refuses the connections, or takes them and shows
no host key: a system runs there, and its firewall or its SSH server may
keep meshi out.

<a id="a-server-that-answers-nothing"></a>
**A server that answers nothing at all** may hang on its way into the rescue
system, or run a system of its own whose firewall lets nobody in: from outside
both look the same. So it is where the rescue system had let meshi in before: a
power cut, or somebody at the ISP, may have restarted the server from its disks.
After 5 minutes the cleanup of an `acquire-rescue`, or its step `boot-back`,
brings it back to its disks. It resets the server only where that cuts nothing
off:

- the disks were empty at the last look, meshi began no install since, and no
  system answered since, or
- the reset [is allowed](#when-the-server-does-not-shut-down).

Else it presses the power button once more, and starts the server when the ISP
says that it is off. One that is still on 30 minutes later is left as it is, and
the message says so: `...; cleanup: done; the server is on and answers nothing, and
its own system may run there, so meshi does not reset it: look at it at its
provider, and reset it there if nothing runs`. Where the ISP did not take that
press, the message says that too. A server that was off before is
asked to shut down, too. Where it is still on 5 minutes later its power is cut
only in one of the two cases. An `install` resets such a server after the 5
minutes, or switches it off. (The 5 minutes take longer, up to the 30 minutes that
a cleanup has, while meshi works on many hosts at once and looks at each less
often.)

A rescue system that let meshi in and right after that refuses the
connections, or shows no host key, is no such case: meshi knows what runs
there while it looks on without a gap, and resets the server back to its
disks 5 minutes after the reset that started the rescue system, or
switches it off again at once. The server may have restarted into its own
system where meshi was stopped for a while, where the connection was lost
or the server answered nothing for a moment, or where an `install` had
started ump's rescue system. meshi leaves it then, as above, and asks one
that was off before to shut down.

**When a step fails**, when you [cancel](#cancelling-an-operation) the
operation or [archive](#archiving-a-host) the host with kubectl, meshi
cleans up before the operation ends: it disarms the rescue system where
it armed it, and where it restarted the server, it [brings it back to its
disks](#where-the-server-starts-its-own-system) or switches it off again. A
server that it had only asked to shut down it [watches, and starts
again](#when-the-server-does-not-shut-down) where that went off. The operation
then ends `Failed` with a message that says which step failed and why, and how
the cleanup went, such as `collect of acquire-rescue failed: ...; cleanup:
done`. A host that was `Available` stays `Available`, where its account does not
want its server in the rescue system. When the cleanup itself could
not finish, the message says what may be left, and [a host left in the
rescue system](troubleshooting.md#a-host-left-in-the-rescue-system) says
what to do. A server that waited in the rescue system before is [not
started from its disks](#when-a-server-that-waits-is-moved-again) by a cleanup.

While an `acquire-rescue` runs, the account's SSH key cannot be changed
through the API or the UI (`409`): the rescue system lets only the key in that
it was armed with. One that waits for its turn does not count: it takes the key
that the account has when it starts.

### One move after another

Every `acquire-rescue` restarts a server, whatever comes after it. So
those of an account do not all start at once. They start in the order in
which people asked for them. The moves that meshi asked for itself come after all of
these: first those [back after a restart](#when-a-server-that-waits-restarts), then those of
[new servers](#a-new-server-that-meshi-moves-there-by-itself). Only one of all these runs at
a time. And:

- **at most three of an account's servers are moved at a time.** One that is
  slow to shut down, or that meshi brings back after a failure, is one of them.
  One that [did not shut down](#when-the-server-does-not-shut-down) after the 15
  minutes is not: it runs on, and meshi only watches it;
- **on Hetzner Robot only as many start in an hour as the ISP's limit
  leaves room for.** Robot allows 200 requests an hour for an account, and
  shuts out all of meshi's requests for a while when it had more. A sync
  takes one request for each server and one for the list, one more where
  it [keeps the account's key at the ISP](accounts.md#the-key-at-the-isp),
  and meshi counts 20 for a move. It keeps 40 for the rest, and starts as many
  moves as fit ([how many](accounts.md#how-many-moves-an-hour)): none where the
  syncs leave so little that a server might not be started again after its
  shutdown. Hetzner Cloud's limit does not matter here.

Any other action starts at once. A move that waits is an operation that is
`Pending`, and says what it waits for:

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.lastOperation.message}{"\n"}'
2 moves of the account are before it: meshi moves at most 3 servers of an account at a time, now ax41-01, ax41-02 and ax41-07
$ kubectl get mhost robot-main-2345681 -o jsonpath='{.status.lastOperation.message}{"\n"}'
it is the next move of the account: 1 move an hour, as Robot allows 200 requests an hour and listing 40 servers takes 164 of them; the next starts at 14:05 UTC at the earliest
```

Where a move that began more than an hour ago has not ended, it counts, and the
message names its server.

The move asks for its turn again within a minute, and the message follows
then. The API counts anew for each answer (`rescue.before` of the host), and
the UI shows that number. Until the move starts nothing happens to the
server: its old system runs on, or it goes on waiting where it waits, and
meshi goes on looking at it there.

A move that waits can be [withdrawn](#cancelling-an-operation), which
leaves the server as it is; the UI does that [for many at
once](#many-servers-at-once), too. Other actions on that host are refused
meanwhile (`409`): withdraw the move first. A move that meshi asked for by
itself, [back](#when-a-server-that-waits-restarts) or of a [new
server](#a-new-server-that-meshi-moves-there-by-itself), is in nobody's way: a move, a power
action, an install or a hold takes its place. On a paused account no move
starts. What meshi counts it reads from the
hosts again when it restarts, so a restart of meshi does not start more.

### Accepting a host

Accepting takes a host as it is, without an acquisition or against what
one found. It needs a note that says why, of 1 to 256 bytes, which goes
into the host's history, its record (`status.acquisition.override`) and
the audit log with who accepted it. So write no secret there. The host
counts as acquired until an acquisition that someone asks for rules it
out: it is `Available`, unless it is in maintenance, held, claimed or
`Missing`, its details were not read yet, or its account wants [its server
in the rescue system](concepts.md#available-only-in-the-rescue-system).

In the UI, press **Accept…** in the host's Acquisition panel. With the
API:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "accept", "params": {"note": "hardware RAID, both drives are there"}}' \
    "$API/hosts/default/robot-main-2345681/actions" | jq .operation.state
"Pending"
```

It needs `hosts.operate` and `hosts.update` (`operator` has both). Only
a host that waits, failed or is ruled out can be accepted. Accept one
host at a time: there is no accept for a selection.

## A server that waits in the rescue system

An `acquire-rescue` with the parameter `then=wait` reads the server as
any other, and then does not start it from its disks: the server stays
in the ISP's rescue system until somebody does something with it. So a
server that is to get a new system, or whose old system must not start
again, waits with nothing of its own running, and meshi can look at it,
and install on it, at any time.

**Whatever runs on the server stops, and does not come back by itself.**
Its system is [shut down first](#the-old-system-shuts-down-first), as for every
`acquire-rescue`, and one that does not shut down runs on: the server does not
wait then. Where the server's account wants that, meshi moves two kinds of servers there by
itself: one that waited there and restarted it moves
[back](#when-a-server-that-waits-restarts), and a [new
one](#a-new-server-that-meshi-moves-there-by-itself) it moves there for the first time. No
other server gets there without a person who asks for it.

An account can say that its hosts are [`Available` only while their
servers wait there](accounts.md#servers-that-wait-in-the-rescue-system).
Without that, any server can be moved there all the same, and its host's
phase does not change with it.

It needs what every
[`acquire-rescue`](#acquiring-through-the-rescue-system) needs, and the
same permissions. In the [UI](ui.md#a-server-that-waits-in-the-rescue-system)
it is **Make ready for an install…** in the host's *Rescue system* panel,
or **⋮ → Acquire through rescue…** with **Leave it in the rescue system,
ready for an install**. With the API:

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "acquire-rescue", "params": {"then": "wait"}, "confirm": "robot-main-2345678"}' \
    "$API/hosts/default/robot-main-2345678/actions" | jq .operation.state
"Pending"
```

With kubectl, the [request](#with-kubectl-annotate) has `"action":
"acquire-rescue", "params": {"then": "wait"}`. The other value of `then`
is `back`, which starts the server from its disks at the end; so does a
request without `then`. With either, `"hard": "true"` [allows the
reset](#when-the-server-does-not-shut-down) of a server that does not shut down.

The last step, `stay`, closes the rescue system for passwords. The ISP's
rescue system takes a password for `root`, which the ISP makes and shows
in its console; that is fine for some minutes and not for days. meshi asks the
system first what it runs from, and goes on only where it says that it
runs from memory. Then it turns password logins off in the SSH server
there, replaces `root`'s password by one that nothing matches, and logs in
once more to see that only keys are taken. All of it is in that system's
memory and goes with it; nothing is written to a disk. A server that
would still take a password does not stay: the operation fails and says
so, and the server goes back to its disks.

### Saying it before the move

The dialog of the UI says what the last look found on the server's disks,
and asks what may happen to them later, at an install. So whoever moves a
server need not come back to [decide about its
disks](#what-happens-to-a-servers-disks):

| Answer | What is decided |
|---|---|
| **Ask me after the look in the rescue system** (chosen at first) | nothing. meshi looks at the disks in the rescue system, and somebody decides then, unless they are empty |
| **What the last look found may be erased** | everything that this look lists may go, and no more. It needs a look |
| **An old system may be erased. Ask me about anything else** | on a server that nobody looked at: the disks may be erased if they are blank, or have an old system and nothing else. On one whose last look found just that: what it lists. Where the look found more, nothing can be decided this way |
| **Whatever is on them may be erased** | on a server that nobody looked at only: nobody will have seen what is lost |

They are the ways that the page about [the server's
disks](#what-happens-to-a-servers-disks) has too, [with a
look](#when-a-decision-holds) or [without one](#deciding-without-a-look), and
the same rules hold. The last three need `hosts.install`; whoever may only move
servers sees them in grey, and why. **Others may use this server without asking
again** stands below them. Nothing is asked where the disks look empty or a
decision holds already: the dialog shows that one, and leaves it. A decision
that does not hold any more, as the disks changed since, is shown too, with who
made it and why it does not hold: an answer replaces it.

You type the host's object name once, and the UI asks for two things, one after
the other: it saves the decision, and then it asks for the move. **The decision
erases nothing by itself**, and holds only while a look finds what it covers.

- **The decision is refused**, as somebody looked at the disks meanwhile, for
  one: the server is not moved. The dialog says why and shows what is there
  now, and the name has to be typed again.
- **The decision is saved, and the move is refused**: the dialog says so. The
  decision holds, and what you ask for again is the move alone. Take the
  decision back in the panel *What happens to its disks* if you do not want it.
- **No good answer comes**, as the connection broke, for one: the dialog says
  which of the two that was. The decision may be saved, or the server may move,
  all the same: look at the host before you ask again.

Where everything on the disks may go with that decision, meshi [resets the
server](#when-the-server-does-not-shut-down) if it does not shut down, and the
box about that is not there. For **An old system may be erased** on a server
that nobody looked at the box stays: nobody knows yet what is there.

### Many servers at once

In the UI, select the hosts and press **Make ready for an install…** in the bar
above the table. One dialog asks for all of them:

- **It lists each server**, with what the last look found on it, what is
  decided about its disks with the answer that you chose, and how it comes to
  its restart. **Show what is on each** has the partitions and volumes: what
  goes and what stays, where something is decided. Of a
  server that nobody looked at it says only that. It also says which servers
  were there before meshi with nobody having looked at them, which are in
  maintenance, and why the last move of one failed. The answer is worked out for
  each server from its own look: where it does not fit, nothing is decided
  about that server, and somebody is asked after the look in the rescue system.
  In an account that wants its servers there, such hosts stay `Pending` until
  then, and the dialog says how many.
- **A server whose data is to be kept** is moved like the others. The dialog
  changes nothing about that decision, and never allows the reset for this server,
  whatever you allow for the others: after a reset [no install that keeps the
  data](#keep-on-waiting) could start in the rescue system. One that does not shut
  down runs on, and its move fails. The dialog says whether an install can start
  there after the move.
- **Below are the hosts that stay as they are**, each with the reason: claimed,
  held, without an IPv4 address, there already, or on its way there, for some. So
  does one with a decision to keep its data that does
  not hold any more, or that meshi cannot read: decide about these
  disks on the host's own page. And so does one whose data is to be kept and of
  which the ISP does not say whether it is on, as only a reset would move it. A host that is held [after an
  install](#held-hosts-and-release) is among them: move that one from its own
  page. A server that restarted, and whose [move back by
  meshi](#when-a-server-that-waits-restarts) waits for its turn, is not among them:
  your move takes its place. A [new
  server](#a-new-server-that-meshi-moves-there-by-itself) that meshi moves by itself is:
  `It is a new server, and meshi moves it there by itself`. Move it from its own page if you
  do not want to wait for that.
- **The box about the reset** is there once for all servers that run. A second
  one is for those of which the ISP does not say whether they are on: without
  it they are left out.
- **It says how long that takes**, as far as anybody can: how many moves the
  account allows in an hour, how many are before these, and about when the last
  one starts. Where a [sync interval](accounts.md#how-many-moves-an-hour) of an
  hour gives more moves, it says how many. The servers of an account that is too
  large for any move are among those that stay as they are.

You type the number of servers, not their names. When something changes while
the dialog is open, a new look at one of them for example, the number has to be
typed again.

meshi gets a request for each server, with that host's name as its
confirmation: the decision first, where there is one, and then the move. The
dialog stays open and says for each server what happened: asked for, refused
and why, without a good answer, or not asked for. A move whose answer was lost
is shown as asked for once the host has it. **Stop here** ends it after the requests under way.
So does closing the page, about which the browser asks first. What was asked for
goes on either way, and the other servers stay as they are. **Ask again** opens
the dialog once more for those that are left. Nothing is
asked twice by itself.

The moves then [wait for their turn](#one-move-after-another). **Withdraw**
there, or **Withdraw moves…** for selected hosts later, takes back those that
have not begun: these servers stay as they are, and what was decided about
their disks stays too. That goes for moves that meshi asked for by itself [after a
restart](#when-a-server-that-waits-restarts), or for [new
servers](#a-new-server-that-meshi-moves-there-by-itself), as well: it does not ask for them
again, and the dialog says how many they are. A move that has begun goes on;
**Cancel…** on the host's page [ends that one](#cancelling-an-operation).

### What the host says

`status.waiting` says whether the server is there:

```yaml
  waiting:
    state: Ready
    since: "2026-12-23T18:40:12Z"
    message: ready in the rescue system
    by: user:anna
    operationID: 6f1c0f3e9b2a4d1e
    address: 192.0.2.17
    hostKey: ssh-ed25519 AAAA...
    key: SHA256:...
    readyAt: "2026-12-23T19:10:12Z"
    ownKeys:
      - SHA256:...
    clean: true
    returns:
      - "2026-12-23T18:36:55Z"
```

| `state` | What holds |
|---|---|
| `Ready` | the server is in the rescue system that meshi left it in, and let meshi in at `readyAt` |
| `NoAnswer` | it was there, and nothing answers now: it may be off, or out of meshi's reach. Or nobody has asked it for a while: `meshi has not looked at it since its host was archived`, or `since the ISP's account did not list it` |
| `NotThere` | it left the rescue system, or is not ready there; `message` says which and how, and `by` who asked for that, where somebody did |

Beside `NotThere`, `runs` says whether the server may run a rescue system
all the same:

| `runs` | What holds |
|---|---|
| `Rescue` | a rescue system runs there, as far as meshi knows: the one that it waited in, which does not let meshi in any more, or the one that [a failed operation](#when-a-server-that-waits-is-moved-again) left it in. It is not ready there, whoever has a key for that system still gets in, and it goes with the next restart |
| `Unknown` | nobody knows which system runs, and nobody asked for the server's own one. Nothing answered after a failed operation, or what runs there lets nobody in or takes no SSH connection; or somebody asked to switch the server off, and nobody saw it go off. No cleanup starts it from its disks, as with a server that is in the rescue system; but its own system may run, so an `acquire-rescue` [has it shut down first](#the-old-system-shuts-down-first) |
| `Leaving` | nobody has seen which system runs, but the server is in use: somebody asked that it start from its disks, or an operation failed on [a server that did not wait any more](#when-a-server-that-waits-is-moved-again). meshi does not treat it as one that is in the rescue system, unless an `inspect` finds it there |
| absent | none of these: another system runs, or the server is off, as `message` says |

A rescue system that nobody made ready has no `readyAt`.

`clean` says how the server's own system ended:

| `clean` | What holds |
|---|---|
| `true` | it shut down: the ISP said that the server was off after meshi had asked it to |
| `false` | it was cut off while it ran: meshi reset the server, or cut its power |
| absent | nobody knows, or it may have run since |

meshi says `true` or `false` only where it knows the whole way since. So `clean`
is absent for a server that was off before you asked, also after a `power-off` by
meshi: somebody may have started it at the ISP in between. So it is too where the
server was left in the rescue system once, and meshi cannot tell whether it still
runs that one or its own; and where the system that was shut down showed another
host key than the one meshi had logged in to, and did not let meshi in to ask what
it is: somebody may have started a rescue system there. It goes as soon as the
server leaves the rescue system or is off, or somebody asks for that. `true` says
that the ISP called the server off after meshi had asked its system to shut down.
meshi cannot tell that from a power cut at the ISP in those minutes.

`ownKeys` are the fingerprints of the host keys that this system showed right
before it was asked to shut down, read without a login: by them meshi knows it
again. `ownLogins` stands for the logins that its log had then, of [a new server that meshi
moved by itself](#a-new-server-that-meshi-moves-there-by-itself). When [a server that waits is
moved again](#when-a-server-that-waits-is-moved-again), or one that went off there,
`ownKeys` stay as the first move wrote them. `clean` stays only where the server
still shows the host key of the rescue system that it waited in: each start of one
makes another key, so nothing else ran in between. So it is where [an install that
started there](#an-install-on-a-server-that-waits) ends before it writes. Once an
install has written, `clean` goes, and `ownKeys` go with the new system.
`wentOff: true` says that the server went off in the rescue system, and that nobody
was seen to start it since. `returns` says when meshi began to move the server
[back by itself](#when-a-server-that-waits-restarts), the last three times;
somebody's own move there empties it.

A host whose server was never left there has no `waiting`. The host's
[phase](concepts.md#phases) does not depend on it: an `Available`
host stays `Available`, and one that is held stays held. It is otherwise
where the account has its hosts [`Available` only in the rescue
system](concepts.md#available-only-in-the-rescue-system): those have the
condition `InRescue`, and are `Pending` unless it is `True`.

The API's answers have the same as `rescue`, with `clean` (`null` where it is
absent), and without the keys and `wentOff`. Its `state`
has one value more: `Moving`, while the server is on its way there, or
somebody asked for that and the move waits for its turn; `before` says how
many moves of the account start first. So it is while meshi moves it there by itself. A server that waits there ready is
`Ready` until its next move starts. `returns` is there too. `GET /hosts?rescue=Ready` lists the
hosts in one of the four states, and `kubectl get mhost -o wide` shows the
`state` of `status.waiting` in the column `RESCUE`. The metric
`meshi_hosts_rescue` counts them ([metrics](reference.md#metrics)).

meshi looks at each such server every 10 minutes, and at all of them as it
starts: it logs in with the account's key, and only to the host key of
that rescue system. It asks the ISP nothing, and runs nothing on the
server. What it finds:

| It finds | The host says |
|---|---|
| the rescue system lets it in | `Ready`; `readyAt` is written at most every half an hour |
| nothing, three times within 5 minutes | `NoAnswer`; `Ready` again once it answers |
| the server's own system, by a host key that a login recorded or by one of `ownKeys`, on port 22 or on the port of the login that meshi uses there | `NotThere`, `it restarted: its own system runs again`. Then meshi [moves it back](#when-a-server-that-waits-restarts), or says why not |
| a system with a host key that meshi does not know | `NotThere`, `it runs a system that meshi did not see before` |
| the rescue system, which refuses the account's key | `NotThere`, with `runs` `Rescue` |
| the account has another key by now, or none | `NotThere`, with `runs` `Rescue`, and why. The rescue system there lets the old key in until the server restarts ([changing the key](accounts.md#another-key-while-servers-wait)). `Ready` again once the account has that key again |

A failure on meshi's own side, such as no network or no free port, says
nothing about the server and changes nothing. meshi does not look at the
server of a host that is archived or `Missing`, of a paused account, or of
a host with an operation under way. A host that was `Ready` says `NoAnswer`
as soon as it is archived or `Missing`, and does so after it was restored, or
is listed again, until meshi has looked, a minute or two later: the server
may have started its own system meanwhile.

After `NotThere` it logs in no more by itself: an
[`inspect`](#getting-facts-over-ssh) checks again, and says `Ready` where
the server is there after all. The account's key is the exception. Where the
host says that nothing else is missing (`the account has another key now`,
or `meshi cannot log in to that rescue system any more`), meshi goes on
looking every 10 minutes. It logs in once the account has the key again that
this rescue system lets in, only to that rescue system's host key, and the
host says `Ready`. If that login is refused, the host says so, and meshi
looks no more. And as long as the server may run a rescue
system that [lets an older key of the account
in](accounts.md#another-key-while-servers-wait), meshi goes on asking it
every 10 minutes which host key it shows, without a login. Once another
system answers there, the host says so, and `runs` goes. After a restart that
somebody asked for that takes 5 minutes, and it is enough that nothing
answers. After an operation that failed, a system that meshi does not know,
or one that shows no host key, says nothing: check it, `reset` it, or move it
again. A rescue system that nobody made ready stays
`NotThere`, with `runs` `Rescue`, also when it lets meshi in: it may take
passwords. An `inspect` also ends what was open, where it can:

- As long as there is a `runs`, meshi logs in to a system that it does not
  know, with the account's key, and asks what that runs from. From memory:
  `runs` is `Rescue` then. From a disk: `runs` goes. With `Unknown`, a
  system that lets nobody in changes nothing: `it runs a system that meshi
  does not know and that does not let meshi in: look at it, and check
  again`. A `reset` ends that, and so does a host key of the server's own
  system that meshi knows, such as that of [a login of its
  own](#a-server-with-a-login-of-its-own).
- With `Leaving` after a power action, check 5 minutes after the request, as
  the server may still be on its way. An earlier check that finds the rescue
  system, or a system that lets nobody in, says so and ends nothing: `anna
  asked to reboot it, and the rescue system still answers there: check again
  in 5 minutes`. After 5 minutes the host says `Ready` where the rescue
  system still answers. Where nothing does, `runs` goes: `anna asked to
  reboot it, and nothing answers in the rescue system any more`. It goes as
  well where a system that lets nobody in answers: that counts as the one
  that was asked for. After a `power-on` the rescue system counts at once: a
  server that was off does not run it any more.
- With `Leaving` after an `acquire-rescue` or an install, a system that lets
  nobody in changes nothing, and neither does silence: as with `Unknown`, it
  may be the rescue system.
- Where nothing answers on a server that may still be there, meshi asks the
  ISP once whether it is on. A server that is off left the rescue system:
  `NotThere`, `it was off: the rescue system went with its power`, without a
  `runs`. The check fails then, as there is nothing to log in to.

Each change adds an entry `InRescue` or `LeftRescue` to the host's
[history](#history), the same one not twice within a day, and an
[event](#events).

### What you can do with it

- **Look at it.** `inspect` and `acquire` read the server in the rescue
  system while it runs there, as `root` with the account's key. [A login of
  the server's own](#a-server-with-a-login-of-its-own), its password and
  the host key recorded of the server's own system are for that system:
  they are neither used nor changed. So it is in a rescue system that an
  operation left the server in: its host key is not recorded as the
  server's own. Where the server is not there any more, both read the
  system that runs, as ever, and the host says so. Where nothing answers
  on a server that may be there, and meshi has recorded no host key of its
  own system, they fail with `nothing answered there: check again`: what
  answers a moment later may be the rescue system. As long as the server may
  run that, meshi does not send the account's password to a host key that it
  sees for the first time; this protection ends with the first check 5
  minutes or more after a restart that somebody asked for, even if the ISP
  refused the restart or the rescue system ignored it, and then the account's
  [`passwordToNewHostKey`](security.md#ssh-inspection) decides.
- **Start it from its disks**: an `acquire-rescue` with `then=back`. It
  resets the server into a fresh rescue system, reads it there, and starts
  it from its disks. Where the rescue system answers, nothing is asked to shut
  down, as nothing of the server's own runs. A `reset` starts it from its disks
  at once.
- **Restart it, or switch it off.** `reboot`, `reset`, `power-off` and
  `power-off-hard` take it out of the rescue system, and what starts then
  is what is on its disks. The host says `NotThere`, and who asked for it,
  before the request goes to the ISP. After a `reboot` or a `reset` `runs`
  is `Leaving` until somebody checks again: a rescue system may pay no heed
  to a `reboot` (that of Hetzner Cloud follows it), the ISP may refuse the
  request, and its answer may be lost. After a switch-off `runs` is `Unknown` unless the ISP says that the
  power is off. A `power-on` does nothing to a server that is on, and the
  host goes on saying the same: to one that is `Ready` or `Rescue`, unless
  the ISP said that it is off, and to one that an operation left `Unknown`,
  where the ISP says that it is on. One that the ISP said was off starts
  from its disks, whatever `state` it had. So does one that went off in the
  rescue system (`wentOff`): its host says who asked for the start. One that is
  `NoAnswer`, or that somebody asked to switch off, may be off, and starts from
  its disks then: `runs` is `Leaving`.
- **Install on it.** An [install](#installing-an-operating-system) that
  erases [starts from there](#an-install-on-a-server-that-waits): it looks at
  the disks in the rescue system that the server waits in, and loads ump's
  rescue system from it. The server is not restarted before that. So does
  one that [keeps the data](#keep-on-waiting), where the old system shut down
  before the move. Where it did not, or nobody knows, that one is refused, and
  so it is on a server that is `NotThere` with `runs` `Rescue`. With `runs`
  `Unknown` or `Leaving` it asks the server itself: it ends before anything
  restarts where the rescue system still answers there, or another system that runs
  from memory, or one that lets nobody in.
- **Archive it, or remove its account.** The server stays where it is,
  and nobody looks at it any more. It still lets the key in that it was
  given, until it restarts. Start it from its disks, or switch it off,
  first.

The system that starts from the disks after a power action may be in
somebody's use, so meshi does not log in there by itself: it treats the
server as one that [was there
before](concepts.md#servers-that-were-there-before).

### An install on a server that waits

This is about an install that erases. For one that keeps the data [there are
conditions, and it never restarts a server that does not answer](#keep-on-waiting).

An install that erases goes on in the rescue system where the server waits
(`Ready`, or `NoAnswer` and it answers again). meshi arms nothing and
restarts nothing, and asks the ISP nothing before the installer is done. (Only
where the install ends after the jump and nothing answers, it asks whether the
server is on.)

1. `check` logs in to the rescue system, with the account's key and only
   to the host key that meshi recorded as it left the server there.
2. `look` compares the disks there with the decision. A difference ends the
   install.
3. `load-image` loads ump's rescue system from there and jumps into it. That
   is the first thing that takes the server out: right before it the host
   says `NotThere`, `an install runs, asked for by anna`.
4. From there on it is as on any other server: `check-disks` compares the
   disks once more right before the first write, the installer writes, and
   the server restarts into the new system. That is the only restart.

The rescue system is the one that was made ready, with password logins
turned off. Nothing turns them on again.

`check` also finds out when the server is not there any more:

| It finds | The install |
|---|---|
| nothing that answers there, for 2 minutes | arms the rescue system and resets the server into it, as on any other server |
| the server's own system | does the same, at once |
| the rescue system, which refuses the account's key, or for which the account has another key by now | does the same, at once |
| a system with a host key that meshi does not know | ends. Somebody may use that system. `Nothing was written and robot-main-2345678 was not restarted. It is not in the rescue system any more: it runs a system that meshi did not see before. Look at it, then install again`. The host says `NotThere`. When you ask again, the install goes as on any other server |
| a system that takes no SSH connection, for 2 minutes: it refuses them, or shows no host key | ends too, as nobody knows which system that is. `Nothing was written and robot-main-2345678 was not restarted. The rescue system does not answer: a system runs there that takes no SSH connection, and nobody knows which. Look at it, then install again`. The host says `NotThere`, with `runs` `Unknown`. When you ask again, the install restarts the server into a fresh rescue system at once |
| nothing, as meshi itself has no network for 2 minutes, or cannot read the account's key | ends, and the server waits on |

A server that did not answer may come up again before the reset. So meshi
looks once more in `look`, and again right before it asks the ISP to arm the
rescue system. If a system runs there by then that nobody knows, the install
ends as in the table. If the server answers in its rescue system again, the
install goes on there.

Where the server is reset after all, the progress says why, up to the
restart: `nothing has answered for 2 minutes in the rescue system that the
server waited in: meshi restarts it into a fresh one; ...`. You asked for the
install, and the decision covers what is on the disks. A server in a rescue
system that nobody made ready is reset too, as password logins may be on
there, and so is one that somebody asked to restart less than 5 minutes ago.
When the rescue system lets meshi in for `check` and not in a step after it,
`check` looks again; after three times the install ends, and the server
waits on.

An install that went on from there and ends before the new system is
written never starts the server from its disks: nothing of its own ran since
it was moved there, and nobody asked for its old system. The host's hold is
as it was before. One that reset the server ends [as described
below](#when-a-server-that-waits-is-moved-again).

| It ends | The server | The host says |
|---|---|---|
| before the jump: the disks differ, ump's rescue system cannot be loaded, somebody cancels it | still waits | `Ready`, as before |
| in ump's rescue system, before the first write | stays there | `NotThere`, with `runs` `Rescue`: `an install that anna asked for failed, and left it in ump's rescue system: make it ready again, or start it from its disks` |
| after the jump, in a rescue system that meshi did not see start: ump's, as a rule, before it answered | stays there | `NotThere`, with `runs` `Rescue`: `..., and left it in a rescue system: make it ready again, or start it from its disks` |
| after the jump, and nothing answers | is left as it is | `NotThere`, with `runs` `Unknown`: `..., and nothing answers there: look at it at its provider, and check again` |
| the same, and the ISP says that the server is off | stays off | `NotThere`: `..., and it is off: switch it on, or have it wait there again` |
| after the installer began to write | stays in ump's rescue system, and the host is held, [as after any such install](#how-it-ends) | `NotThere`: `..., and its disks may be half-written` |

meshi never resets a server after the jump because nothing answers: it may
be on its way into ump's rescue system, or in it. In the second to the fifth
case ask for an `acquire-rescue`, with `then=wait` to have the server
wait again, or `then=back` to start it from its disks, or for the install
again. In a rescue system there is nothing to shut down, and either of them
resets the server into a fresh one. Where nothing answered, the server's own
system may run by now: an `acquire-rescue` [has it shut down
first](#the-old-system-shuts-down-first), an install resets the server at once.

In an account that [wants its servers in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system), the host's
condition `InRescue` says the same: `Ready` until the jump, `NotThere` from
then on. After an install that went through, the host is held until somebody
releases it. Then it is `Pending`, as the server runs its new system. It is
`Available` again once somebody has made it ready again and its disks are free
or decided about: a [release](#releasing-and-the-disks) frees them only with
`disks` `free`, and otherwise somebody decides afterwards. The install takes no
turn in the [queue of the moves](#one-move-after-another), and the moves do
not wait for it.

Robot is not asked what stands in the server's way, so an install that
starts there gives [no hint about its firewall](#installing-an-operating-system).

### When a server that waits is moved again

An `acquire-rescue` on a server that waits resets it into a fresh rescue
system, also with `then=wait`. Where the server is off by now it is switched on,
and where its own system runs again, or may, that is [asked to shut
down](#the-old-system-shuts-down-first) first. The host says `NotThere` from
right before the first request that may take it out, until the new rescue system
is ready. When the operation fails, or somebody cancels it, **its cleanup never
starts the server from its disks**, whichever `then` it had: the old system
stopped when the server was moved there first, and nobody asked for it since. So
it is with an `install` that resets the server [as it did not find it there
ready](#an-install-on-a-server-that-waits), and ends before it writes.

| It ends | The server | The host says |
|---|---|---|
| before the reset | still waits | `Ready`, as before |
| after a reset that did nothing | still waits | `Ready`, as before |
| in the fresh rescue system | stays in it | `NotThere`, with `runs` `Rescue`: `a restart into the rescue system that anna asked for failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks` |
| with the server's own system running | runs on | `NotThere`: `..., and its own system runs again` |
| with a system that meshi does not know, which lets nobody in | is left as it is | `NotThere`, with `runs` `Unknown`: `..., and it runs a system that meshi does not know: look at it, and check again` |
| with nothing that answers, and the ISP says that it is on, or does not say | is left as it is | `NotThere`, with `runs` `Unknown`: `..., and nothing answers there: look at it at its provider, and check again` |
| with the server off, as the ISP says | stays off | `NotThere`: `..., and it is off: switch it on, or have it wait there again` |

A host does not go on saying `it is off` of a server that somebody started since.
Once the ISP says that the server is on, it says `it was switched on since: it
starts from its disks`, and a check that finds another system says which.

Hetzner Cloud does not say which host key its rescue system has. Where the operation
ends there before the fresh one let meshi in, the third message has `left it in a
rescue system`: nobody knows then whether it is that one.

In the third case nothing closed the rescue system for passwords yet. Ask
for the `acquire-rescue` again, with the `then` that you want. The host
has the fresh system's host key and the key that it lets in, so that the
next look knows it. When the next operation fails too, or somebody cancels
it, that one does not start the server from its disks either. So it is
with `Unknown`, as nobody knows then which system runs. Where the next
reset does nothing, it stays `Unknown`: the same system answers as before,
and that does not say which one it is. It is not so with `Leaving`: whoever
restarted the server asked for its own system. An `acquire-rescue` with
`then=back` whose last reset went out, and after which nobody saw a system,
is `Leaving` too. So is one that went through and left the server in a system
that nobody knows: the host says `anna asked to start it from its disks, and it
runs a system that meshi does not know: look at it, and check again`. A power
action, any other `acquire-rescue` that goes through, an
install that does, and an `inspect` that finds another system there end it, and
the host says so.

A server that does not wait any more goes back to its disks after a failure,
or is switched off again, as after every `acquire-rescue`. It may stay in a
system that nobody knows all the same: on Hetzner Cloud in a rescue system
that refuses the login, as Hetzner does not say which host key that has, or
where the ISP does not take the restart. The host says so, and which
operation it was, whatever it said before, also where nobody had left the
server there: the rescue system lets the account's key in. For a server that
was off `runs` is `Unknown`: nobody asked for its own system, and no later
failure starts that. For one that was in use it is `Leaving`, and the next
failure starts it from its disks.

### When a server that waits restarts

A power cut, the ISP's staff or a reset in the ISP's console restarts a server
that waits, and its old system starts from its disks. meshi finds that out when it
looks next, within about 10 minutes. Until then the host still says `Ready`.

In an account that wants [its servers in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system) (`required: true`)
**meshi moves the server back by itself.** Nobody asks for this restart, as for that of a
[new server](#a-new-server-that-meshi-moves-there-by-itself), and there is no other of that
kind. It happens only in such an account, and only while all of
this holds:

| What has to hold | Else |
|---|---|
| the system that runs is the one that was shut down for the rescue system: it shows one of the host keys that meshi saw then (`ownKeys`) | the server runs on, whatever it is |
| nobody has the server: its host is not held, claimed, archived, `Missing` or in maintenance, and the account is not paused | the same |
| nobody has decided to [keep the data](#keeping-the-data) on its disks | the same: the system that somebody wants the data from runs again, and somebody may be at work there. An install that keeps it starts from that system as it is |
| this meshi saw the server wait in the rescue system, less than 2 hours ago, and nobody has asked for anything on it since: no move, power action or install. Nor did meshi find it off, running another system, or not ready there meanwhile | the same, as somebody may use the server again. So it is after a restart of meshi until its first look, which comes as it starts |
| no other account in the namespace has the same server: an ISP's account can be there twice | the same, as it may be in use there |
| the account's servers can wait there: it has its key, and the server an IPv4 address | the same |
| meshi has moved this server back fewer than 3 times in 24 hours | the server goes on restarting: look at it |

meshi asks this when it finds the restart, once more when the move has its turn, and
until it has asked the server to shut down. Where something does not hold, the
host is `Pending` and says why, as it was at that moment: `it restarted: its own system
runs again; meshi does not move it back: its host was in maintenance`. meshi does not
think about it again, also when that is over, and an `inspect` leaves the reason there.
**Make ready for an install…** moves the server, also one whose data is to be kept. On
that one you can install without a move as well.

The move is an [`acquire-rescue` with
`then=wait`](#acquiring-through-the-rescue-system) like any other, asked for by
`meshi` with the `reason` `restarted`:

- **It waits for its turn** after [every move that a person asked
  for](#one-move-after-another), and one such move of an account runs at a time. On
  Hetzner Robot it counts for the moves of the hour like the others. Where 40
  servers of an account restart at once, meshi moves back those whose turn comes
  within the 2 hours, and leaves the others to you.
- **It asks the old system to shut down**, as [every
  move](#the-old-system-shuts-down-first) does, after it has seen its host key once
  more. It resets the server only where a decision says that everything on its disks
  may go. One that answers nothing as the move is about to start is not touched: meshi
  looks at it once a minute, for as long as the 2 hours last, and other moves go on
  meanwhile. It starts no server that was off before.
- **A system that does not shut down runs on**, and so does one whose power the ISP
  does not tell. The operation ends as `Failed`, and meshi does not try again: the
  host is `Pending` until somebody decides.
- **When it fails, or somebody cancels it**, a server that meshi had shut down is
  started from its disks again. meshi leaves none off. One that is on by then and
  answers nothing is left as it is, also where its disks may be erased: somebody may have
  started it since. The operation's message says so, and you look at the server at the
  ISP.
- **A decision about the disks** holds on, as with your own moves, while the disks are
  what it was made for.

It takes a few minutes. The host is `Pending` meanwhile, and `Available` once the
server waits there again.

```console
$ kubectl get mhost robot-main-2345678 -o jsonpath='{.status.lastOperation}' | jq '{action, requestedBy, reason, state, message}'
{
  "action": "acquire-rescue",
  "requestedBy": "meshi",
  "reason": "restarted",
  "state": "Pending",
  "message": "2 moves of the account are before it: meshi moves one server of an account at a time by itself, now ax41-07"
}
```

**You want its old system to run?** Before the move starts, any of these takes its
place, and you need not cancel it first: [leave the server
alone](#held-hosts-and-release) (`hold`), install on it, a power action, or a move of
your own. After a hold, an install or a power action meshi does not move the server back
by itself: it has to wait there again first. A maintenance flag, a claim, a paused
account and a decision to [keep the data](#keeping-the-data) keep meshi from it as well.
[Cancel](#cancelling-an-operation) works before and while it runs, and the server
runs its old system then. To have no server of the account moved back, [turn the
setting off](accounts.md#servers-that-wait-in-the-rescue-system). To start a server
from its disks and keep it there, use meshi (**Start from its disks…**, `reset`), and
leave it alone. meshi cannot tell a reset in the ISP's console from a power cut: it
takes the server for one that restarted.

The host's [history](#history), its [events](#events) and the [audit
log](security.md#the-audit-log) have each of these moves, with `meshi` as who asked.

### A new server that meshi moves there by itself

An account can have meshi [take its new servers by
itself](accounts.md#new-servers-by-themselves) (`rescue.newServers`). A server that you
order with the account's key is ready for an install then, without anybody having touched
it:

1. The sync that lists the server first creates its host. The host says `a new server: meshi
   moves it there by itself`, and its history `a new server: meshi moves it to the rescue
   system by itself, once its system proves that it is new`.
2. meshi [acquires](#acquisition) it in the system that the ISP installed, as soon as the
   server is on and lets the key in. In the same login it asks the system how old it is and
   who has logged in to it, and looks at the disks.
3. Where all of it is as in the table below, meshi decides that the system on the disks may
   be erased: `DisksFree` says `Policy`. The history and the audit log have that.
4. It asks for the move, an `acquire-rescue` with `then=wait` and the `reason` `new server`.
   Once the move has its turn, meshi logs in and looks at everything again, and once more
   right before it asks the system to shut down. Then the server starts into the rescue
   system.
5. The host is `Available`. The look in the rescue system has to find what the decision
   covers. An [install](#an-install-on-a-server-that-waits) erases it.

Nobody asked for this restart, so all of this has to hold. Otherwise the server runs on, and
is a person's to look at:

| What has to hold | Else the host says `a new server that meshi left to a person: ...` |
|---|---|
| the server came to the account while meshi was watching ([which one that is](accounts.md#new-servers-by-themselves)) | for example `it came before meshi had seen the same list of the account's servers for 10 minutes`, or `meshi started anew, or the account was changed, since it came` |
| no other account of this meshi has the same server, and no second host of its own account stands for it | `another account of this meshi has the same server` |
| the account's key alone lets meshi in, as root. The server has no [login of its own](#a-server-with-a-login-of-its-own) | `it does not take the account's key`, `it did not let meshi in with the account's key alone` |
| its system was made after the last listing that did not have the server: its SSH host keys, its `machine-id` and its last start are younger, by its own clock, and that is right to within 10 minutes. The host key that it shows is one of its system's | `its system was there before meshi listed the account without the server`, `its clock is more than 10 minutes off` |
| ump did not install its system | `ump installed its system` |
| nobody has logged in to it but meshi. The system's own log (its journal) says so: it goes back to before the host keys were made, or to the system's [very first start](#a-system-that-an-installer-made), and has no login over SSH but meshi's own, and none at the console | `its log has a login that meshi does not know as one of its own`, `somebody has logged in to it`, `its log does not say who has logged in to it since it was made` |
| nothing else shows that anybody used it: no shell history, no cloud-init user data, and no TCP port open to others but the one that meshi logs in at, 22 for SSH, 111 (rpcbind) and 5355 (systemd-resolved). A second port of the SSH service itself counts as well: a fresh system has none | `somebody has worked on it`, `it was ordered with a script of its own (cloud-init user data)`, `a service answers on its TCP port 443` |
| its disks hold an old system and nothing else ([the words](#what-is-on-the-disks)) | `there is more on its disks than a fresh system`, `meshi cannot tell what is on its disks` |
| its hardware is what the ISP names, and no disk fails | `its hardware is not what the ISP names, or a disk fails` |
| nobody has asked for anything on it that uses it, held, claimed or archived it, put it in maintenance, or decided about its disks, and the account is not paused | who did what, such as `anna had left it alone`, `anna asked for reboot` |

One of these that does not hold is enough, and it is for good: the server
[was there before](concepts.md#servers-that-were-there-before) from then on, and meshi
neither logs in to it nor restarts it by itself. The host's page, its history and an event
say why. Look at it, then take it with **Make ready for an install…**, or leave it alone. The
server that nobody has touched and that meshi leaves to you costs a click; the other way
round somebody's server would go down.

- **A server that does not let meshi in yet**, as it still starts, is tried again as every
  acquisition is, after an hour. **Acquire** does it at once, and the server stays a new one.
  After a day it is left to you.
- **It waits for its turn** behind the moves of people and those [back after a
  restart](#when-a-server-that-waits-restarts), one server of an account at a time. While
  it waits nothing happens to the server.
- <a id="a-system-that-an-installer-made"></a>**An installer that runs in the ISP's rescue
  system**, as that of Hetzner Robot does (`installimage`), makes the host keys of a system
  there, before the system starts for the first time. Its log begins later than its keys,
  then. meshi takes such a system all the same where its log, on its disks, begins with its
  very first start, at most an hour after the keys: before that nobody can have logged in to
  it. A system that keeps its log in memory cannot show that its last start was its first, and
  is left to you. **Whoever runs the installer by hand** leaves the same system behind as the
  ISP does. As long as nobody has logged in to that one, it counts as a new server: take the
  server out of meshi's hands first, as below, or order it without this key.
- **meshi counts only its own logins as meshi's.** A script or another program that logs in
  to a new server makes it yours, also with the account's key and without a terminal. So
  does a login of meshi's own that broke off before it had proved anything, and one of
  another meshi.
- **A web console such as Cockpit makes it yours, too** (TCP port 9090): one can log in
  there, and meshi asks the log for logins over SSH and at the console only.
- **meshi never resets such a server.** One that does not shut down runs on, and so does one
  whose power the ISP does not tell, or that is off. The decision says what may be erased,
  and not that a system may be cut off that does not end when it is asked to.
- **When the move fails, or somebody cancels it**, a server that meshi had shut down is
  started from its disks again, and is left to you. After a failure the account's next new
  server waits an hour.
- **When meshi restarts**, a server that has not been asked to shut down yet is left to
  you: what meshi saw of it is gone. A move that was past that goes on.

**You want to use the server yourself?** Any of these takes it out of meshi's hands, before
the move and while it waits for its turn, and for good: [leave the server
alone](#held-hosts-and-release), a maintenance flag, a power action, an install, a move of
your own, a decision about its disks, a [reverse DNS](#reverse-dns) entry, a login of its own,
**Accept** or **Archive**. The UI says so before you do it. [Cancel](#cancelling-an-operation)
does it while the move waits and while it runs. Until the server restarts into the rescue
system, a maintenance flag, pausing the account and turning the setting off stop a move that
runs, too. What you do on the server itself meshi sees when it logs in, the last time at most
10 seconds before it asks the ISP to have the system shut down, however long the move waited
for the ISP. What you do
after that, and what the table above does not name, it does not see: so do not put anything on
a server that was ordered with this key before you have told meshi.

**A server that waits in the ISP's rescue system already**, as it was ordered without an
operating system, meshi restarts at no time. Where its disks look empty, meshi turns password
logins off there, as it does in the step [`stay`](#a-server-that-waits-in-the-rescue-system),
notes its host key, and the host is `Available`. With anything on the disks, or with somebody
logged in there since it started, it is left to a person: `its log does not say who has logged
in to it since it started` where that system cannot tell. Two things
that count on the disks are fine there, as Hetzner Cloud's rescue system has them for every
server: a second port of the SSH service (222), as the log has who came in at either, and a
shell history that is older than the system's start, as it comes with examples. The host says
nothing of a clean shutdown then (`rescue.clean`): meshi has shut nothing down, and there is
nothing to keep.

**A server that waits there stays a new one** until somebody installs on it, holds or archives
it, decides about its disks, or takes it out of there. A move of your own into a fresh rescue
system changes nothing, where the server is on and its old system has not run since. So the rule's decision holds,
whoever installs on it while it waits. It does not hold for an install on a server that is not there
yet, or not any more: decide about its disks then. An install that began while the host still
said that the server waits, and that finds its old system running, ends and restarts nothing.

**You want to keep something that is on it?** [Decide that](#keeping-the-data): nothing moves
the server by itself from then on, also when it restarts. Where the old system shut down
before the move, as it does for every move of meshi's own, [an install that keeps the
data](#keep-on-waiting) starts there.

**When it restarts**, its old system runs again, and somebody may use that. So meshi [moves it
back](#when-a-server-that-waits-restarts) only where the system proves once more, as in the
table above, that nobody has. Only its age does not count any more. Otherwise the server runs
on and is yours: its host says why, and the rule's decision is gone. A system that keeps its
log in memory proves nothing after a restart, as the cloud images of AlmaLinux 8 and 9 do.
Nor does any after you moved the server yourself while it waited: meshi does not know the
logins of its old system any more. And where the old system has run again and you, not meshi,
move the server back, nobody asks that log: the server is yours then, and you decide about its
disks once it waits: `its old system may have run again before anna moved it`.

These are the servers that meshi left to a person, and why:

```console
$ kubectl get mhost -A -o json | jq -r '.items[]
    | select(.status.acquisition.arrivalMessage != null)
    | "\(.metadata.name): \(.status.acquisition.arrivalMessage)"'
cloud-main-43000007: there is more on its disks than a fresh system
```

### What to know

- The rescue system runs from memory. It ends with the next restart,
  whoever restarts the server, and with a power cut. The server then
  starts from its disks, and meshi says so within about 10 minutes, also
  in the host's phase where that follows. Where the account wants its servers
  there, meshi [moves it back](#when-a-server-that-waits-restarts). Elsewhere
  it does not: ask for `acquire-rescue` with `then=wait` again.
- As long as the server waits, whoever has the account's private key can
  log in to it as `root` ([security](security.md#servers-that-wait-in-the-rescue-system)).
- The host key that such a server shows is the rescue system's. Give the
  server [a login of its own](#a-server-with-a-login-of-its-own) before you
  move it there, or once it runs its own system again: what you confirm
  meanwhile is not the key of that system.
- meshi's CRDs have to know `status.waiting`. On a cluster with older ones
  a `then=wait` fails at its last step, and the server goes back
  ([installation](install.md#upgrade)).

## Missing hosts

A host is `Missing` when the last successful listing of its account did
not have the server: condition `Listed` is `False` with reason
`NotListed`. meshi keeps the host with everything it knew (addresses,
power, hardware, labels) as it was last seen; `status.lastSeen` says
when a listing last had the server, and the `Listed` condition's
`lastTransitionTime` when it went missing. The sync worker records a
`NotListed` warning event on the host and a `HostsMissing` event on
the account. A `Missing` host is not counted in the inventory's
capacity or monthly cost, and is never claimed. It keeps [a login of the
server's own](#a-server-with-a-login-of-its-own), but none can be set for
it: its address may be another server's by now.

Only a successful listing makes a host `Missing`. When an account
cannot sync (wrong credentials, a rate limit, the ISP's API down), its
hosts stay as they were, and the account shows `Synced=False` instead.

A claimed host stays claimed while it is `Missing`. One that is [to be given
back](#giving-a-claimed-host-back) waits until the server is listed again, and
is then erased, or until a person gives up.

What to do:

1. Check the account: `kubectl get macct robot-main`. The host went
   missing at a sync that went through; look at what changed at the ISP
   since `status.lastSeen`.
2. Look for the server at the ISP. It may have been cancelled and
   removed, deleted (Cloud), or moved to another Robot account or Cloud
   project. A Robot server you cancelled stays in Robot's listing, with
   the provider status `cancelled`, until the cancellation takes
   effect; only then does its host become `Missing`.
3. If the server moved to another account that meshi also syncs, that
   account has its own host for it, under its own name; the old host
   stays `Missing`.
4. If the server is gone for good, [archive the host](#archiving-a-host):
   it keeps its record and leaves the counts. Remove it only if you
   want no record ([removing a host](#removing-a-host)).
5. If the server was missing from a listing only for a while, there is
   nothing to do: the next sync that lists it makes the host `Listed`
   again, and its phase returns to what it was.

[Troubleshooting](troubleshooting.md#hosts) has more on hosts stuck
`Pending` or `Missing`.

## Archiving a host

Archive a host when you give its server up: cancelled, returned or
replaced. An archived host keeps its record (the server's name, where
it was, what it cost, since when, who archived it and why) and its
history. It is counted nowhere: not in the hosts list, the capacity,
the monthly cost or the hosts without a price. meshi runs no operations
on it, and nothing can claim it. Its phase is `Archived`.

In the UI, open the host and press **Archive…** in the Archive panel.
Give a reason if you like (at most 1024 characters). The archived hosts
are on the **Archive** page. With the API:

```sh
curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"reason": "returned to Hetzner"}' "$API/hosts/default/robot-main-2345682/archive"
curl -s -H "Authorization: Bearer $TOKEN" "$API/hosts?phase=Archived" | jq -r '.items[].name'
```

Archiving needs `hosts.update` (`operator` has it). It is refused
(`409`) for a claimed host, a host with an operation request that is not
done yet, a held host (`bob left worker-07 alone on 17 Dec: it is in
use. Release it first`), a host that cleans up after an operation of
several steps that was cancelled (`... is cleaning up after <action>;
wait for it`), and a host that is archived already.

Archiving does not cancel anything at the ISP. A Robot server you
cancelled stays in Robot's listing, with the provider status
`cancelled`, until its term ends, and Hetzner bills it until then. The
UI warns when you archive a server the ISP still lists without saying
it is cancelled: it may still be billed. The hosts page counts the
archived hosts the ISP still lists under the monthly cost (`Not
counted: 1 archived host the ISP still lists`). Those of a deleted
account do not count: nothing lists them any more.

What meshi keeps doing for an archived host:

- The sync still reads it: provider status, addresses, power and
  `lastSeen` stay current, and the `Listed` condition says whether the
  ISP still lists the server. When the listing drops it, the host
  stays `Archived`; it records no `NotListed` event and is left out of
  the account's `HostsMissing` event. Listed again, it stays archived.
- meshi does not read its details, inspect it or run operations on it.
  An operation asked with kubectl ends `Failed` with `the host is
  archived`. An operation of several steps under way when the host was
  archived with kubectl only runs its cleanup.
- It has no owner reference to its account, so it stays when the
  account is deleted. An account added again with the same name finds
  it and leaves it archived.
- It has no [login of its own](#a-server-with-a-login-of-its-own) any
  more: meshi removes it with the archiving, and its password too, where
  meshi made the Secret.

You can still correct its record: its price, date, description and
labels. The archive's price and date follow a corrected price or date.
Maintenance does not apply to an archived host.

**Restore** a host (on its page or the Archive page, or `DELETE
$API/hosts/<namespace>/<name>/archive`) to count it again. It gets its
owner reference back, and its phase is what it would be without the
archive (`Missing` if the ISP no longer lists the server). A login of the
server's own does not come back: set it again. A host whose
account was deleted cannot be restored (`409`, and the UI's Restore is
off): nothing would sync it, and it would count as the live server its
last listing had, for good. Add the account again first, or delete the
host.

With kubectl, set `spec.archive` yourself; the host controller removes
the owner reference. Remove `spec.archive` to restore, while the
account exists; the next sync that lists the server gives the host its
owner back:

```sh
kubectl patch mhost robot-main-2345682 --type merge \
  -p '{"spec":{"archive":{"reason":"returned","archivedBy":"kubectl:jane","archivedAt":"2026-12-15T10:00:00Z"}}}'
kubectl patch mhost robot-main-2345682 --type json -p '[{"op":"remove","path":"/spec/archive"}]'
```

The API also records the host's price and date in the archive, and the
`api.write` audit event has the reason; kubectl does neither. See
[HostArchive](reference.md#hostarchive).

### History

Every host has a history in `status.history`: when it was discovered,
its phase changes, when it went missing and was listed again, the
operations people asked for (who, and how they ended), and when it was
archived and restored. A `give-back` is there with who ordered it and how it ended;
of its tries that fail, only the first of a run. A hold and a release are operations people asked
for, with who and why. An acquisition leaves an entry whoever asked for
it. meshi's own successful refreshes and inspections leave none, and of
meshi's own operations that fail only the first of a run of failures of
the same action does. An accept's entry has its note. An install that
went through adds an entry `Installed`: the system, the hostname, the
profile and the new host key. `InRescue` and `LeftRescue` say when the
server came to [wait in the rescue
system](#a-server-that-waits-in-the-rescue-system), when it stopped
answering there, and when it left. `NewServer` says that the server came as a [new
one](#a-new-server-that-meshi-moves-there-by-itself), and why meshi left it to a person. `Terminal` says who opened
[a terminal](ui.md#a-terminal-on-the-server) on the server and as which user, and of
those it keeps the last 20: the audit log has them all, and when each ended. The
history keeps the last
100 entries, and only meshi writes it. The host's page
shows it, newest first:

```sh
kubectl get mhost robot-main-2345682 -o jsonpath='{range .status.history[*]}{.time} {.type} {.phase}{.action} {.by}{"\n"}{end}'
```

## Removing a host

Deleting a host removes it from the inventory and changes nothing at
the ISP:

```console
$ kubectl delete mhost robot-main-2345682
$ curl -s -X DELETE -H "Authorization: Bearer $TOKEN" "$API/hosts/default/robot-main-2345682"
```

The API refuses to delete a claimed or a held host (`409`). kubectl does not
check: a held host is gone then, so do not delete one with it. A claimed one
stays until its server was given back, as meshi keeps the finalizer
`meshi.zhurko.de/claimed` on it ([deleted with
kubectl](#when-the-host-or-its-account-is-deleted)). The API also refuses to
delete a host while an operation of several steps is under way on it, or
requested of it: cancel the operation and wait for its cleanup, or wait
for it to end; a cleanup under way cannot be cancelled, only waited for.
The cleanup needs the host; a kubectl delete of the host stops it where
it is. Deleting needs `hosts.delete` (`admin`), also for an archived
host. To keep a record of a server you gave up,
[archive](#archiving-a-host) its host instead.

If the account still lists the server, the next sync creates the host
again, as a new object: `Pending` until its details are read and, where
the account's [acquisition](#acquisition) is on, until it is acquired or
accepted again. It comes without what you had given it (labels,
description, maintenance, a hold, your price and date, [a login of the
server's own](#a-server-with-a-login-of-its-own)), its last operation,
its acquisition record (an acceptance with it) and its recorded SSH host
keys. A server that [was there
before](concepts.md#servers-that-were-there-before) counts as one that
came later after that: with acquisition on, meshi logs in to it by
itself. meshi has no setting that leaves single servers
of an account out of the inventory. To keep a server out of clusters,
[leave it alone](#held-hosts-and-release) or put its host in
[maintenance](#maintenance) instead of deleting it.

Deleting an account deletes all of its hosts but the archived ones
([concepts](concepts.md#ownership-and-deletion)). The API refuses it
while one of them is claimed or held; with kubectl, the claimed ones stay
until they were given back.

## See also

- [ISP accounts](accounts.md): credentials, syncs, SSH inspection.
- [OS profiles](profiles.md): what a server becomes when its system is
  installed ([installing a system](#installing-an-operating-system)).
- [Web UI](ui.md): the hosts page and a host's page.
- [Troubleshooting](troubleshooting.md): hosts, operations, inspections.
