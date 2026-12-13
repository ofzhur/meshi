<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Resource reference

Every field of meshi's custom resources, `MeshiAccount` and
`MeshiHost`, with its type, default and validation, followed by their
conditions, labels, annotations, events, Secrets, owner references and
names.
The types are defined in `api/v1alpha1`; the CRDs generated from them
are in `config/crd/bases`. What the objects mean is in
[concepts](concepts.md), how to work with them in [ISP
accounts](accounts.md) and [hosts](hosts.md).

`kubectl explain` prints the same field descriptions from the
installed CRDs:

```console
$ kubectl explain meshiaccount.spec.inspection
$ kubectl explain meshihost.status.hardware --recursive
```

## Overview

| | `MeshiAccount` | `MeshiHost` |
|---|---|---|
| API version | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` |
| Plural | `meshiaccounts` | `meshihosts` |
| Short name | `macct` | `mhost` |
| Categories | `cluster-api`, `meshi` | `cluster-api`, `meshi` |
| Scope | namespaced | namespaced |
| Status subresource | yes | yes |
| `spec` | required | required |
| Created by | you | the sync worker |

Both CRDs carry the label `cluster.x-k8s.io/provider:
infrastructure-meshi`, which clusterctl uses to find a provider's
objects. The categories let you list them together:

```console
$ kubectl get meshi                # every MeshiAccount and MeshiHost of the namespace
$ kubectl get meshi -A             # of all namespaces
$ kubectl get cluster-api -A       # with every other Cluster API object
$ kubectl get macct,mhost          # the same as kubectl get meshi
```

The types in the tables below are:

| Type | Form |
|---|---|
| string, boolean | as in JSON |
| integer | a whole number (int32 unless the table says otherwise) |
| duration | a Go duration as a string: `15m`, `1h30m`, `90s` |
| time | an RFC 3339 time as a string, in UTC: `2026-12-12T10:00:00Z` |
| quantity | a Kubernetes quantity: `64Gi`, `512G`, `"512110190592"` (bytes) |
| map | an object of string keys and string values |

## MeshiAccount

An ISP account whose servers meshi lists into its inventory.

```yaml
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
  paused: false
  description: Dedicated servers of the main Robot account
  hostLabels:
    env: prod
  inspection:
    sshKeyRef:
      name: robot-main-ssh
    user: root
    port: 22
    auto: false
status:
  observedGeneration: 1
  lastSyncTime: "2026-12-12T10:00:03Z"
  lastSyncAttempt: "2026-12-12T10:00:03Z"
  lastSyncRequest: "2026-12-12T09:58:41.512345678Z"
  hosts: 5
  capabilities: [inventory, describe, rename, rdns, power, rescue, hardware]
  # conditions: Ready and Synced, see below
```

### MeshiAccount spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `type` | string | | required; `hetzner-robot` or `hetzner-cloud`; immutable | The ump provider type of the account. `hetzner-robot` is a Hetzner Robot web service user (dedicated servers), `hetzner-cloud` a Hetzner Cloud project. |
| `credentialsRef` | [SecretReference](#secretreference) | | required | The Secret, in the account's namespace, whose data keys are the provider type's settings ([credentials Secret](#credentials-secret)). |
| `syncInterval` | duration | the manager's `--default-sync-interval`, `15m` | a Go duration (units `h`, `m`, `s`, `ms`, `us`, `ns`, an optional leading `+`) of at least `1m`, at most 64 characters. Kubernetes refuses anything else (`1d`, `2w`, `3 days`, negative values, `30s`): `spec.syncInterval: Invalid value: "string": must be a Go duration of at least 1m (e.g. 15m, 1h30m)`. The sync worker treats a shorter value, which only an account stored before this check can hold, as `1m`. | How often the account's servers are listed. Hetzner Robot allows 200 requests an hour per account; a listing costs one plus one per server. |
| `paused` | boolean | `false` | | Stops the account's syncs and its hosts' operations: the API refuses operations on its hosts, and requests written with kubectl wait until it is `false` again. |
| `description` | string | `""` | at most 1024 characters, in Kubernetes and the API; characters, not bytes (`é` is one) | Free text for the operators. |
| `hostLabels` | map | | at most 64 entries. Kubernetes refuses keys under `meshi.zhurko.de` ([reserved keys](#reserved-keys)): `keys under meshi.zhurko.de are meshi's own`; keys that are no label keys (an optional lower-case DNS subdomain and `/`, then a name of at most 63 characters); and values longer than 63 characters. The API refuses all of these, more than 64 entries included, with a `422` naming the problem. A value with characters a label value may not hold (`has space`) passes kubectl, but the API refuses it and the sync worker does not apply it. | Labels the sync worker puts on every host of the account, for host selectors. A key removed from the map, or whose value is no longer a valid label value, is removed from the hosts at the next sync; a host's own label with the same key is overwritten. |
| `inspection` | [InspectionSpec](#inspectionspec) | none: no SSH inspection | | Lets meshi log in to the account's servers over SSH with a key and read their hardware with read-only commands. Hosts are inspected on request, and by themselves when `auto` is set. |

### InspectionSpec

`spec.inspection` of a `MeshiAccount`.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `sshKeyRef` | [SecretReference](#secretreference) | | required | A Secret in the account's namespace holding the private key under `ssh-privatekey` ([SSH key Secret](#ssh-key-secret)). |
| `user` | string | `root` | the API takes at most 64 characters without spaces | The login name. |
| `port` | integer | `22` | 1 to 65535 | The SSH port. |
| `auto` | boolean | `false` | | Inspect, without being asked, every host of the account that is listed, on, has an IPv4 address, has had its details read, has no hardware from an inspection yet, is not claimed and has no operation request. The account's syncs ask for these inspections. A host whose last inspection failed is tried again after an hour. |

### MeshiAccount status

| Field | Type | Description |
|---|---|---|
| `observedGeneration` | integer (int64) | The generation of the spec the last sync (or pause) worked from. When the spec changes during a sync, it stays behind `metadata.generation`, and a new sync starts at once. |
| `conditions` | list of [Condition](#conditions) | `Ready` and `Synced`; one per type. |
| `lastSyncTime` | time | When the last successful sync finished. |
| `lastSyncAttempt` | time | When the last sync, successful or not, finished. After a successful one, the next is due `syncInterval` later. |
| `lastSyncError` | string | The error of the last sync (the provider could not be built, the listing failed, hosts could not be updated), cut to 4096 bytes (ending `...`; the `Synced` condition's message keeps up to 32 KiB); empty after a sync that went through. |
| `lastSyncRequest` | string | The value of the [sync-requested](#meshizhurkodesync-requested) annotation that the last sync answered. |
| `hosts` | integer | The number of servers the last successful listing found. |
| `capabilities` | list of strings | What ump says the account's provider can do: `inventory`, `describe`, `rename`, `rdns`, `power`, `rescue`, `hardware`. meshi checks `describe` before a `refresh` and `power` before a power action. |

### MeshiAccount conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Ready` | `True` | `ProviderReady` | the credentials Secret was read and the provider was built |
| `Ready` | `False` | `AuthenticationFailed` | the ISP refused the credentials (HTTP 401) when the last listing asked; `Synced` is `False` with the same reason |
| `Ready` | `False` | `UnsupportedType` | the type is not one this version of meshi takes (CRDs newer than the running meshi) |
| `Ready` | `False` | `SecretNotFound` | the credentials Secret does not exist in the account's namespace |
| `Ready` | `False` | `SecretUnreadable` | reading the Secret failed, for example because meshi may not read Secrets in the namespace |
| `Ready` | `False` | `InvalidSecret` | a required key is missing, empty or only whitespace (the message names it), or `url` is not an absolute http or https URL with a host (`url must be an http or https URL (e.g. https://proxy.example:8443)`, `url has no host`, `url is no valid URL`; the value is not repeated) |
| `Ready` | `False` | `BuildFailed` | ump could not build the provider from the settings |
| `Synced` | `True` | `Synced` | the last listing went through; the message says how many servers it had |
| `Synced` | `False` | `Paused` | the account is paused |
| `Synced` | `False` | `ProviderNotReady` | `Ready` is `False`; no listing was tried |
| `Synced` | `False` | `AuthenticationFailed` | the ISP refused the credentials (HTTP 401); `Ready` is `False` too |
| `Synced` | `False` | `RateLimited` | the ISP refused the listing for its rate limit; the next try is 5 minutes later |
| `Synced` | `False` | `ListFailed` | any other failure of the listing: the network, the ISP's API |
| `Synced` | `False` | `HostUpdateFailed` | the listing went through, but some hosts could not be created or updated in Kubernetes (a host deleted during the sync does not count: the next sync creates it again) |
| `Synced` | `False` | `NoInventory` | the provider cannot list servers (not the case for the Hetzner types) |

The messages say what happened; a failed sync's error is also in
`status.lastSyncError`.

### MeshiAccount printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| TYPE | `spec.type` | always |
| HOSTS | `status.hosts` | always |
| READY | the status of condition `Ready` | always |
| SYNCED | the status of condition `Synced` | always |
| LAST SYNC | `status.lastSyncTime` | always |
| PAUSED | `spec.paused` | with `-o wide` |
| AGE | `metadata.creationTimestamp` | always |

```console
$ kubectl get macct -o wide
NAME         TYPE            HOSTS   READY   SYNCED   LAST SYNC   PAUSED   AGE
cloud-main   hetzner-cloud   2       True    True     4m          false    12d
robot-main   hetzner-robot   5       True    True     9m          false    12d
```

LAST SYNC is the last successful listing: an account whose syncs fail
shows SYNCED `False` and a LAST SYNC that grows older.

## MeshiHost

One server of an ISP account. The sync worker creates it when the
account's listing first has the server and keeps its status current.
(The price in this example is made up.)

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiHost
metadata:
  name: cloud-main-100001
  namespace: default
  labels:
    meshi.zhurko.de/account: cloud-main
    meshi.zhurko.de/provider: hetzner-cloud
    meshi.zhurko.de/server-id: "100001"
    meshi.zhurko.de/kind: cloud
    meshi.zhurko.de/location: fsn1
    meshi.zhurko.de/product: cpx31
    meshi.zhurko.de/arch: amd64
    role: web
  ownerReferences:
  - apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
    kind: MeshiAccount
    name: cloud-main
    uid: 0b6c3c1e-5f0e-4d4e-9a57-2f3d1c0e8a11
    controller: true
    blockOwnerDeletion: true
spec:
  accountRef:
    name: cloud-main
  serverID: "100001"
  maintenance: false
  description: public web frontend
status:
  phase: Available
  provider:
    type: hetzner-cloud
    serverName: web-01
    kind: cloud
    product: cpx31
    location: fsn1
    status: running
    arch: amd64
    labels:
      team: web
  addresses:
    ipv4: 203.0.113.11
    ipv6: 2001:db8:c1:11::/64
  power: "on"
  price:
    amount: "15.90"
    currency: EUR
    period: month
  hardware:
    source: api
    arch: amd64
    cpu:
      cores: 4
      type: shared
    memory: 8Gi
    disks:
    - size: 160G
      type: nvme
    collectedAt: "2026-12-01T09:00:07Z"
  details:
  - name: Type
    fields:
    - key: cpu_type
      label: CPU type
      value: shared
    # ... more fields and sections
  firstSeen: "2026-12-01T09:00:02Z"
  lastSeen: "2026-12-12T10:00:02Z"
  detailsUpdated: "2026-12-01T09:00:07Z"
  lastOperation:
    id: 6f1c0f3e9b2a4d1e
    action: reboot
    state: Succeeded
    message: reboot accepted by the provider; the power is on
    requestedBy: admin
    requestedAt: "2026-12-12T10:01:00Z"
    startedAt: "2026-12-12T10:01:01Z"
    finishedAt: "2026-12-12T10:01:09Z"
  conditions:
  - type: Listed
    status: "True"
    reason: Listed
    message: account cloud-main lists server 100001
    lastTransitionTime: "2026-12-01T09:00:02Z"
    observedGeneration: 1
  # ... and Described; see MeshiHost conditions
  observedGeneration: 1
```

### MeshiHost metadata

| Field | Set by | Description |
|---|---|---|
| `name` | the sync worker | `<account>-<serverID>`, see [names](#names). |
| `namespace` | the sync worker | The account's namespace. |
| `labels` | the sync worker and you | The [system labels](#system-labels), the account's `hostLabels`, and yours. |
| `annotations` | you, the API, meshi | [`meshi.zhurko.de/operation`](#meshizhurkodeoperation) while an operation request is not done; [`meshi.zhurko.de/host-labels`](#meshizhurkodehost-labels) when the account has `hostLabels`. |
| `ownerReferences` | the sync worker | The host's account, as its controller ([owner references](#owner-references-and-finalizers)). |

### MeshiHost spec

The sync worker creates the host with `accountRef` and `serverID`; the
rest is the operators' and, in step 2, the provisioning controller's.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `accountRef` | [LocalReference](#localreference) | | required; immutable | The `MeshiAccount`, in the host's namespace, that lists the server. |
| `serverID` | string | | required; at least 1 character; immutable | The provider's ID of the server: the Robot server number, the Cloud server ID. |
| `maintenance` | boolean | `false` | | Takes the host out of provisioning; phase `Maintenance`. |
| `description` | string | `""` | at most 1024 characters, in Kubernetes and the API; characters, not bytes (`é` is one) | Free text for the operators. |
| `consumerRef` | ObjectReference | | | The object that claimed the host for a cluster (a `MeshiMachine`), with `apiVersion`, `kind`, `namespace`, `name`, `uid`, `resourceVersion` and `fieldPath`; replaced as a whole. Set and cleared by step 2's provisioning controller; phase `Claimed`. |

### MeshiHost status

| Field | Type | Description |
|---|---|---|
| `phase` | string | `Pending`, `Available`, `Maintenance`, `Claimed` or `Missing`; see [phase](#phase). |
| `provider` | [ProviderInfo](#providerinfo) | What the provider's listing says of the server. |
| `addresses` | [HostAddresses](#hostaddresses) | The server's public addresses. |
| `power` | string | `on`, `off` or `unknown`; see [power](#power). |
| `price` | [Price](#price) | What the server costs, where the provider says. |
| `hardware` | [HostHardware](#hosthardware) | What meshi knows of the server's hardware. |
| `details` | list of [DetailSection](#detailsection) | The provider's facts of the server (ump's describe), by section, for display. Read by `refresh`. |
| `firstSeen` | time | When a listing first had the server. |
| `lastSeen` | time | When a listing last had the server. |
| `detailsUpdated` | time | When `details` and the provider's hardware were last read. Unset until the first `refresh` succeeds; the host is `Pending` until then. |
| `lastOperation` | [OperationStatus](#operationstatus) | The last operation asked of the host and how it went. |
| `inspection` | [InspectionStatus](#inspectionstatus) | The state of the SSH inspection; unset before the first one. |
| `conditions` | list of [Condition](#conditions) | `Listed`, `Described`, `Inspected`; one per type. |
| `observedGeneration` | integer (int64) | The generation of the spec the status is about. |

### ProviderInfo

`status.provider`, from the account's listing.

| Field | Type | Description |
|---|---|---|
| `type` | string | The provider type: `hetzner-robot` or `hetzner-cloud`. |
| `serverName` | string | The server's name at the provider. Hetzner Robot does not require it to be unique; a Robot server without a name shows its number. |
| `kind` | string | `bare-metal` or `cloud`. |
| `product` | string | The server model or the cloud server type, as the provider spells it: `AX41-NVMe`, `cpx31`. |
| `location` | string | The datacenter, region or zone, lower-cased: `fsn1-dc14`. |
| `status` | string | The provider's status of the server, lower-cased. Robot: `running` or `off` where Robot reports the power state, else Robot's own status (`ready`, `in process`), and `cancelled` for a cancelled server. Cloud: the server's status, such as `running`, `off`, `initializing`. |
| `arch` | string | The CPU architecture, where the provider says: `amd64`, `arm64`. |
| `labels` | map | The provider-side labels or tags of the server (Hetzner Cloud labels). They are not copied to the host's labels. |

### HostAddresses

`status.addresses`.

| Field | Type | Description |
|---|---|---|
| `ipv4` | string | The primary public IPv4 address. |
| `ipv6` | string | The primary public IPv6 address or prefix: `2001:db8:10:7::/64`. |

### Price

`status.price`, set from the listing where the provider states a price;
for a Hetzner Cloud server the server type's monthly net price at the
server's location. Hetzner Robot states none, so Robot hosts have no
`price`. All three fields are required when `price` is set.

| Field | Type | Description |
|---|---|---|
| `amount` | string | The amount as a decimal string, with at least two decimals: `"15.90"`. (The API shows it as a number.) |
| `currency` | string | `EUR`. |
| `period` | string | `month` or `hour`. |

### HostHardware

`status.hardware`. A fact nobody stated is left out.

| Field | Type | Validation | Description |
|---|---|---|---|
| `source` | string | required; `catalog`, `api` or `ssh` | Where the facts come from: the provider's product catalog (Hetzner Robot), the provider's API (Hetzner Cloud) or an SSH inspection. `ssh` ranks over `api` over `catalog`: a `refresh` never replaces facts of a higher source, an inspection replaces any. |
| `arch` | string | | `amd64` or `arm64`. |
| `cpu` | [HostCPU](#hostcpu) | | The processor. |
| `memory` | quantity | | The RAM, in 1024-based units: `64Gi`. |
| `disks` | list of [HostDisk](#hostdisk) | | The local disks. |
| `nics` | list of [HostNIC](#hostnic) | | The physical network interfaces; from an inspection only. |
| `description` | list of strings | | The provider's text the facts were read from: the product's description lines (`64 GB DDR4 RAM`), the server type's description. |
| `collectedAt` | time | | When the facts were read. |

#### HostCPU

| Field | Type | Description |
|---|---|---|
| `model` | string | `AMD Ryzen 5 3600`. Hetzner Cloud names none. |
| `cores` | integer | The physical cores; a cloud server's vCPUs. |
| `threads` | integer | The hardware threads, where known (an inspection, a catalog line that states them). |
| `type` | string | `shared` or `dedicated`, for a cloud server's vCPUs. |

#### HostDisk

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | | The kernel's name (`nvme0n1`, `sda`); from an inspection. |
| `size` | quantity | required | The capacity. From the catalog and the API in 1000-based units as drives are sold (`512G`), from an inspection in bytes as the kernel reports them. |
| `type` | string | | `nvme`, `ssd` or `hdd`, where known. |
| `model` | string | | The disk's model; from an inspection. |
| `serial` | string | | The disk's serial number; from an inspection. |

#### HostNIC

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required | The interface's name: `enp35s0`. |
| `mac` | string | | The hardware address, lower-case. |
| `speedMbps` | integer | | The link speed in Mbit/s, where the kernel says (not when the link is down). |

### DetailSection

An entry of `status.details`: a named group of the provider's facts,
rendered as text.

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required | The section's name. |
| `fields` | list of DetailField | | Its facts. |

A DetailField:

| Field | Type | Validation | Description |
|---|---|---|---|
| `key` | string | required | A stable key: `paid_until`. |
| `label` | string | required | The label to show: `Paid until`. |
| `value` | string | | The value as text. |

### OperationStatus

`status.lastOperation`.

| Field | Type | Validation | Description |
|---|---|---|---|
| `id` | string | required | The operation request's ID. |
| `action` | string | required | `refresh`, `inspect`, `power-on`, `power-off`, `power-off-hard`, `reboot` or `reset`. |
| `state` | string | required; `Pending`, `Running`, `Succeeded` or `Failed` | Where the operation is. `Pending`: not started, or put back: it waits while the account is paused, and a `refresh` or power operation that hit the provider's rate limit runs again 5 minutes later; the message says which. `Running`: running. `Succeeded`, `Failed`: done; `Failed` also for a request that was withdrawn (`cancelled: ...`) or interrupted (`interrupted: ...`, see [the operation annotation](#meshizhurkodeoperation)). |
| `message` | string | | What happened; the error when it failed. |
| `requestedBy` | string | | Who asked: the API's role (`admin`), `meshi` for the requests meshi makes by itself, or the note of a request written with kubectl. |
| `requestedAt` | time | | When it was asked for. |
| `startedAt` | time | | When it started. |
| `finishedAt` | time | | When it finished. |

### InspectionStatus

`status.inspection`.

| Field | Type | Description |
|---|---|---|
| `hostKey` | string | The SHA256 fingerprint of the SSH host key the first inspection saw (`SHA256:...`; of a host certificate, the certificate's key, so a renewed certificate is the same server). Later inspections refuse a server that answers with another key. Hosts recorded before meshi pinned a certificate by its key get one `HostKeyMismatch`; clear the field once. |
| `lastInspected` | time | When an inspection last went through. |
| `lastError` | string | The error of the last inspection; empty when it went through. |

### MeshiHost conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Listed` | `True` | `Listed` | the account's last successful listing had the server |
| `Listed` | `False` | `NotListed` | it did not; the phase is `Missing` |
| `Described` | `True` | `Described` | a `refresh` read the provider's details; the message says what it read |
| `Described` | `False` | `DescribeFailed` | the refresh of a host that was never described failed; the message has the error. A later failed refresh leaves the condition `True` and shows only in `status.lastOperation`. |
| `Inspected` | `True` | `Inspected` | an SSH inspection went through; the message sums up the hardware |
| `Inspected` | `False` | `InspectionFailed` | an inspection failed; the message and `status.inspection.lastError` have the error |
| `Inspected` | `False` | `HostKeyMismatch` | the server answered with another SSH host key than the recorded one |

A condition appears once it applies: a host that was never inspected
has no `Inspected` condition.

### Phase

`status.phase` is computed from the spec and the conditions, the first
that applies:

| Phase | When |
|---|---|
| `Missing` | condition `Listed` is `False` |
| `Claimed` | `spec.consumerRef` is set |
| `Maintenance` | `spec.maintenance` is `true` |
| `Pending` | `status.detailsUpdated` is unset: the details were never read |
| `Available` | otherwise |

meshi writes it whenever it updates the host's status and whenever the
host's spec changes. The API computes the phase from the object when it
answers, so it can be a moment ahead of `status.phase` right after a
change. [Concepts](concepts.md#phases) has the transitions.

### Power

`status.power` is the provider's word on the server's power: `on`,
`off` or `unknown`. A sync sets it from the server's status in the
listing (`running` is `on`, `off` is `off`, anything else `unknown`),
and a power action reads it again when it is done; a listing that
started before that reading, or while the power action runs, does not
overwrite it (nor `status.provider.status`). A power operation
recorded as `Running` for longer than an operation may take (10
minutes) no longer holds them.

### MeshiHost printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| ACCOUNT | `spec.accountRef.name` | always |
| SERVER | `status.provider.serverName` | always |
| IPV4 | `status.addresses.ipv4` | always |
| PRODUCT | `status.provider.product` | always |
| LOCATION | `status.provider.location` | always |
| CORES | `status.hardware.cpu.cores` | always |
| MEMORY | `status.hardware.memory` | always |
| POWER | `status.power` | always |
| PHASE | `status.phase` | always |
| TYPE | `status.provider.type` | with `-o wide` |
| AGE | `metadata.creationTimestamp` | always |

[Hosts](hosts.md#listing-hosts) shows the table.

## Shared types

### SecretReference

Names a Secret in the namespace of the object that refers to it.

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required; at least 1 character | The Secret's name. |

### LocalReference

Names an object in the same namespace.

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required; at least 1 character | The object's name. |

### Conditions

Conditions are standard Kubernetes conditions: `type`, `status`
(`True`, `False`, `Unknown`), `reason` (a CamelCase word), `message`,
`lastTransitionTime` and `observedGeneration`, one per type. The
reasons in the tables above are the ones meshi sets; the message says
what happened. `lastTransitionTime` changes only when the status does.

## Labels

### System labels

The sync worker sets these on every `MeshiHost` and keeps them current
at every sync. Operators cannot set or remove them: the API refuses
the keys, and the sync worker sets them back. (It resets these seven
keys only: another key under `meshi.zhurko.de/` set with kubectl stays
on the host, though the API refuses it too.)

| Label | Value | Example |
|---|---|---|
| `meshi.zhurko.de/account` | the account's name | `robot-main` |
| `meshi.zhurko.de/provider` | the provider type | `hetzner-robot` |
| `meshi.zhurko.de/server-id` | the server's ID at the provider | `2345678` |
| `meshi.zhurko.de/kind` | `bare-metal` or `cloud` | `bare-metal` |
| `meshi.zhurko.de/location` | the datacenter or location, lower-cased | `fsn1-dc14` |
| `meshi.zhurko.de/product` | the product or server type | `AX41-NVMe` |
| `meshi.zhurko.de/arch` | the CPU architecture | `amd64` |

Values are made fit for labels: characters a label value may not hold
(anything but letters, digits, `-`, `_` and `.`) become `-`, values are
cut to 63 characters, and leading and trailing `-`, `_` and `.` are
dropped. A label whose value is not known is left out.
`meshi.zhurko.de/arch` comes from the listing where the provider states
the architecture (Hetzner Cloud, Robot's RX line), else from the
host's hardware facts: the host controller sets it when a refresh or an
inspection finds the architecture and the host has none, so a Robot
host gets it with its first refresh, or with its first inspection when
its product is not in Robot's catalog.

### Labels of Secrets the API creates

| Label | Value |
|---|---|
| `meshi.zhurko.de/managed-by` | `meshi` |
| `meshi.zhurko.de/account` | the account's name |

They mark the credentials and SSH key Secrets the API (and so the UI)
created for an account; see [Secrets](#secrets).

### Labels of the CRDs

| Label | Value |
|---|---|
| `cluster.x-k8s.io/provider` | `infrastructure-meshi` |

### Reserved keys

The domain `meshi.zhurko.de` is meshi's: the key `meshi.zhurko.de`,
keys under `meshi.zhurko.de/`, and keys whose prefix is a subdomain of
it (`x.meshi.zhurko.de/...`). Kubernetes (the CRD) and the API refuse
them in an account's `hostLabels`, the API refuses them in label
changes of a host, and the sync worker does not apply them from
`hostLabels` that an account stored before the CRD checked.

## Annotations

### meshi.zhurko.de/sync-requested

On a `MeshiAccount`: asks for a sync now. Any new value does; the API
and the UI write the current time. The account's
`status.lastSyncRequest` records the value the last sync answered. A
request runs even during the 5-minute wait after a rate limit; a paused
account does not sync until it is resumed.

```console
$ kubectl annotate macct robot-main --overwrite \
    meshi.zhurko.de/sync-requested="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

### meshi.zhurko.de/operation

On a `MeshiHost`: asks for an operation. Its value is an operation
request in JSON:

```json
{"id": "6f1c0f3e9b2a4d1e", "action": "reboot", "requestedBy": "admin", "requestedAt": "2026-12-12T10:01:00Z", "force": false}
```

| Field | Type | Validation | Description |
|---|---|---|---|
| `id` | string | required, not empty | Identifies the request; a new request needs a new ID. The API uses 16 random hexadecimal digits. |
| `action` | string | required; `refresh`, `inspect`, `power-on`, `power-off`, `power-off-hard`, `reboot` or `reset` | The operation. |
| `requestedBy` | string | | Who asked. |
| `requestedAt` | time | RFC 3339 when given | When. |
| `force` | boolean | | Lets a power action through on a `Claimed` host. |

The host controller runs the request, records it in
`status.lastOperation` and removes the annotation. Until the controller
takes a request up, `status.lastOperation` holds the operation before
it; the API shows the request at once as the host's `lastOperation`,
`Pending` ([API](api.md#hosts)). A value that is not such a request
(malformed JSON, an empty `id`, an unknown action) ends as a `Failed`
operation with the error, and the annotation is removed.
A request whose `id` is that of the finished `status.lastOperation` is
removed without running again. [Hosts](hosts.md#with-kubectl-annotate)
has a script that writes one.

While a request waits (`Pending`: a paused account, a rate limit) the
annotation stays. If meshi stops while an operation runs (a rolling
upgrade, a lost leader lease, a crash), or cannot record how it went,
the annotation stays too, and the request is taken up again: `refresh`,
`inspect`, `power-on`, `power-off` and `power-off-hard` run again; a
`reboot` or `reset`, which may already have reached the provider, is
not sent again but ends `Failed` with `interrupted: meshi stopped or
lost its connection to the API server while the reboot ran, after it
may have reached the provider; check the server and ask again if it is
still needed` (`startedAt` kept), and the annotation is removed.

Removing the annotation withdraws a request that has not run:
`status.lastOperation` becomes `Failed` with `cancelled: the request
was removed before the operation ran`, and the host gets an
`OperationFailed` warning event. This cancels a request that waits for
its paused account or after a rate limit. An operation that is running
runs to its end; one left `Running` by a meshi that stopped ends
`Failed` with `interrupted: the request was removed while the
operation ran and meshi was stopped; how it went is unknown`.

### meshi.zhurko.de/host-labels

On a `MeshiHost`, kept by the sync worker: the label keys it put on the
host from its account's `hostLabels`, sorted and comma-separated
(`env,team`). It is how the sync worker knows which labels to remove
when a key leaves `hostLabels`. Do not change it.

## Events

meshi records Kubernetes events (through the `events.k8s.io` API) on
its objects. The sync worker reports as
`meshi.zhurko.de/sync-worker`, the host controller as
`meshi.zhurko.de/host-controller`.

| Object | Reason | Type | When |
|---|---|---|---|
| `MeshiAccount` | `UnsupportedType`, `SecretNotFound`, `SecretUnreadable`, `InvalidSecret`, `BuildFailed` | Warning | the provider could not be built |
| `MeshiAccount` | `AuthenticationFailed`, `RateLimited`, `ListFailed` | Warning | a listing failed |
| `MeshiAccount` | `HostsDiscovered` | Normal | a sync found new servers |
| `MeshiAccount` | `HostsMissing` | Warning | servers are no longer listed |
| `MeshiHost` | `NotListed` | Warning | the account's listing no longer has the server |
| `MeshiHost` | `OperationStarted` | Normal | an operation started |
| `MeshiHost` | `OperationWaiting` | Normal | an operation request waits: for its paused account, or 5 minutes after a rate limit |
| `MeshiHost` | `OperationSucceeded` | Normal | an operation went through |
| `MeshiHost` | `OperationFailed` | Warning | an operation failed, was refused, withdrawn (`cancelled`) or interrupted |

`kubectl describe` shows an object's events. Kubernetes keeps events
for about an hour by default.

## Secrets

### Credentials Secret

`spec.credentialsRef` of a `MeshiAccount` names a Secret in the
account's namespace whose data keys are the settings of the provider
type:

| Provider type | Key | Required | Value |
|---|---|---|---|
| `hetzner-robot` | `login` | yes | the Robot web service user (`#ws+...`) |
| | `password` | yes | its password |
| | `url` | no | overrides the API's base URL (a proxy, a test) |
| `hetzner-cloud` | `token` | yes | an API token of the project |
| | `url` | no | overrides the API's base URL (a proxy, a test) |

Other keys are ignored, and one trailing newline of a value is dropped
(files written with an editor end with one). A required key that is
missing, empty or only whitespace makes the account `Ready=False` with
reason `InvalidSecret`, and so does a `url` that is not an absolute
`http` or `https` URL with a host (plain `http` is allowed). `url` is
set in the Secret only, with kubectl or GitOps: the API refuses it in
`credentials` ([security](security.md#the-url-setting-and-outbound-requests)).
meshi reads the Secret at every sync, so a changed Secret is used from
the next sync on.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-credentials
  namespace: default
type: Opaque
stringData:
  login: "#ws+example"
  password: "<Robot web service password>"
```

[ISP accounts](accounts.md) explains where the credentials come from
and how to create the Secret.

### SSH key Secret

`spec.inspection.sshKeyRef` names a Secret holding an SSH private key,
in OpenSSH or PEM form and without a passphrase, under the key
`ssh-privatekey`, as in Secrets of type `kubernetes.io/ssh-auth`:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-ssh
  namespace: default
type: kubernetes.io/ssh-auth
stringData:
  ssh-privatekey: |
    -----BEGIN OPENSSH PRIVATE KEY-----
    ...
    -----END OPENSSH PRIVATE KEY-----
```

### Secrets the API creates

When an account is created through the API or the UI with the
credentials or the key themselves, the API creates the Secrets:

| Secret | Type | Holds |
|---|---|---|
| `<account>-credentials` | `Opaque` | the credentials |
| `<account>-ssh` | `kubernetes.io/ssh-auth` | the SSH private key |

Both are labeled as [above](#labels-of-secrets-the-api-creates) and
owned by the account. Changing the credentials through the API
replaces the settings it sends in `<account>-credentials` and keeps a
`url` set there with kubectl; removing or moving the inspection
settings deletes `<account>-ssh`, the Secret the API made, and never
the credentials Secret, even when the inspection named it. An account
that names an existing Secret instead keeps it as it is.

## Owner references and finalizers

| Object | Owner | As controller | Deleting the owner |
|---|---|---|---|
| `MeshiHost` | its `MeshiAccount` | yes, with `blockOwnerDeletion` | deletes the host |
| Secret the API created | the `MeshiAccount` | no | deletes the Secret |
| Secret you created | none | | leaves it |

The garbage collector of Kubernetes does the deleting. Nothing changes
at the ISP: the servers stay as they are.

meshi puts no finalizers on its objects in step 1: deleting an account
or a host is not held up by meshi. Finalizers it adds later will be
named under `meshi.zhurko.de/`.

## Names

- **Accounts** take any Kubernetes object name (a DNS-1123 subdomain).
  The API and the UI take at most 40 characters, so that host names,
  which add the server ID, stay readable.
- **Hosts** are named `<account>-<serverID>`: `robot-main-2345678`,
  `cloud-main-100001`. A server ID that is not usable in a name as it
  is (anything but lower-case letters and digits) is lower-cased, its
  other characters become `-`, and the first 8 hexadecimal digits of
  its SHA-256 hash are appended. A name that would be longer than 253
  characters is cut and ends in 8 hexadecimal digits of its hash.
  Hetzner's server IDs are numbers and appear as they are.
