<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Resource reference

Every field of meshi's custom resources, with its type, default and
validation: `MeshiAccount`, `MeshiHost` and `MeshiHostDisks` of the
inventory, `MeshiOSProfile` for OS profiles of your own, `MeshiCluster`,
`MeshiMachineTemplate` and `MeshiMachine` for clusters, and `MeshiUser`,
`MeshiRoleBinding` and `MeshiSession` of sign-in. Then the
sign-in configuration file `auth.yaml`, the conditions, labels,
annotations, events, Secrets, owner references and names, and at the
end meshi's flags and commands, its audit events, its health checks, its
metrics and the API's error codes.
The inventory types are defined in `api/v1alpha1`, the sign-in types in
`api/auth/v1alpha1`; the CRDs generated from them are in
`config/crd/bases`. What the objects mean is in
[concepts](concepts.md) and [authentication](authentication.md), how to
work with them in [ISP accounts](accounts.md), [hosts](hosts.md) and
[OS profiles](profiles.md).

`kubectl explain` prints the same field descriptions from the
installed CRDs:

```console
$ kubectl explain meshiaccount.spec.inspection
$ kubectl explain meshihost.status.hardware --recursive
$ kubectl explain meshiuser.status --recursive
```

## Overview

| | `MeshiAccount` | `MeshiHost` | `MeshiHostDisks` | `MeshiOSProfile` |
|---|---|---|---|---|
| API version | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` |
| Plural | `meshiaccounts` | `meshihosts` | `meshihostdisks` | `meshiosprofiles` |
| Short name | `macct` | `mhost` | `mdisks` | `mosp` |
| Categories | `cluster-api`, `meshi` | `cluster-api`, `meshi` | `cluster-api`, `meshi` | `cluster-api`, `meshi` |
| Scope | namespaced | namespaced | namespaced | namespaced |
| Status subresource | yes | yes | yes | yes |
| `spec` | required | required | empty | required |
| Created by | you | the sync worker | the host controller | you |

The kinds for clusters live in the namespaces that `--cluster-namespaces`
lists, beside the objects of Cluster API ([Cluster
API](cluster-api.md#7-clusters-on-your-servers)). A meshi with a database
does not have them:

| | `MeshiCluster` | `MeshiMachineTemplate` | `MeshiMachine` |
|---|---|---|---|
| API version | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` | `infrastructure.cluster.x-k8s.io/v1alpha1` |
| Plural | `meshiclusters` | `meshimachinetemplates` | `meshimachines` |
| Short name | `mcluster` | `mmtemplate` | `mmachine` |
| Categories | `cluster-api`, `meshi` | `cluster-api`, `meshi` | `cluster-api`, `meshi` |
| Scope | namespaced | namespaced | namespaced |
| Status subresource | yes | no | yes |
| `spec` | optional | required | required |
| Created by | you | you | Cluster API |

The sign-in kinds live in meshi's own namespace (`--system-namespace`,
the pod's namespace), and meshi reads and writes them only once
`auth.yaml` sets `publicURL` ([authentication](authentication.md)):

| | `MeshiUser` | `MeshiRoleBinding` | `MeshiSession` |
|---|---|---|---|
| API version | `auth.meshi.zhurko.de/v1alpha1` | `auth.meshi.zhurko.de/v1alpha1` | `auth.meshi.zhurko.de/v1alpha1` |
| Plural | `meshiusers` | `meshirolebindings` | `meshisessions` |
| Short name | `muser` | `mrb` | `msess` |
| Categories | `meshi-auth` | `meshi-auth` | `meshi-auth` |
| Scope | namespaced | namespaced | namespaced |
| Status subresource | yes | no | yes |
| `spec` | required | required | required, immutable |
| Created by | a user-admin, meshi at a provider sign-in, you | a user-admin, you | meshi at sign-in |

All ten CRDs carry the label `cluster.x-k8s.io/provider:
infrastructure-meshi`, which clusterctl uses to find a provider's
objects. The categories let you list them together:

```console
$ kubectl get meshi                # every object of the inventory and of clusters in the namespace
$ kubectl get meshi -A             # of all namespaces
$ kubectl get cluster-api -A       # with every other Cluster API object
$ kubectl get macct,mhost,mdisks,mosp   # the inventory alone
$ kubectl -n meshi-system get meshi-auth   # every MeshiUser, MeshiRoleBinding and MeshiSession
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
| list | a JSON array |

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
    registerKey: true
  acquisition:
    enabled: true
    rescue:
      required: false
status:
  observedGeneration: 1
  lastSyncTime: "2026-12-12T10:00:03Z"
  lastSyncAttempt: "2026-12-12T10:00:03Z"
  lastSyncRequest: "2026-12-12T09:58:41.512345678Z"
  hosts: 5
  capabilities: [inventory, describe, rename, rdns, power, rescue, hardware]
  ssh:
    publicKey: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJPphGimEHK50dSB7Wo+UdlHuO2EB3In5JIRsQvbKO25 meshi:default/robot-main
    fingerprintSHA256: SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE
    fingerprintMD5: 0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16
    generated: true
    atISP:
      name: meshi-default-robot-main-0fd0d53a
  acquisition:
    enabledSince: "2026-12-10T08:30:04Z"
  keysAtISP:
  - fingerprintMD5: 0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16
    fingerprintSHA256: SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE
    name: meshi-default-robot-main-0fd0d53a
    registeredAt: "2026-12-12T10:03:11Z"
  # conditions: Ready and Synced, see below
```

### MeshiAccount spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `type` | string | | required; `hetzner-robot` or `hetzner-cloud`; immutable | The ump provider type of the account. `hetzner-robot` is a Hetzner Robot web service user (dedicated servers), `hetzner-cloud` a Hetzner Cloud project. |
| `credentialsRef` | [SecretReference](#secretreference) | | required | The Secret, in the account's namespace, whose data keys are the provider type's settings ([credentials Secret](#credentials-secret)). |
| `syncInterval` | duration | the manager's `--default-sync-interval`, `15m` | a Go duration (units `h`, `m`, `s`, `ms`, `us`, `ns`, an optional leading `+`) of at least `1m`, at most 64 characters. Kubernetes refuses anything else (`1d`, `2w`, `3 days`, negative values, `30s`): `spec.syncInterval: Invalid value: "string": must be a Go duration of at least 1m (e.g. 15m, 1h30m)`. The sync worker treats a shorter value, which only an account stored before this check can hold, as `1m`. | How often the account's servers are listed. Hetzner Robot allows 200 requests an hour per account; a listing costs one plus one per server, and one more with `inspection.registerKey`. |
| `paused` | boolean | `false` | | Stops the account's syncs and its hosts' operations, but `hold` and `release`: the API refuses the others, and others written with kubectl wait until it is `false` again. |
| `description` | string | `""` | at most 1024 characters, in Kubernetes and the API; characters, not bytes (`é` is one) | Free text for the operators. |
| `hostLabels` | map | | at most 64 entries. Kubernetes refuses keys under `meshi.zhurko.de` ([reserved keys](#reserved-keys)): `keys under meshi.zhurko.de are meshi's own`; keys that are no label keys (an optional lower-case DNS subdomain and `/`, then a name of at most 63 characters); and values longer than 63 characters. The API refuses all of these, more than 64 entries included, with a `422` naming the problem. A value with characters a label value may not hold (`has space`) passes kubectl, but the API refuses it and the sync worker does not apply it. | Labels the sync worker puts on every host of the account, for host selectors. A key removed from the map, or whose value is no longer a valid label value, is removed from the hosts at the next sync; a host's own label with the same key is overwritten. |
| `inspection` | [InspectionSpec](#inspectionspec) | none: no SSH inspection | | Lets meshi log in to the account's servers over SSH with a key, a password or both, read their hardware with read-only commands and look at [what is on their disks](hosts.md#what-is-on-the-disks). Hosts are inspected on request, and by themselves when `auto` is set. |
| `acquisition` | [AcquisitionSpec](#acquisitionspec) | none: off | | Whether meshi looks at each server before its host is `Available` ([acquisition](accounts.md#acquisition)). |

### InspectionSpec

`spec.inspection` of a `MeshiAccount`. It needs `sshKeyRef`,
`passwordRef` or both; Kubernetes refuses one with neither: `give
sshKeyRef, passwordRef or both: meshi logs in with a key or a
password`. With both, meshi offers the key first, then the password
(by password login, then keyboard-interactive) in the same connection
([a password instead of a key, or as
well](accounts.md#a-password-instead-of-a-key-or-as-well)).

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `sshKeyRef` | [SecretReference](#secretreference) | none: no key | `sshKeyRef` or `passwordRef` required | A Secret in the account's namespace holding the private key under `ssh-privatekey` ([SSH key Secret](#ssh-key-secret)). |
| `passwordRef` | [SecretReference](#secretreference) | none: no password | `sshKeyRef` or `passwordRef` required | A Secret in the account's namespace holding the login password under `password` ([SSH password Secret](#ssh-password-secret)). meshi sends it only to a server whose host key an inspection or an acquisition has recorded (`status.inspection.hostKey` of its host), unless `passwordToNewHostKey` is set. |
| `passwordToNewHostKey` | boolean | `false` | | Send the password also to a server whose host key meshi has not recorded yet, trusting the first key it presents (and recording it, but not [a rescue system's](accounts.md#host-keys)). A risk: someone between meshi and the server at that first connection gets the password. Off, such a server gets no password: meshi tries the key alone, or, with a password only, does not connect (`HostKeyUnknown`). On a `hetzner-cloud` account it also allows what [`acquisition.rescue.trustFirstHostKey`](#accountrescuespec) does, which lets no password go anywhere ([accounts](accounts.md#a-password-instead-of-a-key-or-as-well)). |
| `user` | string | `root` | the API takes at most 64 characters without spaces | The login name. |
| `port` | integer | `22` | 1 to 65535 | The SSH port. |
| `auto` | boolean | `false` | | Inspect, without being asked, every host of the account that is listed, on, has an IPv4 address, has had its details read, has no hardware from an inspection yet, is not archived, is not claimed, is not held, is not kept `Pending` by its acquisition and has no operation request. A server that was there when the account's acquisition was turned on (`status.acquisition.arrival` of its host) is left out until somebody has looked at it. The account's syncs ask for these inspections. A host whose last inspection failed is tried again after an hour. Acquisitions do not depend on it. |
| `registerKey` | boolean | `false` | | Have each sync register the public half of the key at the ISP when it is not there, so that you can choose it when you order a server ([the key at the ISP](accounts.md#the-key-at-the-isp)). A key that somebody removes there comes back: turn this off first. Off, only an `acquire-rescue` and an `install` register the key. Without `sshKeyRef` it does nothing. Inspection settings with a key that are new in the UI or through the API get `true` unless the request says otherwise. |

### AcquisitionSpec

`spec.acquisition` of a `MeshiAccount`. Accounts created through the
API or in the UI get `enabled: true` unless the request says otherwise
(`--acquisition-for-new-accounts`); an account written with kubectl, in
git or in the chart's values has what it says, and without the field
acquisition is off.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `enabled` | boolean | `false` | | Have each host of the account examined before it is `Available`: meshi logs in to it over SSH, with the settings of `spec.inspection`, reads its hardware and the health of its disks (read-only commands) and compares it with what the provider says. It looks at [what is on the disks](hosts.md#what-is-on-the-disks) as well. Hosts that are `Available` when it is turned on stay so; the others wait. To the servers that are there then meshi logs in only when somebody asks for it (`status.acquisition.arrival`), to those that come later by itself (with `rescue.newServers` only to those that may be new). Off: a host is `Available` once its details were read. |
| `rescue` | [AccountRescueSpec](#accountrescuespec) | none | | What the ISP's rescue system is to the account's hosts. Absent: nobody has answered yet, and nothing of it holds. |

### AccountRescueSpec

`spec.acquisition.rescue` of a `MeshiAccount` ([servers that wait in the
rescue system](accounts.md#servers-that-wait-in-the-rescue-system)). The
API sets `required` for a new account that does not say, where its acquisition is on
and it has an SSH key, and the UI's dialog starts with it and with `newServers`. meshi sets
no field of an account that is there, nor of one written with kubectl, in git or in the
chart's values.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `required` | boolean | none, which is as `false` | Kubernetes refuses `true` without `acquisition.enabled`: `rescue.required needs enabled: a host is acquired before it is Available`. The API also refuses it for an account whose servers cannot wait there | Have a host be `Available` only while its server waits in the ISP's rescue system, ready for an install (condition `InRescue`). Turning it on or off restarts no server. On, the hosts whose servers do not wait there are `Pending` until somebody moves them (`acquire-rescue` with `then=wait`), and a server that restarts while it waits there is [moved back by meshi](hosts.md#when-a-server-that-waits-restarts), at most 3 times in 24 hours. Absent, the UI asks. |
| `newServers` | boolean | `false` | Kubernetes refuses `true` without `required`: `rescue.newServers needs rescue.required: a new server is moved to wait in the rescue system`. In the API, turning it on needs `hosts.install` as well | Have meshi move [new servers](accounts.md#new-servers-by-themselves) of the account into the rescue system by itself: it restarts a server that came while it was watching, that takes the account's key, whose system proves that it is new, and that has nothing else on its disks. That system may be erased then. Turning it on or off restarts no server. |
| `trustFirstHostKey` | boolean | `false` | | Trust the first host key that a rescue system shows which meshi started, where the ISP does not report it (Hetzner Cloud): `acquire-rescue` and `install` need it there. No password goes anywhere because of it. `inspection.passwordToNewHostKey` allows the same. |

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
| `capabilities` | list of strings | What ump says the account's provider can do: `inventory`, `describe`, `rename`, `rdns`, `power`, `rescue`, `hardware`. meshi checks `describe` before a `refresh`, `power` before a power action, `rescue` and `power` before an `acquire-rescue` or an `install`, and `rdns` before a `set-rdns`, and reads the reverse DNS at a `refresh` only with `rdns`. |
| `ssh` | [AccountSSH](#accountssh) | The public half of the key `spec.inspection.sshKeyRef` names, or why meshi cannot use it. Absent without `sshKeyRef`. |
| `acquisition` | object | `enabledSince` (time): when a sync first found acquisition on and brought every listed host in line with it; from then on a host without an acquisition waits for one, and a server that is new counts as one that came later. Absent while acquisition is off, and until such a sync went through. `known` ([KnownServers](#knownservers)): the servers that the account ever had since meshi takes its new ones. Absent while `rescue.newServers` is off. |
| `keysAtISP` | list of [KeyAtISP](#keyatisp) | The public keys meshi registered at the ISP, oldest first, at most 16; the oldest go. |

### KeyAtISP

An entry of `status.keysAtISP` of a `MeshiAccount`: a public key that
meshi registered at the ISP ([the key at the
ISP](accounts.md#the-key-at-the-isp)). A sync of an account with
`registerKey` writes it, and an `acquire-rescue` or an `install` that
registered the account's key. A key that the ISP had already is not
listed, unless it has exactly the name that meshi gives it. meshi removes
no key at the ISP and no entry here, and does not look whether the keys
that the account no longer uses are still there.

| Field | Type | Validation | Description |
|---|---|---|---|
| `fingerprintMD5` | string | required; at most 64 characters | The key's MD5 fingerprint (`aa:bb:...`), by which Hetzner knows it. |
| `fingerprintSHA256` | string | at most 64 characters | Its SHA256 fingerprint (`SHA256:...`), as in `status.ssh`. |
| `name` | string | at most 512 characters | The key's name at the ISP: `meshi-<namespace>-<account>-` and the first 8 digits of its MD5 fingerprint (`meshi-default-robot-main-0fd0d53a`). An entry from an earlier meshi has the name without the digits. A sync puts right the name of the account's present key where the ISP has another. |
| `registeredAt` | time | | When meshi recorded it. |

### AccountSSH

`status.ssh` of a `MeshiAccount`. The account controller reads the key
Secret through the API server (not a cache) at each reconcile, a paused
account's included, and writes this when it changed. It never holds the
private half, and it does not wake the account: a Secret changed with
kubectl shows here after the account's next reconcile (within its sync
interval; at once on Sync now or a change to its spec or annotations; a
paused account's only on such a change or when it is resumed). meshi's
API and UI work the line and both fingerprints out of `publicKey` again,
and show nothing for a `publicKey` that is not exactly one key.

| Field | Type | Description |
|---|---|---|
| `publicKey` | string | The public half as a line of `authorized_keys`: type, key and the comment `meshi:<namespace>/<name>` (`ssh-ed25519 AAAA... meshi:default/robot-main`), for every key, yours too. |
| `fingerprintSHA256` | string | `SHA256:...`, as `ssh-keygen -l` shows it. |
| `fingerprintMD5` | string | The older form (`0f:d0:d5:...`), as Robot's key management shows it. |
| `generated` | boolean | Whether meshi made the key: `sshKeyRef` names `<name>-ssh`, a Secret the API made, and the account's [ssh-key annotation](#meshizhurkodessh-key) says `generated` with this key's fingerprint. |
| `message` | string | Why meshi cannot use the key; the other fields are empty then. `secret robot-main-ssh is not there`; `... is one meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it`; `... is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it`; `... has no ssh-privatekey`; `the ssh-privatekey of secret robot-main-ssh is protected by a passphrase; meshi needs a key without one`; `... is no private key meshi can read (OpenSSH or PEM; ed25519, ECDSA or RSA)`. When the Secret cannot be read at all (no right, the API server away), `status.ssh` stays as it was. |
| `atISP` | [SSHKeyAtISP](#sshkeyatisp) | What the last sync that looked found of this key at the ISP. Absent with `registerKey` off, and until a sync has looked for the present key. |

### SSHKeyAtISP

`status.ssh.atISP` of a `MeshiAccount`: the account's present key at the
ISP, as the last sync that looked for it found it. A new key starts
without it.

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | at most 512 characters | The name that the ISP has for the key: the one meshi gave it, or a person. It is the MD5 fingerprint for a key without a name. Empty when the ISP does not have the key. |
| `message` | string | at most 1024 characters | Why the key could not be looked for or registered; empty when the ISP has the key. With a `name` beside it, the name is the last that meshi knows of: from an earlier sync, or from `keysAtISP`. The messages, and what to do, are in [troubleshooting](troubleshooting.md#the-key-is-not-at-the-isp). |

### KnownServers

`status.acquisition.known` of a `MeshiAccount` with
[`rescue.newServers`](#accountrescuespec): by it a sync tells which server of the account
may be [new](accounts.md#new-servers-by-themselves). It is begun anew when the setting is
turned on, and when the credentials change. Numbers are only added to it. It alone makes
no server new: meshi has to have seen that one come itself.

| Field | Type | Validation | Description |
|---|---|---|---|
| `secret` | string | at most 128 characters | Which credentials the list is of: the UID of their Secret and its version. |
| `ids` | list of strings | at most 2000, of at most 32 characters | The ISP's numbers of the servers, sorted. |
| `listing` | string | at most 64 characters | While the list is open: a hash of the servers that the last listing had. Empty after one that was not complete or had none. |
| `seenAt` | time | | While the list is open: when a listing had these servers first. |
| `closedAt` | time | | When the list was closed: by the second listing in a row with the same servers, at least 10 minutes after the first. A server is new only where it came since. Absent while it is open. |
| `message` | string | at most 512 characters | Why no server that comes is new, though the list is closed: the account had more than 2000 servers. |

### MeshiAccount conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Ready` | `True` | `ProviderReady` | the credentials Secret was read and the provider was built |
| `Ready` | `False` | `AuthenticationFailed` | the ISP refused the credentials (HTTP 401) when the last listing asked; `Synced` is `False` with the same reason |
| `Ready` | `False` | `UnsupportedType` | the type is not one this version of meshi takes (CRDs newer than the running meshi) |
| `Ready` | `False` | `SecretNotFound` | the credentials Secret does not exist in the account's namespace |
| `Ready` | `False` | `SecretUnreadable` | reading the Secret failed, for example because meshi may not read Secrets in the namespace |
| `Ready` | `False` | `SecretNotAllowed` | the credentials Secret is one meshi writes for itself (it carries the label `meshi.zhurko.de/system-secret`, [below](#labels-and-annotations-of-meshis-own-secrets)), or one it made for a host (label `meshi.zhurko.de/host`); an account never uses such a Secret |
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
(The prices in this example are made up.)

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
  # Yours, both optional: they win over status.price and firstSeen.
  price:
    amount: "14.50"
    currency: EUR
    period: month
  since: "2024-03-01"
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
  reverseDNS:
  - address: 203.0.113.11
    name: web-01.example.com
  - address: 2001:db8:c1:11::1
    name: web-01.example.com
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
  acquisition:
    arrival: Before
    expected:
      source: api
      memory: 8Gi
      disks:
      - size: 160G
        type: nvme
      collectedAt: "2026-12-01T09:00:07Z"
    grandfatheredAt: "2026-12-10T08:30:04Z"
  lastOperation:
    id: 6f1c0f3e9b2a4d1e
    action: reboot
    state: Succeeded
    message: reboot accepted by the provider; the power is on
    requestedBy: token:admin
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
  # ... Described and Acquired; see MeshiHost conditions
  observedGeneration: 1
```

### MeshiHost metadata

| Field | Set by | Description |
|---|---|---|
| `name` | the sync worker | `<account>-<serverID>`, see [names](#names). It never changes; the UI shows the server's name first. |
| `namespace` | the sync worker | The account's namespace. |
| `labels` | the sync worker and you | The [system labels](#system-labels), the account's `hostLabels`, and yours. |
| `annotations` | you, the API, meshi | [`meshi.zhurko.de/operation`](#meshizhurkodeoperation) while an operation request is not done; [`meshi.zhurko.de/host-labels`](#meshizhurkodehost-labels) when the account has `hostLabels`; [`meshi.zhurko.de/terminal-login`](#meshizhurkodeterminal-login) once somebody opened a terminal. |
| `ownerReferences` | the sync worker, the host controller, the API | The host's account, as its controller ([owner references](#owner-references-and-finalizers)). An archived host has none: archiving removes it, restoring adds it back while the account exists. |

### MeshiHost spec

The sync worker creates the host with `accountRef` and `serverID`; the
rest is the operators' and, for a claimed host, the controllers' for clusters.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `accountRef` | [LocalReference](#localreference) | | required; immutable | The `MeshiAccount`, in the host's namespace, that lists the server. |
| `serverID` | string | | required; at least 1 character; immutable | The provider's ID of the server: the Robot server number, the Cloud server ID. |
| `maintenance` | boolean | `false` | | Takes the host out of provisioning; phase `Maintenance`. |
| `description` | string | `""` | at most 1024 characters, in Kubernetes and the API; characters, not bytes (`é` is one) | Free text for the operators. |
| `price` | [PriceSpec](#pricespec) | | all three fields required | The price you pay for the server, set by hand. It wins over `status.price` in the UI, the API and the summary's monthly cost. meshi never writes it. |
| `since` | string | | a date, `YYYY-MM-DD`, that exists; at most 10 characters | The day the server came to you, set by hand, from your order or contract. It wins over the date of `status.firstSeen`. meshi never writes it. |
| `hold` | [HostHold](#hosthold) | | beside `consumerRef` only with the reason `Install` (`a claimed host cannot be held, but for an install`); not with `archive` (`a held host cannot be archived; release it first`) | Keeps the host as it is: nothing is installed on the server, no cluster claims the host, and meshi neither inspects nor acquires it by itself, until somebody releases it. Phase `Held`. The host controller sets it for the actions `hold` and `install` and removes it for `release`; meshi does neither by itself. See [held hosts](hosts.md#held-hosts-and-release). |
| `login` | [HostLogin](#hostlogin) | | with `auth: Password` only with a `hostKey` | A login for this one server, which meshi uses instead of the account's SSH settings. The UI and the API ([a login for one server](api.md#a-login-for-one-server)) write it together with its [Secret](#host-login-secret). meshi removes it once an install has taken the server's old system away, and when the host is archived. |
| `consumerRef` | ObjectReference | | not with `archive`; not set while there is a `hold` (`a held host cannot be claimed; release it first`) | The object that claimed the host for a cluster (a `MeshiMachine`), with `apiVersion`, `kind`, `namespace`, `name`, `uid`, `resourceVersion` and `fieldPath`; replaced as a whole. meshi sets it as [a machine of a cluster takes the host](cluster-api.md#which-server-a-machine-gets), and it is removed by the host controller once the host [was given back](hosts.md#giving-a-claimed-host-back); phase `Claimed`. What meshi allows and refuses meanwhile: [claimed hosts](hosts.md#claimed-hosts). |
| `giveBack` | [HostGiveBack](#hostgiveback) | | only with `consumerRef` (`only a claimed host is given back`), which cannot change while it is there; it goes only together with that (`an order to give a host back goes only together with the claim; set giveBack.giveUp to end one that does not get through`) | The order to [give the host back](hosts.md#giving-a-claimed-host-back). meshi writes it as the `Machine` of the host's machine [is deleted](cluster-api.md#when-a-machine-goes), or a person with kubectl. The host controller removes it with the claim. |
| `archive` | [HostArchive](#hostarchive) | | not with `consumerRef` (`an archived host cannot be claimed`) or `hold` | Set when a person archives the host: a server you gave up. Phase `Archived`; meshi runs no operations on the host and counts it nowhere. Removing it restores the host. See [archiving a host](hosts.md#archiving-a-host). |

### MeshiHost status

| Field | Type | Description |
|---|---|---|
| `phase` | string | `Archived`, `Missing`, `Claimed`, `Held`, `Maintenance`, `Pending` or `Available`; see [phase](#phase). |
| `provider` | [ProviderInfo](#providerinfo) | What the provider's listing says of the server. |
| `addresses` | [HostAddresses](#hostaddresses) | The server's public addresses. |
| `reverseDNS` | list of [PTRRecord](#ptrrecord) | The reverse DNS entries the ISP has for the server's addresses; at most 256. |
| `power` | string | `on`, `off` or `unknown`; see [power](#power). |
| `price` | [Price](#price) | What the server costs, where the provider says. `spec.price` wins over it. |
| `hardware` | [HostHardware](#hosthardware) | What meshi knows of the server's hardware. |
| `disks` | [HostDisks](#hostdisks) | What is on the server's disks, in short, and where the decision about them is; absent while nobody looked or decided. The [MeshiHostDisks](#meshihostdisks) of the host's name has the whole. |
| `details` | list of [DetailSection](#detailsection) | The provider's facts of the server (ump's describe), by section, for display. Read by `refresh`. |
| `firstSeen` | time | When a listing first had the server. Its date (UTC) is the host's "since" unless `spec.since` is set. |
| `lastSeen` | time | When a listing last had the server. |
| `detailsUpdated` | time | When `details` and the provider's hardware were last read. Unset until the first `refresh` succeeds; the host is `Pending` until then, and longer when its account's acquisition is on. |
| `lastOperation` | [OperationStatus](#operationstatus) | The last operation asked of the host and how it went. |
| `inspection` | [InspectionStatus](#inspectionstatus) | The state of the SSH inspection; unset before the first one. |
| `acquisition` | [HostAcquisition](#hostacquisition) | The record of the host's acquisitions. The condition `Acquired` says what holds now. |
| `waiting` | [HostWaiting](#hostwaiting) | Whether the server waits in the ISP's rescue system, or how it left it; absent while nobody ever left it there. Only the host controller writes it. |
| `giveBack` | [HostGiveBackStatus](#hostgivebackstatus) | How the host is being given back, or how that ended the last time: it stays until the next one, or until the same object claims the host again; absent while nobody ordered it. Only the host controller writes it. |
| `installs` | list of [HostInstall](#hostinstall) | The installs of an operating system on the server, oldest first: at most 10; the oldest go first, but not the one whose system the server runs. An install gets its entry, `Running`, right before its installer starts; one that ends before has none. Only the host controller writes it. |
| `conditions` | list of [Condition](#conditions) | `Listed`, `Described`, `Inspected`, `Acquired`, `InRescue`, `DisksFree`, `Deleting`; one per type. |
| `history` | list of [HistoryEntry](#historyentry) | The host's life, oldest first: at most 100 entries; the oldest go first. Only meshi writes it. |
| `observedGeneration` | integer (int64) | The generation of the spec the status is about. |

### ProviderInfo

`status.provider`, from the account's listing.

| Field | Type | Description |
|---|---|---|
| `type` | string | The provider type: `hetzner-robot` or `hetzner-cloud`. |
| `serverName` | string | The server's name at the provider, read again at every sync, so a rename at the ISP shows at the next one. Hetzner Robot does not require it to be unique, and it is empty for a Robot server without a name (or one named after its own number). The UI names the host by it, `kubectl get mhost` shows it right after the name, and it is a [selectable field](#meshihost-selectable-fields). |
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

### PTRRecord

`status.reverseDNS`: the reverse DNS (PTR) entries of the server's
addresses, the primary IPv4 first, then the other addresses that have
one. The host controller reads them at every `refresh` where the
account's provider has the `rdns` capability, and again after a
`set-rdns`; reading them may fail without failing the refresh, and
then the entries read before stay. They are kept apart from
`addresses`, which every sync rewrites. Hetzner Robot's entries are
read from the account's list, which meshi keeps for 10 minutes, or
until a `set-rdns` of the account; Hetzner Cloud always has one for the
IPv4 address (its default name where none was set). See
[hosts](hosts.md#reverse-dns).

| Field | Type | Validation | Description |
|---|---|---|---|
| `address` | string | required; at most 64 characters | The address, in its canonical form: `192.0.2.17`, `2001:db8:10:7::25`. |
| `name` | string | at most 255 characters | The name the address points to; empty for an address without one. |

### Price

`status.price`, set from the listing where the provider states a price;
for a Hetzner Cloud server the server type's monthly net price at the
server's location. Hetzner Robot states none, so Robot hosts have no
`price` until you set one in the spec ([PriceSpec](#pricespec)). All
three fields are required when `price` is set.

| Field | Type | Description |
|---|---|---|
| `amount` | string | The amount as a decimal string, with at least two decimals: `"15.90"`. (The API shows it as a number.) |
| `currency` | string | `EUR`. |
| `period` | string | `month` or `hour`. |

### PriceSpec

`spec.price`: the price you set by hand. It has the fields of
[Price](#price), checked as they are written; the API checks the same
rules and answers 422 with the field's path. See
[your price and your date](hosts.md#your-price-and-your-date).

| Field | Type | Validation | Description |
|---|---|---|---|
| `amount` | string | required; digits with an optional point and 1 to 6 decimals; at most 9 digits before the point, no leading zero, no sign; at most 16 characters | The amount: `"49"`, `"39.90"`, `"0.0063"`. Quote it in YAML: an unquoted `39.90` is a number, which is refused. The API takes and shows it as a number. |
| `currency` | string | required; three capital letters | The currency's ISO 4217 code: `EUR`, `USD`. meshi does not convert currencies; the monthly cost has one total per currency. |
| `period` | string | required; `month` or `hour` | Hourly prices count 730 hours a month. |

### HostHold

`spec.hold`: who holds the host, since when and why. The host controller
writes it when somebody asks for `hold` or `install`; with kubectl you
write it yourself (see [holds and kubectl](hosts.md#holds-and-kubectl)).

| Field | Type | Validation | Description |
|---|---|---|---|
| `reason` | string | required; a capital letter, then letters, at most 32 characters | Why the host is held. `InUse`: a person left the server alone; an install is refused. `Install`: an [install](hosts.md#installing-an-operating-system) took it, from its first step on, and the server runs, or is to run, the system it installed; it may be installed again. On a claimed host it is that of an [install for its cluster](hosts.md#installing-a-claimed-host), and goes once that went through. `GivenBack`: a cluster [gave the host back](hosts.md#giving-a-claimed-host-back), and its disks were not erased, or not all of them, or whoever ordered that wanted it held; an install is refused. Later releases may add reasons; any reason holds the host. |
| `operationID` | string | at most 64 characters | The ID of the operation that took the hold. |
| `by` | string | at most 256 characters | Who: the principal's name of the request (`user:alice`, `token:admin`), or `machine:<namespace>/<name>`. |
| `at` | time | | Since when. |
| `note` | string | at most 256 characters, no control characters | Why, in the words of whoever left the server alone; may be empty. With `GivenBack`: what is known of the disks, then the order's `thenHold`. Where there is no room for both, the first ends with `...` or is left out, and `status.giveBack.message` has it whole. Never a secret: whoever reads the host reads it. |

### HostGiveBack

`spec.giveBack`: the order to [give a claimed host
back](hosts.md#giving-a-claimed-host-back).

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `disks` | string | | required; `Erase` or `Keep`; cannot be changed (`giveBack.disks cannot change once the give-back was ordered`) | `Erase`: the disks that the cluster took are erased, and the host can be used again. `Keep`: the server is switched off, nothing on its disks changes, and the host is `Held`. |
| `by` | string | `""` | at most 256 characters, no control characters | Who ordered it, for the history and the audit log. |
| `at` | time | | | When. |
| `provisioned` | boolean | `false` | | The cluster's system ran on the server. It matters only where the [record of its disks](#disksclaimed) is lost: the server is switched off then, whatever runs on it. |
| `thenHold` | string | `""` | at most 256 characters, no control characters | Has the host end `Held` with this note, also when its disks were erased. It stands whole in the note of the hold. |
| `giveUp` | boolean | `false` | | A person ends a give-back that [does not get through](hosts.md#when-a-give-back-does-not-get-through): the claim ends, and the host is `Held` with what is known of its disks. |

### HostLogin

`spec.login`: how to log in to the server's own system where that is not
as the account's `inspection` says ([a server with a login of its
own](hosts.md#a-server-with-a-login-of-its-own)). It counts as a whole: a field that is
left out has its default, not the account's value. The password or the
private key is no field of the host, as everybody who reads the host would
read it. It is in the Secret [`<host>-login`](#host-login-secret), whose
name is fixed.

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `user` | string | `root` | 1 to 64 characters, no white space, no control characters | The login name. |
| `port` | integer (int32) | `22` | 1 to 65535 | The SSH port. |
| `auth` | string | `AccountKey` | `AccountKey`, `Password` or `Key` | What to log in with. `AccountKey`: the account's key, with this user and port. `Password`: a password of this server; the account's key, where there is one, is tried first. `Key`: a private key for this server, and never the account's. |
| `hostKey` | string | `""` | empty, or `SHA256:` and 43 characters of base64; required with `auth: Password` (`a password needs hostKey: it goes only to a host key that somebody confirmed`) | The SHA256 fingerprint of the server's SSH host key that somebody confirmed for this login; of a host certificate, the certificate's key. The login goes to no server that shows another one. Without it, a login with a key goes to the host key that a login saw before, or else trusts the first one it is shown. |

### HostArchive

`spec.archive`: who archived the host, when and why, and what it cost
and since when at that moment. The API's archive route writes it; with
kubectl you write it yourself (see
[archiving a host](hosts.md#archiving-a-host)).

| Field | Type | Validation | Description |
|---|---|---|---|
| `reason` | string | at most 1024 characters | Why, in the words of whoever archived it; may be empty. |
| `archivedBy` | string | at most 256 characters | Who: the API writes the principal's name (`user:alice`, `token:admin`). |
| `archivedAt` | time | required | When. |
| `price` | [Price](#price) | | The host's price when it was archived: `spec.price` where it was set, else `status.price`. |
| `priceSource` | string | `manual` or `provider` | Where `price` came from. |
| `since` | string | a date, `YYYY-MM-DD` | The host's date when it was archived: `spec.since` where it was set, else the date of `status.firstSeen`. |
| `sinceSource` | string | `manual` or `firstSeen` | Where `since` came from. |

The API keeps `price` and `since` in step when you correct
`spec.price` or `spec.since` of an archived host.

### HostInstall

One entry of `status.installs`: what meshi installed on the server, with
which versions, who asked, and how it ended
([installing an operating system](hosts.md#installing-an-operating-system)).
It is meshi's record, not a credential.

| Field | Type | Validation | Description |
|---|---|---|---|
| `operationID` | string | required; at most 64 characters | The install's operation ID. |
| `profile` | string | required; at most 253 characters | The OS profile's name. |
| `profileSource` | string | required; `published` or `own` | Where the profile is: ump's storage, or a `MeshiOSProfile` in the host's namespace. |
| `hostname` | string | required; at most 253 characters | The new system's hostname. |
| `system` | string | at most 256 characters | What the new system says it is (`Debian GNU/Linux 13`); empty until it answered. Of Talos `Talos (v1.15.0)`, the version that was written, once the install went through. |
| `admin` | string | at most 64 characters | The user meshi logs in as on the new system, on port 22 and with the account's key only. Once the newest install without `oldSystem` has succeeded with one, inspections and acquisitions log in as this user. Empty for Talos, which has no SSH. |
| `rescueVersion` | string | at most 64 characters | The version of ump's rescue image the install ran in. |
| `imageVersion` | string | at most 64 characters | The version of the OS image the installer wrote. |
| `way` | string | at most 32 characters | The way of the decision about the disks: `erase`, `disks` or `keep`. |
| `kept` | integer (int32) | at least 0 | With the way `keep`, how many volumes and partitions with data the decision left as they are. |
| `keptRoot` | string | at most 256 characters | Where the old system's files are, where the decision kept them too: the folder `/old-root-20261217-113000`, or the subvolume `NAME-old-DATE` of a btrfs. |
| `oldSystem` | boolean | | The server runs the system that it ran before this install, or has it on its disks as it was: the install wrote nothing, or the server started that system again. How meshi logs in follows from the newest install without it. Only an install that failed has it, and only where meshi's record proves it. |
| `decision` | string | 64 hexadecimal digits | The hash of the decision about the disks. |
| `by` | string | at most 256 characters | Who asked for the install. |
| `startedAt` | time | | When the installer was started. |
| `finishedAt` | time | | When the install ended. |
| `state` | string | required; `Running`, `Succeeded` or `Failed` | How it stands. `Succeeded` once the new system answered (a worker of Talos does so only once it reaches its control plane: it counts without that, and `message` says that nobody has seen it run), also where the operation was cancelled or ran out of time while it looked at the disks afterwards. |
| `message` | string | at most 1024 characters | How it ended: the operation's message, or, for an install whose operation did not end `Succeeded` after the new system answered, that it is installed and why nobody looked at its disks afterwards. |

### HistoryEntry

One entry of `status.history`. The sync worker and the host controller
append them, and the API a `Terminal`; nobody else writes the history. meshi's own successful
refreshes and inspections leave no entry, so that they do not crowd out
the rest, nor does an acquisition of its own that it found no longer
due. Nor does a failure of meshi's own refresh, inspection or
acquisition right after a failure of the same action asked by meshi: a
run of them keeps its first entry, even when the message changes;
`status.lastOperation` (and the condition and event) have the latest.

| Field | Type | Description |
|---|---|---|
| `time` | time | When it happened. Required. |
| `startedAt` | time | When the operation began: `Operation` entries. Absent for one that never did, as it was withdrawn or refused while it waited, and in the entries of an older meshi. |
| `type` | string | What happened, below. Required; a capital letter, then letters, at most 32 characters. Later releases add types. |
| `phase` | string | The phase after it: `Phase`, `Listed` and `Restored` entries. |
| `action` | string | The operation's action: `Operation` entries. At most 32 characters. |
| `state` | string | How the operation ended, `Succeeded` or `Failed`: `Operation` entries. At most 32 characters. |
| `operationID` | string | The operation request's ID: `Operation`, `Installed`, `InRescue` and `LeftRescue` entries. At most 64 characters. |
| `by` | string | Who asked for the operation, who archived the host, or who opened the terminal. At most 256 characters. |
| `message` | string | The operation's message (its first 512 bytes), the reason the host was archived, what an install installed, what holds of a server that waited in the rescue system, or the user that a terminal logged in as. At most 1024 characters. |

| Type | Written by | When |
|---|---|---|
| `Discovered` | either | the first listing had the server, at `status.firstSeen`. A host from an older meshi gets it when meshi first writes its status after the upgrade. |
| `Phase` | either | the phase changed to `Pending`, `Available`, `Maintenance`, `Held` or `Claimed`; not for a host's first phase |
| `Missing` | the sync worker | the account's listing no longer had the server |
| `Listed` | the sync worker | the listing had it again; `phase` is the phase after (an archived host stays `Archived`) |
| `Operation` | the host controller | an operation ended, with `action`, `state`, `operationID`, `by` and `message` |
| `Archived` | either | `spec.archive` was set; `time` is `archivedAt`, `by` and `message` are `archivedBy` and `reason` |
| `Restored` | either | `spec.archive` was removed; `phase` is the phase after |
| `DisksDecided` | the host controller | a decision about the disks was made or renewed; `by` is who, `message` meshi's line with the way and how much is lost (`erase everything: 7 things are lost, about 772 GB used`) |
| `DisksChanged` | the host controller | a look found something the decision does not cover; `message` says what, in ump's words. Once for each difference under a decision: a look that finds it again, after one that did not, adds none |
| `DisksRunOut` | the host controller | the decision became older than 30 days |
| `DisksDecisionRemoved` | the host controller | the decision was taken back, or a release with `disks` `ask` took it away |
| `Installed` | the host controller | an install went through; `by` is who asked, `message` the system, the hostname, the profile and the new system's host key (`Debian GNU/Linux 13 as web-01.example.com, profile published/debian-13; host key SHA256:…`) |
| `NewServer` | either | the server came [new](hosts.md#a-new-server-that-meshi-moves-there-by-itself) to an account whose new servers meshi takes by itself, or meshi leaves it to a person: `message` says which, and why |
| `InRescue` | the host controller | the server waits in the ISP's rescue system: an `acquire-rescue` left it there (`by` is who asked, `ready in the rescue system`), it answers nothing any more, or it answers again or was found there (without `by`). The same one is not added twice within a day |
| `LeftRescue` | the host controller | the server waits there no more: `by` is who took it out, empty where a check found another system there; `message` is that of [`status.waiting`](#hostwaiting) at that moment |
| `Terminal` | the API | a person opened [a terminal](security.md#the-terminal) on the server: `by` is who, `message` as whom (`as root`). The last 20 of them are kept. When it ended is in the audit log |

"Either" is whichever controller writes the host's status first after
the change.

### HostHardware

`status.hardware`. A fact nobody stated is left out.

| Field | Type | Validation | Description |
|---|---|---|---|
| `source` | string | required; `catalog`, `api` or `ssh` | Where the facts come from: the provider's product catalog (Hetzner Robot), the provider's API (Hetzner Cloud) or an SSH login (an inspection or an acquisition). `ssh` ranks over `api` over `catalog`: a `refresh` never replaces facts of a higher source, an inspection or an acquisition replaces any. |
| `arch` | string | | `amd64` or `arm64`. |
| `cpu` | [HostCPU](#hostcpu) | | The processor. |
| `memory` | quantity | | The RAM, in 1024-based units: `64Gi`. |
| `disks` | list of [HostDisk](#hostdisk) | | The local disks. |
| `nics` | list of [HostNIC](#hostnic) | | The physical network interfaces; from an inspection or an acquisition only. |
| `description` | list of strings | | The provider's text the facts were read from: the product's description lines (`64 GB DDR4 RAM`), the server type's description. |
| `dmi` | [HostDMI](#hostdmi) | | What the firmware says of the machine; from an inspection or an acquisition only. |
| `firmware` | string | `uefi` or `bios` | How the server booted: `uefi` when `/sys/firmware/efi` exists, else `bios`; from an inspection or an acquisition only. |
| `bmc` | [HostBMC](#hostbmc) | | The server's baseboard management controller (IPMI), as an acquisition found it. An inspection leaves it empty: it runs no `ipmitool`. |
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
| `wwn` | string | | The disk's World Wide Name (`lsblk`'s `WWN`: `0x5002538e40a1b2c3`, `eui.002538b111b00001`); from an inspection. |
| `firmwareRevision` | string | | The disk's firmware revision (`lsblk`'s `REV`); from an inspection. |
| `health` | string | `ok`, `failed` or `unknown` | What the disk's own health check said at an acquisition (`smartctl -n standby -H -A`, or `nvme smart-log` where `smartctl` is missing): `ok` for PASSED or OK and no NVMe critical warning, `failed` for FAILED, `smartctl`'s exit status bit 3 (in a status `smartctl` gives itself, not one of a `smartctl` that could not start or died) or an NVMe critical warning, `unknown` when the check gave no answer. Empty when not checked: an inspection runs no `smartctl` or `nvme`. |
| `healthMessage` | string | at most 256 characters | Why: what the check answered (`smartctl: PASSED`, `NVMe critical warning 0x04: reliability`), or why there is no answer (`in standby`, `timed out`, `smartctl missing`, `the login user is not root`, `more than 64 disks`, `the health budget ran out`, `no answer`). |

#### HostDMI

What the firmware's SMBIOS tables say of the machine, as Linux shows
them in `/sys/class/dmi/id`. Each value is trimmed and at most 256
characters; a value the maker left as a placeholder (`To Be Filled By
O.E.M.`, `Default string`, `Not Specified`, `None`, `System Serial
Number`, `0123456789`, a UUID of all zeros or all Fs) is left out, and
so is the whole of `dmi` when nothing is left.

| Field | Type | Validation | Description |
|---|---|---|---|
| `systemVendor` | string | at most 256 characters | The machine's maker (`sys_vendor`). |
| `systemProduct` | string | at most 256 characters | The machine's model (`product_name`). |
| `systemSerial` | string | at most 256 characters | The machine's serial number (`product_serial`); root only. |
| `systemUUID` | string | at most 256 characters | The machine's UUID, lower-case (`product_uuid`), only in the form Linux writes it (8-4-4-4-12 hex digits); root only. |
| `boardVendor` | string | at most 256 characters | The mainboard's maker (`board_vendor`). |
| `boardProduct` | string | at most 256 characters | The mainboard's model (`board_name`). |
| `boardSerial` | string | at most 256 characters | The mainboard's serial number (`board_serial`); root only. |
| `biosVendor` | string | at most 256 characters | The firmware's maker (`bios_vendor`). |
| `biosVersion` | string | at most 256 characters | The firmware's version (`bios_version`). |
| `biosDate` | string | at most 256 characters | The firmware's release date as the firmware writes it, `09/27/2021` (`bios_date`). |

"Root only": the kernel lets only root read the file, so an inspection
as another user leaves the field out.

#### HostBMC

The server's baseboard management controller (IPMI), as an acquisition
found it. An inspection leaves `bmc` empty.

| Field | Type | Validation | Description |
|---|---|---|---|
| `present` | string | required; `yes`, `no` or `unknown` | `yes` when the firmware lists an IPMI controller (an SMBIOS type 38 entry) or the kernel has an IPMI device (`/dev/ipmi0`, `/dev/ipmi/0`, `/dev/ipmidev/0`); `no` when it lists none and there is no device; `unknown` when that could not be told (no SMBIOS entries to read, or a login user other than root). |
| `mac` | string | at most 17 characters | The controller's own MAC address, lower-case, from `ipmitool lan print`, where the server has an IPMI device and `ipmitool`. |
| `ipv4` | string | at most 15 characters | The controller's own IPv4 address, from `ipmitool lan print`; left out when it is `0.0.0.0`. |

#### HostNIC

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required | The interface's name: `enp35s0`. |
| `mac` | string | | The hardware address, lower-case. |
| `speedMbps` | integer | | The link speed in Mbit/s, where the kernel says (not when the link is down). |

### HostDisks

`status.disks`: what is on the server's disks, for lists and filters
([hosts](hosts.md#what-is-on-the-disks)), and where the decision about
them is ([what happens to a server's
disks](hosts.md#what-happens-to-a-servers-disks)). An inspection, an
acquisition and an `acquire-rescue` write the first part, the host
controller the second.

| Field | Type | Validation | Description |
|---|---|---|---|
| `word` | string | required; `NotLooked`, `HasData`, `CannotTell`, `OldSystem` or `Blank` | The first of these that is true: no look went through, or an install wrote to the disks since, and the look had found them empty; there is something besides a system; something could not be read or recognised; there is only a system; there are no partitions and no file systems, and every place that was read holds zeros. |
| `sentence` | string | at most 256 characters | What is there: the systems, what is beside them, how much is used. Names the server gave stand in double quotes. |
| `count` | integer (int32) | | How many disks the server has. One that the server lists under several names counts once. |
| `size` | integer (int64) | | The size of these disks together, in bytes. |
| `at` | time | | When the look ended that this is from; unset with `NotLooked`. |
| `from` | string | `Running` or `Rescue` | The system the look ran in: the server's own, or the rescue system that meshi started. |
| `shape` | string | 16 hexadecimal digits | The same for servers whose disks look alike. |
| `reason` | string | at most 256 characters | Why the last look failed; empty when it did not. The other fields are then of the look before, if there was one. Where an install wrote to the disks since, and the look had found them empty: `an install wrote to its disks since meshi last looked at them`, if the last look did not fail. |
| `decision` | string | `None`, `Decided`, `Free`, `Changed` or `RunOut` | Where the decision is: none, or one that cannot be read; one that holds; one that holds and lets others use the server; one that a later look does not match; one that ran out. Empty counts as `None`. |
| `way` | string | at most 32 characters | The decision's way, as ump names it: `erase`, `disks` or `keep`. With `keep` the host is `Pending` until the decision is taken back, with the `gate` or without it. |
| `by` | string | at most 256 characters | Who decided. |
| `decidedAt` | time | | When. |
| `gate` | boolean | | The host is `Pending` while condition `DisksFree` is not `True`. An acquisition whose look went through sets it when it ends well on a host of an account with acquisition, and so does an install with the way `keep`, on any host, once it may have written; nothing unsets it. Never set by an `inspect`, by an `acquire` of a host that is acquired or accepted already, for grandfathered hosts, or for hosts acquired before meshi had decisions. |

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
| `action` | string | required | `refresh`, `inspect`, `acquire`, `acquire-rescue`, `accept`, `power-on`, `power-off`, `power-off-hard`, `reboot`, `reset`, `set-rdns`, `install`, `hold`, `release` or `give-back`. |
| `state` | string | required; `Pending`, `Running`, `Succeeded` or `Failed` | Where the operation is. `Pending`: not started, or put back: it waits while the account is paused (but a `hold` or a `release` runs, and an `acquire` meshi asked for by itself ends, `skipped: the account is paused`), and a `refresh`, power or `set-rdns` operation that hit the provider's rate limit (or an `acquire` that had to ask the provider for the hardware) runs again 5 minutes later; the message says which. `Running`: running; an operation of several steps stays `Running` from its first step to its end, between its steps, while a step waits (also for the rate limit) and through its cleanup. `Succeeded`, `Failed`: done; `Failed` also for a request that was cancelled (`cancelled: ...`) or interrupted (`interrupted: ...`, see [the operation annotation](#meshizhurkodeoperation)), and for an operation of several steps that cleaned up. |
| `message` | string | | What happened; the error when it failed. |
| `requestedBy` | string | | Who asked: the name of the person or token that asked through the API (`user:alice`, `user:github-octocat`, `token:admin`, `proxy:alice@example.com` in auth mode `none` behind a proxy that names people, `anonymous` without one), `meshi` for the requests meshi makes by itself, `machine:<namespace>/<name>` for those of the [machine that claimed the host](hosts.md#installing-a-claimed-host), or the note of a request written with kubectl. Of a `give-back`: `spec.giveBack.by`, or `meshi` without one. Hosts operated before this version show the role alone (`admin`). |
| `reason` | string | at most 64 characters | Why meshi asked for a move by itself: `restarted`, for a server that waited in the rescue system, restarted, and is [moved back](hosts.md#when-a-server-that-waits-restarts); `new server`, for [one of those](hosts.md#a-new-server-that-meshi-moves-there-by-itself). Absent for any other operation. |
| `requestedAt` | time | | When it was asked for. |
| `startedAt` | time | | When it started. |
| `finishedAt` | time | | When it finished. |
| `params` | map of strings | at most 16 | The request's parameters, copied when the operation started, so that its cleanup, history and audit have them after the request is gone. Never a secret. |
| `force` | boolean | | The request's `force`, copied when the operation started. |
| `step` | string | at most 64 characters; a lower-case letter, then lower-case letters, digits and `-` | An operation of several steps only: its step, forward or of its cleanup; when it ended, the step it ended at. |
| `stepStartedAt` | time | | An operation of several steps only: when the current step recorded its start, before it did anything. Cleared when the step ends, or when the provider refused it for its rate limit; it stays while the step looks again, so the step's next run resumes it by its rule. A meshi that finds it set after a restart did not see the step end; the step's resume rule says what happens ([the operation annotation](#meshizhurkodeoperation)). |
| `started` | list of strings | at most 32, each at most 64 characters | An operation of several steps only: the forward steps that recorded their start, each once, in order. The action's cleanup reads them. |
| `checkpoint` | string | at most 65536 characters | An operation of several steps only: what the action keeps of its progress, as JSON only it reads; never a secret. Emptied when the operation ends. |
| `progress` | string | at most 1024 characters | An operation of several steps only: the last progress line a step wrote, or why a step waits; never a secret. Emptied when the operation ends: `message` says how it ended. |
| `cleanup` | [OperationCleanup](#operationcleanup) | | An operation of several steps only: its cleanup, once its forward steps ended without success. |

`acquire-rescue`, `install` and `give-back` are the actions of several steps.
`acquire-rescue` has `check`, `arm-rescue`, `shut-down`, `enter-rescue`,
`collect`, `leave-rescue`
and, as its parameter `then` says, `stay` or `boot-back`, with the
cleanup steps `leave-rescue` and `boot-back`, and a deadline of 60 minutes
([hosts](hosts.md#acquiring-through-the-rescue-system)). `install` has
`hold`, `check`, `look`, `enter-provider-rescue`, `load-image`,
`wait-image`, `check-disks`, `take-decision`, `run-installer`,
`boot-from-disks`, `reboot`, `verify` and `look-after`, with the cleanup
steps `leave-rescue`, `boot-back` and `restore-hold`, and a deadline of
90 minutes ([hosts](hosts.md#installing-an-operating-system)). `give-back` has
`check`, `enter-rescue`, `compare`, `unbootable`, `erase`, `collect`,
`leave-rescue`, `stay`, `switch-off` and `end`, of which a try runs those that it needs,
with the cleanup steps `switch-off` and `leave-rescue`, and a deadline of 72
hours ([hosts](hosts.md#giving-a-claimed-host-back)). Every
other action has one step, and no step fields.

#### OperationCleanup

| Field | Type | Validation | Description |
|---|---|---|---|
| `reason` | string | required; `Failed`, `TimedOut`, `Cancelled`, `Archived` or `Interrupted` | Why the forward steps ended: a step failed; a step or the operation ran over its limit; the request was removed or replaced by another; the host was archived; meshi stopped during a step that can neither run again nor check whether it went through. |
| `message` | string | at most 4096 characters | How the forward steps ended. The operation's final message begins with it. |
| `steps` | list of strings | at most 16 | The cleanup's steps, chosen from the operation's record. |
| `startedAt` | time | | When the cleanup started. It may take 30 minutes; a step that fails runs again each minute until then, or every 5 minutes where Hetzner Robot does not take what an `acquire-rescue` sends to start the server or switch it off. Where an `acquire-rescue` had the server shut down and the ISP does not take its start, it may take 6 hours, and runs again every 5 minutes after the first 30; a meshi that was stopped meanwhile goes on for 30 minutes at least. |

### InspectionStatus

`status.inspection`. An acquisition logs in as an inspection does, and
writes it too.

| Field | Type | Description |
|---|---|---|
| `hostKey` | string | The SHA256 fingerprint of the SSH host key that the first inspection with the account's login saw (`SHA256:...`; of a host certificate, the certificate's key, so a renewed certificate is the same server). Later inspections refuse a server that answers with another key. It is the key of the server's own system: the key of a system that runs from memory, as a rescue system does, is not recorded ([host keys](accounts.md#host-keys)). An `acquire-rescue` tells that system from the rescue system by it, and does not change it. An `install` sets it to the new system's key, which its installer reported (of its keys, the one a login is shown: ECDSA where there is one), or clears it where the installer reported none: the next inspection then trusts the first key it is shown. Hosts recorded before meshi pinned a certificate by its key get one `HostKeyMismatch`; clear the field once ([how](accounts.md#host-keys)). |
| `loginHostKey` | string | The fingerprint of the SSH host key that the host's own login (`spec.login`) saw last, but not that of a system that runs from memory. It is kept apart from `hostKey`: the account's password goes to that key, and never to this one. It goes when an inspection with the account's login goes through, and when an `install` sets or clears `hostKey`. |
| `lastInspected` | time | When an inspection or an acquisition's login last went through. |
| `lastError` | string | The error of the last inspection or acquisition's login; empty when it went through. |

### HostAcquisition

`status.acquisition`: what the provider says the server has, how the
last acquisition ended, and who accepted the host without one. It stays
when the account's acquisition is turned off; the condition `Acquired`
says what holds now. [Hosts](hosts.md#acquisition) has the checks and
what to do.

| Field | Type | Validation | Description |
|---|---|---|---|
| `arrival` | string | `Before` or `New` | `Before` when the server was there as a sync first found the account's acquisition on. meshi then logs in to it only when somebody asks for it: it neither acquires it by itself, nor inspects it by itself until somebody has looked at it ([servers that were there before](concepts.md#servers-that-were-there-before)). It stays for as long as the host does. `New` when the server came since, to an account with [`rescue.newServers`](#accountrescuespec), and nothing says that anybody uses it: meshi [moves it into the rescue system](hosts.md#a-new-server-that-meshi-moves-there-by-itself) by itself. It becomes `Before`, for good, as soon as something does. In such an account every other server is `Before`, too. Absent for a server that came later to any other account, for one of an account without acquisition, and for the hosts of an account whose acquisition was on before meshi had the field. |
| `arrivalMessage` | string | at most 512 characters | Why meshi left a server to a person that came while the account had it take new ones. |
| `expected` | [HostHardware](#hosthardware) | | What the provider's catalog or API says the server has: `source`, `memory`, `disks` and `collectedAt` only, never mixed with what a login found. Every `refresh` whose provider knows the hardware writes it. |
| `result` | string | `Acquired`, `RuledOut` or `Failed` | How the last acquisition that ended went. |
| `message` | string | at most 1024 characters | Why. |
| `operationID` | string | at most 64 characters | The ID of its operation request. |
| `via` | string | `running` or `rescue` | Where it read the hardware, or was to: in the system the server runs (`acquire`) or in the ISP's rescue system (`acquire-rescue`, or `acquire` while the server [waits there](hosts.md#a-server-that-waits-in-the-rescue-system)). |
| `by` | string | at most 256 characters | Who asked for it; `meshi` for meshi's own. |
| `at` | time | | When it ended. |
| `checks` | list of [AcquisitionCheck](#acquisitioncheck) | at most 32, one per name | The checks of the last acquisition that logged in. |
| `acquiredAt` | time | | When an acquisition last found the host in order. |
| `failedAt` | time | | When an acquisition last failed; meshi tries again by itself an hour later, but not on a server whose `arrival` is `Before`. |
| `grandfatheredAt` | time | | When the host stayed `Available` as the account's acquisition was turned on. |
| `override` | object | | Who last accepted the host as it is: `by`, `at` (time, required) and `note` (why, at most 256 characters). |

#### AcquisitionCheck

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required; a lower-case letter, then letters and digits, at most 32 characters | What was checked: `diskHealth`, `diskCount` or `memory`. Later releases may add checks. |
| `result` | string | required; `passed`, `failed` or `notChecked` | `notChecked` when the server or the provider did not say enough. A host is ruled out only by a check that failed. |
| `message` | string | at most 1024 characters | What was found and what was expected: `the server has 1 disk, the provider names 2`. |

### HostGiveBackStatus

`status.giveBack`: how the host is [being given
back](hosts.md#giving-a-claimed-host-back), or how that ended.

| Field | Type | Validation | Description |
|---|---|---|---|
| `consumer` | object | required | The object whose claim it is about, as `consumerRef` named it: `namespace`, `name` and `uid`. |
| `state` | string | required; a capital letter, then letters, at most 32 characters | `Stopping`: the cluster's system may still run, or start again. `Erasing`: it cannot start any more, and the disks are being erased. `Waiting`: meshi does nothing with the server now, and `message` says what it waits for; whether the cluster's system has stopped is in `stoppedAt`. `Ended`: the claim is gone. Later releases may add states. |
| `stoppedAt` | time | | Since when it is sure that the cluster's system does not run and does not start by itself: nothing starts from its disks any more, the provider says that the server is off, the last listing that went through does not have the server, or the give-back ended. It is written once. Where the disks are not erased yet, a later try [may start the system again](hosts.md#when-a-give-back-does-not-get-through) for some minutes. |
| `tries` | integer (int32) | 0 or more | How many tries failed. |
| `nextAt` | time | | When meshi tries again, after a try that failed. |
| `done`, `total` | integer (int64) | 0 or more | The bytes of the disks that were erased, and all of them, as the last look at the erase found it. |
| `message` | string | at most 1024 characters | What it waits for, why the last try failed, or how it ended. |

### HostWaiting

`status.waiting`: whether the server waits in the ISP's rescue system,
where an `acquire-rescue` with `then=wait` left it
([hosts](hosts.md#a-server-that-waits-in-the-rescue-system)). It stays
after the server left, and says how it did. The phase depends on it only
where the account requires that its servers wait there: condition
`InRescue` says so then. Do not write it: `address` and `hostKey` say where meshi logs in with
the account's key.

| Field | Type | Validation | Description |
|---|---|---|---|
| `state` | string | required; a capital letter, then letters, at most 32 characters | `Ready`: the rescue system that the server was left in let meshi in when it was last asked. `NoAnswer`: it waited there and answers nothing now, and meshi asks on; or it was not asked since its host was archived or `Missing`. `NotThere`: it left it, or is not ready there; only a person ends this state, or a [move back](hosts.md#when-a-server-that-waits-restarts) of meshi's own, but where nothing except the account's key is missing: the host is `Ready` again once the account has that key again. Later releases may add states. |
| `since` | time | required | Since when the state holds. |
| `message` | string | at most 512 characters | What holds, in a sentence without its full stop. |
| `by` | string | at most 256 characters | Who moved the server there, or took it out: the principal's name, as in `status.lastOperation`; `meshi` where that moved it back after a restart. Empty where nobody asked for it. |
| `operationID` | string | at most 64 characters | The ID of the operation request that did. |
| `runs` | string | a capital letter, then letters, at most 32 characters | Of a server that is `NotThere`: whether it may run a rescue system all the same. `Rescue`: one runs there, as far as meshi knows, either the one that it waited in, which does not let meshi in any more, or one that an operation left it in and that nobody made ready: the ISP's, or ump's after an `install` that [started there](hosts.md#an-install-on-a-server-that-waits) and ended before it wrote. `Unknown`: nobody knows which system runs, and nobody asked for the server's own one; a cleanup does not start it from its disks. `Leaving`: nobody has seen which system runs, but the server is in use, as somebody asked that it start from its disks, or an operation failed on one that had left the rescue system; a cleanup starts it from its disks. Absent: another system runs, or the server is off, as `message` says. Later releases may add values. |
| `address` | string | at most 64 characters | The IPv4 address at which that rescue system answers, on port 22. |
| `hostKey` | string | at most 1024 characters, without control characters | The public SSH host key of that rescue system, as a line of `known_hosts` has it, without the address. A rescue system makes a new one at each start: a server that shows this one was not restarted since. |
| `key` | string | at most 64 characters | The SHA256 fingerprint of the account's key that it lets in as `root`. |
| `readyAt` | time | | When it last let meshi in, to about half an hour: meshi asks every 10 minutes and writes it down less often. Absent for a rescue system that nobody made ready. |
| `readyFrom` | time | | Since when meshi has found it ready there again and again, never more than 30 days apart: when the move began, or the look that found it so first. A decision about the disks that held then holds until 30 days after `readyAt`. |
| `ownKeys` | list of strings | at most 8, each at most 64 characters | The SHA256 fingerprints of the host keys of the system on the server's disks, read without a login right before it was asked to shut down. A server that shows one of them again runs that system. Absent where nothing answered then. |
| `ownLogins` | string | at most 64 characters | Of a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself) that meshi moved by itself: the logins over SSH that the log of that system had then, as their number and a hash. All of them were meshi's own. meshi moves the server back after a restart only while that log has no other login. Absent for any other server, and once somebody else moved it. |
| `clean` | boolean | | How the system on the server's disks ended before the move into the rescue system. `true`: it shut down, and the ISP said that the server was off. `false`: meshi cut it off while it ran. Absent where nobody knows, as of a server that was off before, one that the ISP handed over in the rescue system, or one that showed another host key than its own and did not let meshi in, and once the server left the rescue system or was off since. The move of a server that waits already, or went off there, leaves `ownKeys` as the first one wrote them, unless its own system ran in between; `clean` stays only where the server still shows `hostKey`. An install that keeps the data [starts there](hosts.md#keep-on-waiting) only with `true`; where it finds a file system that the old system did not unmount cleanly, it writes `false`. |
| `wentOff` | boolean | | The server went off in the rescue system, and nobody was seen to start it since. Absent for any other. |
| `returns` | list of times | at most 3 | When meshi began to [move the server back](hosts.md#when-a-server-that-waits-restarts) by itself after a restart, the oldest first, however these moves ended. With three within 24 hours it begins no other. Somebody's own move there empties the list. |

### MeshiHost conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Listed` | `True` | `Listed` | the account's last successful listing had the server |
| `Listed` | `False` | `NotListed` | it did not; the phase is `Missing` |
| `Described` | `True` | `Described` | a `refresh` read the provider's details; the message says what it read |
| `Described` | `False` | `DescribeFailed` | the refresh of a host that was never described failed; the message has the error. A later failed refresh leaves the condition `True` and shows only in `status.lastOperation`. |
| `Inspected` | `True` | `Inspected` | an SSH inspection, or the login of an acquisition, went through; the message sums up the hardware |
| `Inspected` | `False` | `InspectionFailed` | it failed; the message and `status.inspection.lastError` have the error. A [Secret of the host's login](#host-login-secret) that is missing, or is for another login, is one |
| `Inspected` | `False` | `HostKeyMismatch` | the server answered with another SSH host key than the recorded one, or than the one confirmed for the host's own login; meshi offered it neither the key nor the password |
| `Inspected` | `False` | `HostKeyUnknown` | the host has no login of its own, the account has a password only, the host has no recorded host key, and the account's `inspection.passwordToNewHostKey` is off: meshi did not connect |
| `Inspected` | `False` | `LoginRefused` | the server let meshi in by none of its ways: it refused the key, the password or both, or takes none of them. Or it let meshi in with the password and wants that changed before it runs anything. The message says which, and names the ways tried, never the password |
| `Inspected` | `False` | `SecretNotAllowed` | the account's `inspection.sshKeyRef` or `inspection.passwordRef` names a Secret meshi writes for itself, or `inspection.passwordRef` names a Secret that an account of the namespace uses as its credentials (`credentialsRef`), whose password meshi does not send over SSH; or one of them names a Secret that meshi made for a host. Also when `<host>-login` is one meshi writes for itself |
| `Acquired` | `True` | `NotRequired` | the account's acquisition is off |
| `Acquired` | `True` | `Grandfathered` | the host was `Available` when the account's acquisition was turned on; the message adds `ruled out before: ...` when an earlier acquisition ruled it out |
| `Acquired` | `True` | `Acquired` | an acquisition logged in and no check failed; the message says what could not be checked |
| `Acquired` | `True` | `Overridden` | a person accepted the host (`accept`); the message has who and the note |
| `Acquired` | `False` | `Waiting` | no acquisition has ended yet; the message says what the host waits for |
| `Acquired` | `False` | `InProgress` | an `acquire` or an `acquire-rescue` runs |
| `Acquired` | `False` | `Failed` | the last `acquire` or `acquire-rescue` ended before it could say anything of the server: an error, its time limit, an interruption, a cancel. The message is the operation's |
| `Acquired` | `False` | `RuledOut` | the last `acquire` or `acquire-rescue` found something wrong; the message names what was found and what was expected |
| `InRescue` | `True` | `Ready` | the server waits in the rescue system, and let meshi in when meshi last looked |
| `InRescue` | `False` | `Moving` | an `acquire-rescue` that leaves the server there is under way (`it is on its way to the rescue system`), or asked for (`a move to the rescue system is asked for, and waits for its turn`). Of a server that meshi [moves back](hosts.md#when-a-server-that-waits-restarts): `it restarted, and its own system ran again: meshi moves it back to the rescue system`, or `it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn`. Of a [new one](hosts.md#a-new-server-that-meshi-moves-there-by-itself): `a new server: meshi moves it there by itself, and the move waits for its turn`, or `a new server: meshi restarts it into the rescue system` |
| `InRescue` | `False` | `NoAnswer` | it waited there, and nothing answers now: `nothing answers there: it may be off, or out of meshi's reach` |
| `InRescue` | `False` | `NotThere` | it does not wait there: `nobody moved it to the rescue system yet`, `a new server: meshi moves it there by itself`, `a new server that meshi left to a person: there is more on its disks than a fresh system`, `the last move to the rescue system did not go through: the host's history says why`, or the message of [`status.waiting`](#hostwaiting), such as `it restarted: its own system runs again; meshi does not move it back: its host was in maintenance`; or it has no IPv4 address and cannot |
| `DisksFree` | `True` | `Blank` | the disks look empty, and nobody decided: `its disks look empty` |
| `DisksFree` | `True` | `Freed` | a person decided that the disks may be erased, by others too: `anna said on 17 Dec that its disks may be erased` |
| `DisksFree` | `True` | `Policy` | the account's rule for [new servers](hosts.md#a-new-server-that-meshi-moves-there-by-itself) decided that, and the server still is one: `free by the account's rule for new servers: what the last look found may be erased` |
| `DisksFree` | `False` | `Undecided` | there is something on the disks and nobody decided (`there is something on its disks: decide what happens to it`), or the decision cannot be read, with why |
| `DisksFree` | `False` | `Decided` | a person decided for an installation of their own: `decided by anna: ready to install` |
| `DisksFree` | `False` | `KeepsData` | a person decided for an installation of their own that keeps data on a disk it writes to ([keeping the data](hosts.md#keeping-the-data)): `its data is to be kept: it can be installed, not claimed`. Of a server in the rescue system the message says whether [an install can start there](hosts.md#keep-on-waiting): `...: it can be installed from the rescue system that it waits in, not claimed`, or `..., and an install cannot start in the rescue system: ...` with why, and what to do |
| `DisksFree` | `False` | `Changed` | a look since the decision found something it does not cover: `the disks changed since anna decided: data/mail (40 GB) is new`; or an install with the decision went through, which keeps the data or was [a cluster's](hosts.md#installing-a-claimed-host): `ax41-05 was installed with this decision already: look at it and decide again` |
| `DisksFree` | `False` | `RunOut` | the decision loses something known and is older than 30 days: `the decision is older than 30 days`. Not while meshi sees the server ready in the rescue system, nor for 30 days after it last did ([when a decision holds](hosts.md#when-a-decision-holds)) |
| `DisksFree` | `Unknown` | `NotLooked` | meshi has not read the disks: `meshi has not read its disks`; or an install wrote to the disks since, and the look had found them empty: `an install wrote to its disks since meshi last looked at them` |
| `Deleting` | `True` | `Claimed` | the host is being deleted, and [stays while it is claimed](hosts.md#when-the-host-or-its-account-is-deleted): `it goes once its server was given back: order that in spec.giveBack`, or, once that is ordered, `..., which status.giveBack tells of` |
| `ConsumerFound` | `False` | `ConsumerGone` | the host is claimed for a `MeshiMachine` of a [listed namespace](cluster-api.md#list-a-namespace) that is gone, or that no `Machine` owns any more: `its machine clusters/first-abc is gone, and nothing was erased: the server may still run it`, with the command that gives the host back. Also where the host was installed for a machine that is gone and another one has its name ([troubleshooting](troubleshooting.md#a-host-is-claimed-for-an-earlier-machine)) |
| `ConsumerFound` | `False` | `ConsumerElsewhere` | that `MeshiMachine` has another host: the one in its `status.hostRef`, or the one with the server of its provider ID |

A condition appears once it applies: a host that was never inspected
has no `Inspected` condition. `Acquired` appears with the first sync
that lists the host; a host without it counts as one whose account's
acquisition is off. `InRescue` is only on the hosts of an account that
requires it (`spec.acquisition.rescue.required`), and goes when the account
does not any more. `Deleting` is only on a deleted host that is claimed.
`DisksFree` is on every host that the host
controller has written since this version, `NotLooked` until a look or a
decision; it writes it again after every look, every change of the
decision, when the `MeshiHostDisks` is deleted, and when the decision
runs out. `ConsumerFound` is there only while it is `False`: meshi looks once a
minute, and takes it away once the machine is there, the host is being given back,
the claim has ended, or the namespace is not listed any more. Nothing is done to the
server for it
([troubleshooting](troubleshooting.md#a-claimed-host-says-that-its-machine-is-gone)).

### Phase

`status.phase` is computed from the spec and the conditions, the first
that applies:

| Phase | When |
|---|---|
| `Archived` | `spec.archive` is set |
| `Missing` | condition `Listed` is `False` |
| `Claimed` | `spec.consumerRef` is set |
| `Held` | `spec.hold` is set |
| `Maintenance` | `spec.maintenance` is `true` |
| `Pending` | `status.detailsUpdated` is unset: the details were never read; or condition `Acquired` is `False`; or condition `DisksFree` is not `True` and `status.disks.gate` is set, or the decision keeps the server's data (`status.disks.way` is `keep`, or the reason is `KeepsData`). On a host with the condition `InRescue`, in place of this about the disks: that condition is not `True`, or the reason of `DisksFree` is none of `Blank`, `Freed`, `Decided` and `KeepsData`, or it is `KeepsData` with the way `keep` and `status.waiting.clean` is not `true` |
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
| SERVER | `status.provider.serverName` | always |
| ACCOUNT | `spec.accountRef.name` | always |
| IPV4 | `status.addresses.ipv4` | always |
| PRODUCT | `status.provider.product` | always |
| LOCATION | `status.provider.location` | always |
| CORES | `status.hardware.cpu.cores` | always |
| MEMORY | `status.hardware.memory` | always |
| POWER | `status.power` | always |
| PHASE | `status.phase` | always |
| TYPE | `status.provider.type` | with `-o wide` |
| RESCUE | `status.waiting.state` | with `-o wide` |
| AGE | `metadata.creationTimestamp` | always |

[Hosts](hosts.md#listing-hosts) shows the table. kubectl always puts
NAME first, so the server's name comes right after it.

### MeshiHost selectable fields

Field selectors take a host's server name, besides `metadata.name` and
`metadata.namespace`, which every kind has:

| Field | Example |
|---|---|
| `status.provider.serverName` | `kubectl get mhost --field-selector status.provider.serverName=fsn-worker-01` |

The match is exact and case-sensitive, and a name may match several
hosts: server names repeat across accounts. A field the table does not
name is refused (`field label not supported`).

## MeshiHostDisks

What meshi saw on the disks of a host's server, when it last looked
([hosts](hosts.md#what-is-on-the-disks)), and what a person decided
about them ([what happens to a server's
disks](hosts.md#what-happens-to-a-servers-disks)). The object has the
host's name and belongs to it. The host controller makes it with the
first look that goes through, writes its status, and deletes it once its
host is gone; an archived host keeps it. The API makes it for a
decision without a look.

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiHostDisks
metadata:
  name: robot-main-2345678
  namespace: default
  # ownerReferences: the MeshiHost robot-main-2345678
spec:
  decision:
    text: '{"format":1,"way":"erase","allow":"listed", ...}'
    hash: 5a0c4e4bb7a1e0f1c1f3b0a9d6c2e8f7a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9
    survey: 87e97baee0f9b94efbb36520b518d7a6f19088c950f1b7b5cc0dcbf544cead00
    free: false
    source: Person
    by: user:anna
    at: "2026-12-17T19:12:00Z"
    expires: "2027-01-16T19:12:00Z"
    note: for the new shop
status:
  survey:
    format: 1
    at: "2026-12-17T08:14:09Z"
    from: Running
    operationID: 6f1c0f3e9b2a4d1e
    hash: 87e97baee0f9b94efbb36520b518d7a6f19088c950f1b7b5cc0dcbf544cead00
    text: '{"format":1,"from":"running","root":true, ...}'
  lastCheck:
    operationID: 6f1c0f3e9b2a4d1e
    at: "2026-12-17T08:14:09Z"
    result: Same
    survey: 87e97baee0f9b94efbb36520b518d7a6f19088c950f1b7b5cc0dcbf544cead00
```

### MeshiHostDisks spec

| Field | Type | Description |
|---|---|---|
| `decision` | [DiskDecision](#diskdecision) | What may happen to the disks; absent while nobody decided. The API writes it for a person with the right to install. meshi writes one by itself in two cases: for an install that a person asked for on a server whose disks look empty (blank disks only, `source` `Person`, `by` who asked), and, where nobody decided, for a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself) with nothing but a fresh system on its disks (`source` `Policy`, `by` `meshi`). It takes away the one an install used once it looked at the new system, and that of a new server once it is none any more. |

#### DiskDecision

What a person, or an account's rule, decided: ump's decision, a list of what may be lost and
what must stay. It starts nothing. The typed name and the rule for
`free` are the API's: whoever writes the object directly can allow the
loss of anything ([security](security.md#deciding-about-the-disks)).

| Field | Type | Validation | Description |
|---|---|---|---|
| `text` | string | required; 1 to 65536 characters | ump's decision as JSON (`pkg/disks`' `Decision`); its fields are ump's. One meshi cannot read counts as none. |
| `hash` | string | required; 64 hexadecimal digits | ump's hash of the decision: the API takes one only when it is the one the person saw. |
| `survey` | string | 64 hexadecimal digits | The hash of the survey it was made from; absent for a decision without a look. |
| `free` | boolean | | Others, and later clusters, may use the server without another question: condition `DisksFree` is `True` while the decision holds. The API refuses it for a decision that leaves data on a disk it writes to. |
| `source` | string | required; `Person`, `Same`, `Policy` or `Release` | Who or what decided: a person; a person, the same as for another server (`like`); the account's rule (`policy`); a release with `disks` `free`. meshi writes `Person`, `Policy` and `Release` today. |
| `like` | string | at most 253 characters; only with `Same` | The host whose decision this one is the same as. |
| `policy` | string | at most 64 characters; only with `Policy` | The id of the account's rule that decided: `newServers`. Such a decision counts only while `status.acquisition.arrival` of the host is `New`, and for an install only while the server waits in the rescue system. |
| `by` | string | at most 256 characters | Who decided: the principal's name (`user:anna`), `meshi` for the rule, `machine:clusters/first-abc` where the [install for a cluster](hosts.md#installing-a-claimed-host) wrote it, for empty disks, or took over the rule's. That one still holds for an install only while the server is in the rescue system. |
| `at` | time | required | When. |
| `expires` | time | | When it runs out: 30 days after `at` where something known is lost (ump's `Loses`); absent otherwise. While meshi sees the server [ready in the rescue system](hosts.md#a-server-that-waits-in-the-rescue-system) it does not run out, and after that not before 30 days have gone since it last did (`readyAt`, while `status.waiting` of the host has it); but a decision that has run out stays so. |
| `note` | string | at most 256 characters, no control characters | Why, in the words of whoever decided. Everybody who reads the inventory reads it. |
| `usedBy` | string | at most 64 characters | The install that took the decision to write to the disks with it ([installing an operating system](hosts.md#installing-an-operating-system)). While that install runs, the API neither changes the decision nor takes it back; after an install that failed while writing, a retry counts it again. The host controller writes it. |

### MeshiHostDisks status

| Field | Type | Description |
|---|---|---|
| `survey` | [DiskSurvey](#disksurvey) | What the last look found that went through. A look that failed leaves it, unless the hardware it read beside it is another machine's: then it is taken away. |
| `lastCheck` | [DiskCheck](#diskcheck) | The last look compared with the decision, or, without one, with the look before it. |
| `written` | [DisksWritten](#diskswritten) | What the install that took the decision may write to, as ump found it in its rescue system: what a retry of a half-written install counts as its own. It goes with the decision once the install looked afterwards, and with an install that ended before its installer began. Without disks where the database lost its last changes with them. |
| `afterwards` | [DisksAfterwards](#disksafterwards) | The last look after an install: whether what was to stay is there. |
| `claimed` | [DisksClaimed](#disksclaimed) | What the cluster that claimed the host took with its installs. The host controller writes it before an [install for the cluster](hosts.md#installing-a-claimed-host) writes anything. No install takes it away; the end of the [give-back](hosts.md#giving-a-claimed-host-back) does, and an install for another machine replaces it. It stays where somebody takes the claim away by hand. Absent while no such install came that far. |

#### DiskSurvey

| Field | Type | Validation | Description |
|---|---|---|---|
| `format` | integer (int32) | required | The form of `text`: ump's. A meshi that does not know the form takes the disks as not looked at. |
| `at` | time | required | When the look ended. |
| `from` | string | required; `Running` or `Rescue` | The system the look ran in. |
| `operationID` | string | at most 256 characters | The operation that looked. |
| `hash` | string | required; 64 hexadecimal digits | ump's checksum of what is on the disks. Two looks from the same kind of system have the same when nothing came, went or moved. |
| `text` | string | required; at most 262144 characters | What was found: the JSON of ump's `pkg/disks`, whose fields are ump's. The [API](api.md#what-is-on-the-disks) gives it in meshi's form. It names volumes, labels, mount points, systems and well-known folders, as the server told them, and after an `inspect` with `folders` the 64 largest folders up to two levels deep on each system's root, home folders among them; print it as JSON. |

#### DiskCheck

| Field | Type | Validation | Description |
|---|---|---|---|
| `operationID` | string | at most 256 characters | The operation that looked. |
| `at` | time | required | When. |
| `result` | string | required; `Same`, `Different` or `Refused` | The look shows nothing the decision does not cover; it shows something; the check could not be made. |
| `decision` | string | 64 hexadecimal digits | The hash of the decision that was checked; absent when the look was compared with the one before it. |
| `survey` | string | 64 hexadecimal digits | The hash of the look's survey. |
| `differences` | list of strings | at most 32, of at most 256 characters | What the decision does not cover, in ump's words (`data/mail (40 GB) is new. It would be lost`). |
| `plan` | string | at most 131072 characters | With the way `keep`, what ump's installer said it would write, as JSON: what it formats, what stays, and where that is mounted. Its fields are ump's; it names folders of the old system. The API shows it only to people with `hosts.install`. |

#### DisksWritten

| Field | Type | Validation | Description |
|---|---|---|---|
| `operationID` | string | required; at most 64 characters | The install. |
| `at` | time | required | When it took the decision. |
| `disks` | list of [WrittenDisk](#writtendisk) | required; at most 64 | The disks it writes to. |
| `tables` | list of strings | at most 64, of at most 36 characters | The GUIDs of the partition tables it makes. |
| `places` | list of objects | at most 256 | With the way `keep`, the partitions and volumes it formats, by their identities (`kind` and `value`, as for a disk): a retry knows the old root by them once it is formatted. |
| `run` | string | at most 16384 characters | With the way `keep`, how far the install came that wrote and did not go through, as JSON: ump's checkpoint (`rescue`), the hash of what was to be installed (`spec`), the new system's administrator (`admin`) and the fingerprints of the rescue systems that later attempts left the server in (`keys`). A retry goes on from it while the server still runs the same rescue system, and knows the server by its host keys. It holds no secret. |

#### WrittenDisk

| Field | Type | Validation | Description |
|---|---|---|---|
| `key` | string | required; at most 64 characters | The disk's key in the look the decision was made from: of the disk there with an identity in common, else of the only one of the same size and use; empty where neither tells. |
| `ids` | list of objects | at most 16 | Its identities, each a `kind` (at most 32 characters) and a `value` (at most 256): serial numbers, WWIDs, as ump names them. |
| `table` | string | at most 36 characters | The GUID of its partition table before. |
| `model` | string | at most 256 characters | The disk's model. |
| `size` | integer (int64) | required | Its size in bytes. |
| `use` | string | required; at most 16 characters | `system` or `erase`; empty in `claimed` for a disk that the installs left alone. |

#### DisksClaimed

| Field | Type | Validation | Description |
|---|---|---|---|
| `consumer` | object | required | The machine, as `consumerRef` of the host named it: `namespace`, `name` and `uid`. It is known again by the first two: the UID is another one after a restore. |
| `operationID` | string | required; at most 64 characters | Its last install that came this far. |
| `at` | time | required | When that was. |
| `disks` | list of [WrittenDisk](#writtendisk) | required; at most 64 | All of the server's own disks that its installs found, also those that they left alone. No volumes of the provider, no USB disks and no read-only ones. |
| `tables` | list of strings | at most 256, of at most 36 characters | The GUIDs of the partition tables that its installs made. A give-back knows the cluster's system by them ([what is erased](hosts.md#what-is-erased)). |
| `erase` | string | at most 16384 characters | Once a give-back began to erase these disks: ump's record of it, as text, with the places that held data and how far it came. The erase goes on from it after a restart of the server, and in the next try. It holds nothing that was on the disks. |

#### DisksAfterwards

| Field | Type | Validation | Description |
|---|---|---|---|
| `operationID` | string | required; at most 64 characters | The install. |
| `at` | time | required | When. |
| `result` | string | required; `Passed`, `Failed` or `NotLooked` | Everything that was to stay is there, and with the way `keep` mounted where the decision says; something is not there, or not mounted; nobody could look. |
| `missing` | list of strings | at most 32, of at most 256 characters | What was to stay and is not there, in ump's words. |

### MeshiHostDisks printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| LOOKED | `status.survey.at` | always |
| FROM | `status.survey.from` | always |
| DECIDED | `spec.decision.at` | always |
| AGE | `metadata.creationTimestamp` | always |

## MeshiOSProfile

An OS profile of your own: what a server becomes when its system is
installed ([OS profiles](profiles.md)). meshi checks it and installs
it with the action `install`. The object's name is the profile's name. The profiles ump
publishes are not objects.

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiOSProfile
metadata:
  name: web
  namespace: default
spec:
  yaml: |
    description: Debian 13 for the web servers
    os: debian-13
    disks: lvm-linear
    users: [ump]
    userdata: [debian]
    firewall: {policy: drop, allow: [icmp, ssh, tcp/80, tcp/443]}
status:
  observedGeneration: 1
  os: debian-13
  family: image
  archs: [amd64, arm64]
  description: Debian 13 for the web servers
  # conditions: Valid, see below
```

### MeshiOSProfile spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `yaml` | string | | required; 1–65536 characters, and at most 65536 bytes (the API refuses more; stored with kubectl it is `Invalid`) | One ump profile, in [ump's format](https://ump.zhurko.de/docs/profiles/). Its own `name` is left out or equals the object's. No secrets: whoever reads the object reads it whole. |

The CRD checks the length only. What ump makes of the text is in the
condition `Valid`; the API refuses what is plainly wrong before it
writes ([API](api.md#os-profiles)).

### MeshiOSProfile status

Written by the profile controller, for display only.

| Field | Type | Description |
|---|---|---|
| `observedGeneration` | integer (int64) | The generation of the spec the last check read. |
| `conditions` | list of [conditions](#conditions) | `Valid`, below. |
| `os` | string | The profile's operating system, such as `debian-13`, at most 256 characters of it. |
| `family` | string | The kind of system: `image`, `nixos`, `freebsd` or `talos`. |
| `archs` | list of strings | The architectures the storage's list names for the system (`amd64`, `arm64`), at most 16; none when it names none or could not be read. |
| `description` | string | The first line of the profile's description, at most 256 characters. |

### MeshiOSProfile conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Valid` | `True` | `Valid` | ump takes the profile, with the named entries of the storage |
| `Valid` | `False` | `Invalid` | ump does not take it: the text is no profile, a field or a value is wrong, the storage lacks an entry it names, a user has no key or a key reference that means nothing in meshi, the name cannot name a profile, or the text is beyond meshi's [limits](profiles.md#limits). The message is ump's or meshi's, at most 1024 characters |
| `Valid` | `Unknown` | `StorageUnavailable` | the profile names entries of the storage, and the storage could not be read (the message has its error), or its files of named entries have something this meshi's ump does not know (the message names it) |

meshi checks a profile when its spec changes and every hour, since the
storage's entries may change; while `Valid` is `Unknown`, every minute.

### MeshiOSProfile printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| OS | `status.os` | always |
| VALID | the status of condition `Valid` | always |
| AGE | `metadata.creationTimestamp` | always |

```console
$ kubectl get mosp
NAME   OS          VALID   AGE
web    debian-13   True    3d
```

## MeshiCluster

The infrastructure of a `Cluster` of Cluster API whose machines are hosts of
the inventory ([clusters on your
servers](cluster-api.md#7-clusters-on-your-servers)). You write it, and
the `Cluster` names it in `spec.infrastructureRef`. meshi looks at it only in
a [listed namespace](cluster-api.md#list-a-namespace).

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: first
  namespace: clusters
spec:
  controlPlaneEndpoint:
    host: first.k8s.example.com
    port: 6443
  failureDomains: [fsn1-dc14, hel1-dc2]
status:
  initialization:
    provisioned: true
  failureDomains:
  - name: fsn1-dc14
    controlPlane: true
  - name: hel1-dc2
    controlPlane: true
  # conditions: Ready and Paused, see below
```

### MeshiCluster spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `controlPlaneEndpoint` | object | | | Where the cluster's API server answers. You give it; meshi makes none. It may be on the `Cluster` (`spec.controlPlaneEndpoint`) instead, and may change. |
| `controlPlaneEndpoint.host` | string | | required; 1–253 characters | A DNS name or an address. |
| `controlPlaneEndpoint.port` | integer | | required; 1–65535 | The port there. |
| `failureDomains` | list of strings | | at most 32, no two equal; each a label value of 1–63 characters | The locations that the control plane is spread over, as the hosts' label `meshi.zhurko.de/location` names them. meshi does not take them from the inventory: a new server elsewhere must not change where a control plane goes. |

### MeshiCluster status

| Field | Type | Description |
|---|---|---|
| `initialization.provisioned` | boolean | `true` once the endpoint is known. It stays so, also when the endpoint is taken away again. |
| `failureDomains` | list of `{name, controlPlane}` | Those of the spec, for Cluster API; `controlPlane` is always `true`. |
| `conditions` | list of [conditions](#conditions) | `Ready` and `Paused`, below. |

meshi leaves a `MeshiCluster` with the annotation `cluster.x-k8s.io/managed-by`
alone: another program answers for its status.

### MeshiCluster conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `Ready` | `True` | `EndpointKnown` | the endpoint is on this object or on its `Cluster`; a `MeshiCluster` needs nothing else |
| `Ready` | `False` | `NoEndpoint` | nobody gave one |
| `Ready` | `False` | `WaitingForCluster` | no `Cluster` owns it yet |
| `Paused` | `True` | `Paused` | the `Cluster` has `spec.paused`, or the object the annotation `cluster.x-k8s.io/paused`; meshi writes nothing else to the object |
| `Paused` | `False` | `NotPaused` | else |

### MeshiCluster printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| CLUSTER | the label `cluster.x-k8s.io/cluster-name` | always |
| ENDPOINT | `spec.controlPlaneEndpoint.host` | always |
| READY | the status of condition `Ready` | always |
| AGE | `metadata.creationTimestamp` | always |

## MeshiMachineTemplate

What Cluster API makes a cluster's `MeshiMachine`s from: a control plane or a
`MachineDeployment` names it.

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachineTemplate
metadata:
  name: first-workers
  namespace: clusters
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: worker
      osProfile:
        name: talos-1.15
```

| Field | Type | Validation | Description |
|---|---|---|---|
| `spec.template.metadata` | object | | `labels` and `annotations` that the `MeshiMachine`s get besides those of Cluster API. |
| `spec.template.spec` | object | required; immutable | The [spec of the `MeshiMachine`s](#meshimachine-spec), without `providerID`. For another one make a new template, and name that where the old one is named. |

It has no status. `kubectl get mmtemplate` shows its name, the OS profile
(PROFILE) and its age.

## MeshiMachine

The infrastructure of a `Machine` of Cluster API: a host of the inventory.
Cluster API makes it from a `MeshiMachineTemplate`. meshi [claims a host for it,
has it installed, and orders it
back](cluster-api.md#7-clusters-on-your-servers) as its `Machine` is deleted. The
name has at most 63 characters, as it can become the server's.

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachine
metadata:
  name: first-workers-rhgnw-llcrv
  namespace: clusters
  annotations:
    clusterctl.cluster.x-k8s.io/block-move: "true"
  finalizers:
  - meshi.zhurko.de/machine
spec:
  hostSelector:
    matchLabels:
      role: worker
  osProfile:
    name: talos-1.15
    source: published
  networkFromConfig: false
  disksOnReturn: Erase
  providerID: meshi://hetzner-robot/2345679
status:
  initialization:
    provisioned: true
  hostRef:
    namespace: default
    name: robot-main-2345679
  addresses:
  - type: ExternalIP
    address: 192.0.2.18
  failureDomain: fsn1-dc14
  install:
    operationID: machine-4f1c2d3e-5a6b-4c7d-8e9f-0a1b2c3d4e5f-1
    attempts: 1
  # conditions: HostClaimed, Installed, Ready and Paused, see below
```

The annotation has [`clusterctl move`](cluster-api.md#pause-move-and-restore) refuse
the cluster. meshi writes it and the
[finalizer](#owner-references-and-finalizers) before anything else.

### MeshiMachine spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `hostSelector` | label selector | | required, not empty; `In` and `NotIn` with values, `Exists` and `DoesNotExist` without; immutable | Which hosts of the inventory may become the machine, by their [labels](#system-labels). An empty one would take any. |
| `osProfile.name` | string | | required; 1–253 characters; immutable | What the server is installed with: a Talos [profile](profiles.md). |
| `osProfile.source` | string | `published` | `published` or `own`; immutable | `own` is a [`MeshiOSProfile`](#meshiosprofile) in the inventory's namespace, not in the cluster's. |
| `networkFromConfig` | boolean | `false` | immutable | The network in the machine configuration is right as it is, also where it does not name the server's address: as [for an install](#meshizhurkodeoperation). |
| `disksOnReturn` | string | `Erase` | `Erase` or `Keep` | What happens to the server's disks when the machine goes: the `disks` of the [order](#hostgiveback) that meshi writes then. |
| `providerID` | string | | 1–512 characters; immutable once set | The name under which Cluster API finds the machine's node, `meshi://<provider>/<server ID>`. meshi writes it once the server runs: leave it out. A machine that somebody else gave one gets no host. |

### MeshiMachine status

| Field | Type | Description |
|---|---|---|
| `initialization.provisioned` | boolean | `true` once Talos runs on the server. It stays so, whatever becomes of the server. |
| `hostRef` | `{namespace, name}` | The machine's host. It is written right after the claim and stays for good; `HostClaimed` says whether the claim still stands. |
| `addresses` | list of `{type, address}` | One, of the type `ExternalIP`: the server's main IPv4 address, or its IPv6 one where it has no other. |
| `failureDomain` | string | The server's location, as the host's label `meshi.zhurko.de/location` names it. |
| `install.operationID` | string | The [operation](#operationstatus) on the host that is the last attempt to install it: `machine-`, the UID of this object, and the number of the attempt. |
| `install.attempts` | integer | That number, from 1 to 3. |
| `install.retryAt` | time | When the next attempt is made, after one that failed. |
| `conditions` | list of [conditions](#conditions) | `HostClaimed`, `Installed`, `Ready` and `Paused`, below. |

Cluster API reads `spec.providerID`, `initialization`, `addresses`, `failureDomain` and
the condition `Ready`, and copies them to the `Machine` each time it looks. meshi does not
change the first four on a machine that runs.

### MeshiMachine conditions

`HostClaimed` says whether the machine has a host, and `Installed` how far the install
is; it is there once the machine has a host. `Ready` has the reason and the message of
whatever is missing. They name the host and the operation. No message has a value of
the machine configuration, or what the host says of its server.

`HostClaimed` and `Ready`, until a host is claimed:

| Status | Reason | When |
|---|---|---|
| `False` | `WaitingForCluster` | no `Machine` owns it, it does not have the label of its `Cluster`, or the `Cluster`'s infrastructure is not provisioned |
| `False` | `WaitingForBootstrapData` | the `Machine` names no Secret with the machine configuration, that Secret is not there, or meshi may not read it, which the message says |
| `False` | `WaitingForControlPlane` | it is a worker, and the cluster's control plane has not answered yet |
| `False` | `WrongConfig` | the machine configuration cannot be installed: ump does not take it with the profile, it is for a worker where a control plane is wanted or the other way round, or its host name is not one or has a dot. The message has keys and line numbers |
| `False` | `WrongProfile` | the profile is not there, is not for Talos, ump does not take it, or ump's storage cannot install it: it does not have that version of Talos, or its installer is too old. What is wrong with a `MeshiOSProfile` its own condition `Valid` says, and not this message |
| `False` | `WaitingForStorage` | ump's storage, which has the published profiles, cannot be read |
| `False` | `ForeignProviderID` | `spec.providerID` is set, and meshi did not do it |
| `False` | `NoHost` | no host fits and is free. The message counts why: [a machine of a cluster waits for a host](troubleshooting.md#a-machine-of-a-cluster-waits-for-a-host) |
| `False` | `EarlierMachine` | a host is claimed for another object of this name: it is being given back, its install still runs, or it was installed for that one and only a person knows whether this machine is the same one. Or the machine came back from a backup, and the account of its host was not synced yet. The message says which ([troubleshooting](troubleshooting.md#a-host-is-claimed-for-an-earlier-machine)) |

`HostClaimed` after that:

| Status | Reason | When |
|---|---|---|
| `True` | `Claimed` | the host in the message is this machine's |
| `False` | `HostDeleted` | its host is not in the inventory any more; or the host object was made anew, and something that the message names has to end before meshi claims it again, such as a hold |
| `False` | `GivingBack` | the host with the server of its `spec.providerID` was being given back before this object came, as after the restore of an older backup. The machine is not reported, and takes no other host: delete its `Machine` |
| `False` | `NotClaimed` | its server is there, and not claimed for it any more. It stays so: meshi never claims that server for it again, unless a person [writes the claim](troubleshooting.md#after-a-restore) |

`Installed`, and `Ready` with it while it is `False`:

| Status | Reason | When |
|---|---|---|
| `False` | `Installing` | an install waits, runs, or failed and is tried again at the time in the message |
| `False` | `HostRefuses` | something about the host keeps meshi from installing it, which the message says: it is in maintenance, its account is paused, or no decision about its disks holds any more, for example. No attempt is counted |
| `False` | `GaveUp` | three installs failed |
| `False` | `GivingBack`, `HostDeleted`, `NotClaimed` | the host went before the install was through |
| `False` | `WaitingForCluster`, `WaitingForBootstrapData`, `WaitingForControlPlane`, `WrongConfig`, `WrongProfile`, `WaitingForStorage`, `ForeignProviderID` | as above: all of it has to be right before each attempt |
| `True` | `Installed` | Talos runs there, and answered with a certificate of the cluster |

`Ready` of a machine whose server was installed:

| Status | Reason | When |
|---|---|---|
| `True` | `Installed` | nothing is wrong that meshi sees |
| `False` | `ServerMissing` | the account does not list the server any more |
| `False` | `HostDeleted` | its host is being deleted, or not in the inventory any more |
| `False` | `NotClaimed` | its host is not claimed for it any more |
| `False` | `GivingBack` | its host is being given back, as a person ordered, while the machine is not being deleted; or the host went from the inventory during that |
| `False` | `ForeignProviderID` | somebody wrote another provider ID while the server was being installed |
| `False` | `CRDDeleted` | its `Cluster` or its `Machine` is being deleted with a CRD of Cluster API, as below; the server runs on. It stays so until the host is given back, whatever else becomes of it: `HostClaimed` says where the host is gone |

`Ready` of a `MeshiMachine` that is being deleted and still has a host:

| Status | Reason | When |
|---|---|---|
| `False` | `GivingBack` | the host is being given back; the object goes once the cluster's system was stopped |
| `False` | `MachineNotDeleted` | its `Machine` is not being deleted, or Cluster API still waits for something else than the server |
| `False` | `MachineGone` | its `Machine` or its `Cluster` is gone, or its `Machine` is being deleted and nothing that owns that is there any more, also where it goes along with an owner of which that is so, or with a control plane whose `Cluster` stays or goes only with the namespace; or meshi may not read what owns it, or the namespace. The message has the command that gives the host back |
| `False` | `NamespaceDeleted` | its namespace is being deleted, and its `Machine`, its `Cluster` or an owner between them was not before that, by a second at least; or one of them was deleted before the namespace was made, as somebody forced an earlier one of that name away. The message has the command that gives the host back |
| `False` | `CRDDeleted` | the CRD of its `Cluster`, its `Machine` or what owns that is being deleted, or is gone, and with it every object of the kind; also where the CRD is there again since. The message names the CRDs, and has the command that gives the host back |

Without a host, `Ready` and `HostClaimed` of one that is being deleted have the reasons
above: `HostDeleted`, `NotClaimed`, `ForeignProviderID` or `EarlierMachine`, and the message
says when a person may remove the finalizer.

`Paused` is as for a [`MeshiCluster`](#meshicluster-conditions).

meshi looks again when something of the cluster or of a host changes, and
once a minute at what nothing tells it of: the Secret, ump's storage and
the decisions about disks.

### MeshiMachine printer columns

| Column | Field | Shown |
|---|---|---|
| NAME | `metadata.name` | always |
| CLUSTER | the label `cluster.x-k8s.io/cluster-name` | always |
| HOST | `status.hostRef.name` | always |
| PROVIDER ID | `spec.providerID` | always |
| READY | the status of condition `Ready` | always |
| AGE | `metadata.creationTimestamp` | always |

## MeshiUser

A person who signs in to meshi: a local user, whose password and TOTP
seed meshi keeps in a Secret, or an identity provider's user, made at
the first sign-in that a role binding allows. A user holds no role by
itself; [role bindings](#meshirolebinding) give roles.

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiUser
metadata:
  name: alice
  namespace: meshi-system
  finalizers:
  - auth.meshi.zhurko.de/credentials
spec:
  type: Local
  displayName: Alice Example
  email: alice@example.com
  disabled: false
status:
  state: Active
  access: user-admin(*), admin(*)
  lastSignIn:
    time: "2026-12-12T09:14:03Z"
    method: local
    address: 203.0.113.7
  password:
    changedAt: "2026-12-01T10:02:11Z"
  mfa:
    totp: true
    enrolledAt: "2026-12-01T10:01:40Z"
    lastStep: 59902161
    recoveryCodesLeft: 9
  credentialGeneration: 2
  createdBy: user:bob
```

A provider user:

```yaml
spec:
  type: External
  displayName: Octo Cat
  external:
    provider: github
    subject: "583231"
status:
  state: Active
  username: octocat
  lastSignIn:
    time: "2026-12-12T09:20:41Z"
    method: github
    provider: github
    address: 198.51.100.24
  createdBy: meshi
```

### MeshiUser spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `type` | string | | required; `Local` or `External`; immutable | `Local` signs in with a password and TOTP that meshi keeps; `External` at an identity provider. |
| `displayName` | string | `""` | at most 128 characters | The person's name for display. meshi sets it at each sign-in of an `External` user. |
| `email` | string | `""` | at most 254 characters | A local user's contact address. It is not used to sign in and matches no binding. |
| `disabled` | boolean | `false` | | Refuses every sign-in of the user and ends the user's sessions at once. Disable rather than delete a provider user who still matches a `Group` or `Email` binding: a deleted one comes back at the next sign-in. |
| `external` | [ExternalIdentity](#externalidentity) | | required for `External` users, refused for `Local` ones; immutable | The identity at the provider. |

### ExternalIdentity

`spec.external` of a provider user: the provider and its stable
subject, never a name or an email that can change.

| Field | Type | Validation | Description |
|---|---|---|---|
| `provider` | string | required; a DNS-1123 label of at most 32 characters | The identity provider's `id` in `auth.yaml`. |
| `subject` | string | required; 1 to 512 characters | The provider's stable identifier of the person: `sub`; `<tid>/<oid>` for Microsoft Entra ID; the numeric user ID for GitHub. |
| `email` | string | at most 254 characters | The verified email an `Email` binding matched when it made the user. It stays pinned to this subject: another subject of the same provider with this email gets `identity_conflict`. |

### MeshiUser status

meshi writes the status; the credentials themselves are in the Secret
`meshi-auth-users-<uid>` ([sign-in Secrets](#sign-in-secrets)).

| Field | Type | Description |
|---|---|---|
| `state` | string | `Active`, `Locked`, `Disabled`, `Inactive`, `PendingPasswordChange` or `NoCredentials`; see [user states](#user-states). Sign-in checks the user again; the state is what meshi last wrote. |
| `access` | string | The user's roles for kubectl, as `admin(*), viewer(team-a,team-b)`; at most 1024 characters. The leader keeps it. Group bindings count only at sign-in and are not in it. |
| `username` | string | The provider's user name at the last sign-in of an `External` user, for display. |
| `lastSignIn` | [SignInRecord](#signinrecord) | The user's last complete sign-in. |
| `password` | [PasswordStatus](#passwordstatus) | The state of a local user's password. |
| `mfa` | [MFAStatus](#mfastatus) | The state of a local user's second factor. |
| `failedAttempts` | integer | Failed sign-ins of a local user (passwords, TOTP codes and recovery codes alike) since the last complete sign-in or lockout. |
| `lockedUntil` | time | The end of a lockout. |
| `credentialGeneration` | integer (int64) | Goes up when the user's credentials are reset or changed, or the user is disabled: every session of an older generation ends. |
| `observedResetID` | string | The ID of the last [credential-reset](#authmeshizhurkodecredential-reset) annotation meshi handled. |
| `reactivatedAt` | time | When a user-admin last reactivated the user. Inactivity counts from the newest of the last sign-in, this time and the user's creation. |
| `createdBy` | string | Who made the user: `user:alice` through the API, `meshi` for provider users and the first administrator. |
| `conditions` | list of [Condition](#conditions) | `CredentialReset`, see [below](#meshiuser-conditions). |

### SignInRecord

| Field | Type | Description |
|---|---|---|
| `time` | time | When the person signed in. |
| `method` | string | `local`, `oidc` or `github`. |
| `provider` | string | The identity provider's `id` (methods `oidc` and `github`). |
| `address` | string | The client's address: the peer, or from `X-Forwarded-For` of a trusted proxy. |
| `claims` | list of strings | The names (never the values) of the claims the provider sent, at most 128, for checking a claim mapping. |

### PasswordStatus

| Field | Type | Description |
|---|---|---|
| `changedAt` | time | When the password was last set. |
| `expiresAt` | time | When a temporary password stops working, or when a password older than `local.password.maxAge` must change. |
| `mustChange` | boolean | The password is temporary (after a creation, a reset or the bootstrap) or too old: the next sign-in ends with a password change. |

### MFAStatus

| Field | Type | Description |
|---|---|---|
| `totp` | boolean | The user has set up a TOTP authenticator. |
| `enrolledAt` | time | When. |
| `lastStep` | integer (int64) | The 30-second step of the last TOTP code accepted. meshi takes a code only for a later step, so a code works once. |
| `recoveryCodesLeft` | integer | Unused recovery codes, 0 to 10. |

### User states

| State | Sign-in |
|---|---|
| `Active` | allowed |
| `Locked` | `status.lockedUntil` is in the future; refused with the same answer as a wrong password |
| `Disabled` | `spec.disabled`; refused, and the user's sessions end at once |
| `Inactive` | no sign-in for `users.inactiveAfter`; refused until a user-admin reactivates the user, or a reset with the annotation or with `meshi user reset-password`. The last person who can manage access never is ([authentication](authentication.md#user-states)) |
| `PendingPasswordChange` | allowed; it ends with a password change |
| `NoCredentials` | a local user without a password (made with kubectl, or lost with [the key of the database](install.md#when-the-key-is-lost)); refused until a reset |

### MeshiUser conditions

| Type | Status | Reason | When |
|---|---|---|---|
| `CredentialReset` | `True` | `Done` | a reset through the credential-reset annotation is done; the message names the Secret with the temporary password |
| `CredentialReset` | `False` | `Invalid` | the annotation's value is not a valid reset; the message says why |
| `CredentialReset` | `False` | `NotLocal` | the annotation is on a provider user, whose credentials are at the provider |

### MeshiUser printer columns

| Column | Field |
|---|---|
| NAME | `metadata.name` |
| TYPE | `spec.type` |
| DISPLAY | `spec.displayName` |
| ACCESS | `status.access` |
| MFA | `status.mfa.totp` |
| LAST SIGN-IN | `status.lastSignIn.time` |
| STATE | `status.state` |

```console
$ kubectl -n meshi-system get muser
NAME             TYPE       DISPLAY         ACCESS                   MFA     LAST SIGN-IN   STATE
alice            Local      Alice Example   user-admin(*), admin(*)  true    2m             Active
github-octocat   External   Octo Cat        operator(team-a)                 1h             Active
```

## MeshiRoleBinding

Gives one role, in some namespaces or all, to users, groups, emails or
subjects of identity providers. Bindings in `auth.yaml`
(`roleBindings`) have the same fields and are not objects.

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiRoleBinding
metadata:
  name: team-a-operators
  namespace: meshi-system
spec:
  role: operator
  namespaces: [team-a]
  subjects:
  - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
  - {kind: User, name: alice}
  description: Team A operates its own servers
  expiresAt: "2027-03-31T00:00:00Z"
```

### MeshiRoleBinding spec

| Field | Type | Default | Validation | Description |
|---|---|---|---|---|
| `role` | string | | required; `viewer`, `operator`, `admin` or `user-admin` | The role; [authentication](authentication.md#roles-and-permissions) lists the permissions of each. |
| `namespaces` | list of strings | | required; 1 to 256 entries, each `*` or a namespace name of at most 63 characters; `*` stands alone; `user-admin` takes `["*"]` only | Where the role applies: `["*"]` for every namespace meshi serves (with `--watch-namespaces`, those), or names. |
| `subjects` | list of [Subject](#subject) | | required; 1 to 256 entries | Who holds the role. |
| `description` | string | `""` | at most 1024 characters | Free text for the people who review access. |
| `expiresAt` | time | | | From this time on the binding gives nothing. meshi does not delete it; the API and the UI show it as expired. |

Kubernetes checks these fields. The API checks more before it writes a
binding (nobody grants what they do not hold, nobody changes a binding
that names them, a `User` subject names a user that exists); a binding
written with kubectl skips those checks and is recorded as
`auth.external-change` ([rules](authentication.md#rules-for-changing-access)).

### Subject

| Field | Type | Validation | Description |
|---|---|---|---|
| `kind` | string | required; `User`, `Group`, `Email` or `Subject` | `User`: the `MeshiUser` of that name. `Group`: a person whose provider listed that group at sign-in. `Email`: a person whose verified email it is, at providers that verify emails (not Microsoft Entra ID, not GitHub). `Subject`: the provider's stable subject of a person. |
| `provider` | string | a DNS-1123 label of at most 32 characters; required for `Group`, `Email` and `Subject`, refused for `User` | The identity provider's `id` in `auth.yaml`. |
| `name` | string | required; 1 to 512 characters | The user's name, the group, the email or the subject. |

Group names are the provider's values, without a prefix: GitHub
`<org>` and `<org>/<team-slug>` (compared without case), Entra group
object IDs and `role:<app role>`, GitLab full group paths, Keycloak
`/<group>` with full group paths on. Groups and emails are compared
after Unicode NFKC; emails and GitHub's groups also without case, the
groups of other providers with it. User names and subjects are compared
exactly.

### MeshiRoleBinding printer columns

| Column | Field |
|---|---|
| NAME | `metadata.name` |
| ROLE | `spec.role` |
| NAMESPACES | `spec.namespaces` |
| EXPIRES | `spec.expiresAt` |

## MeshiSession

A sign-in session: a person, or a shared token typed into the UI,
signed in until sign-out, the idle or absolute limit, or a change of
the user's credentials. meshi writes it at sign-in and never changes its
spec; activity goes into the status, and a session ends by deletion.
Deleting it with kubectl ends the session on every replica at once.

The browser's cookie holds the session's name and a secret. The record
holds the SHA-256 of the secret (`verifier`) and an HMAC of every other
field (`mac`), so meshi refuses a record that anyone else wrote or
copied (`401 invalid_session`, audit event `session.mac_invalid`, and a
WARNING in the log at most once a minute).

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiSession
metadata:
  name: s-01jf2k8q3v6zq3m0c1n9w4t7xb
  namespace: meshi-system
spec:
  kind: User
  user:
    name: alice
    uid: 3c1e0b6f-5d43-4c2c-9a3e-0c0f4c5e2a11
  method: oidc
  provider: corp
  groups: [0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11]
  mfa: true
  authTime: "2026-12-12T09:14:03Z"
  expiresAt: "2026-12-12T17:14:03Z"
  idleTimeout: 15m0s
  credentialGeneration: 0
  verifier: <base64 SHA-256 of the cookie's secret>
  keyID: k-01jeq2b7m4x9c8v5n6p3r2t1wz
  mac: <base64 HMAC-SHA256>
  address: 203.0.113.7
status:
  lastActivityAt: "2026-12-12T09:31:40Z"
  activityMAC: <base64 HMAC-SHA256>
```

### MeshiSession spec

Every field is immutable.

| Field | Type | Validation | Description |
|---|---|---|---|
| `kind` | string | required; `User` or `Token` | A `MeshiUser`'s session, or a shared token's. |
| `user` | [UserRef](#userref) | set for `User` sessions only | The user and the UID it had at sign-in: a user deleted and made again under the same name does not inherit the old user's sessions. |
| `tokenRole` | string | `admin` or `viewer`; set for `Token` sessions only | The shared token's role. |
| `tokenFingerprint` | string | at most 128 characters | An HMAC of the token under the keyring's token-fingerprint key: a changed token file ends the session (`token_rotated`). |
| `method` | string | required; `token`, `local`, `oidc` or `github`; `token` exactly for `Token` sessions | How the person signed in. |
| `provider` | string | at most 32 characters | The identity provider's `id` (methods `oidc` and `github`). |
| `groups` | list of strings | at most 1,000, each at most 512 bytes | The provider's groups at sign-in. They do not change until the next sign-in. |
| `mfa` | boolean | | A second factor was used: meshi's TOTP, or the provider's MFA claim. |
| `authTime` | time | required | When the person signed in. |
| `expiresAt` | time | required | The absolute end: `authTime` plus `sessions.absoluteTimeout`. |
| `idleTimeout` | duration | required | How long the session lasts without activity. |
| `credentialGeneration` | integer (int64) | | The user's `status.credentialGeneration` at sign-in; a newer one ends the session. |
| `verifier` | string | required | The base64 SHA-256 of the cookie's secret. |
| `keyID` | string | required | The keyring key whose `session-mac` subkey made `mac`. |
| `mac` | string | required | An HMAC-SHA256 over the session's name and every other field of the spec. |
| `address` | string | at most 64 characters | The client's address at sign-in. |

### UserRef

| Field | Type | Validation | Description |
|---|---|---|---|
| `name` | string | required | The `MeshiUser`'s name. |
| `uid` | string | required | Its UID. |

### MeshiSession status

| Field | Type | Description |
|---|---|---|
| `lastActivityAt` | time | The last change or activity ping, written when the stored value is more than 30 seconds old. It counts only with a valid `activityMAC`; otherwise the creation time does. |
| `activityMAC` | string | An HMAC-SHA256 over the session's name and `lastActivityAt`, under the keyring's `activity-mac` subkey. |
| `lastTest` | [ProviderTestResult](#providertestresult) | The result of the last test sign-in a user-admin ran from this session, kept 15 minutes. A test creates no user and no session. |

### ProviderTestResult

What a test sign-in at an identity provider found: who the person is to
meshi, which checks passed, and what the bindings would give. meshi
keeps it under 8 KiB. The API serves it as `GET
/api/v1/identity-providers/{id}/test`.

| Field | Type | Description |
|---|---|---|
| `at` | time | When the test ended. |
| `provider` | string | The identity provider's `id`. |
| `passed` | boolean | Every check passed: the person could sign in if a binding matched. |
| `code` | string | The [sign-in error code](#sign-in-error-codes) when the test did not pass. |
| `subject` | string | The provider's stable subject of the person. |
| `displayName` | string | The person's name from the provider. |
| `username` | string | The provider's user name of the person. |
| `email` | string | The email the provider sent. |
| `emailVerified` | boolean | Whether the provider verified it. |
| `groups` | list of strings | The first 100 groups the provider sent. |
| `groupsTotal` | integer | How many groups the provider sent. |
| `mfa` | boolean | Whether the provider's claims count as MFA. |
| `amr` | list of strings | The provider's `amr` claim. |
| `acr` | string | The provider's `acr` claim. |
| `checks` | list of TestCheck | The checks of the sign-in, in order: `name` (`issuer`, `nonce`, `domains`, ...), `passed`, and `detail`, what was compared, without secrets (`hd example.com in domains [example.com]`). |
| `matches` | list of strings | The names of the bindings that would match the person. |
| `permissions` | map of lists | What those bindings would give: namespace (`*` for all) to permissions. |
| `warnings` | list of strings | What may surprise: group overage, an unverified email, a renamed organization. |

### MeshiSession printer columns

| Column | Field |
|---|---|
| NAME | `metadata.name` |
| USER | `spec.user.name` |
| METHOD | `spec.method` |
| LAST ACTIVITY | `status.lastActivityAt` |
| EXPIRES | `spec.expiresAt` |

## auth.yaml

meshi's sign-in configuration: one file, `apiVersion:
auth.meshi.zhurko.de/v1alpha1`, `kind: AuthConfig`, named by
`--auth-config`. The chart renders it from `api.auth` into the
ConfigMap `<fullname>-auth`, where people sign in: in a new release
([`api.auth.signIn`](helm.md#how-people-sign-in)), or with
`api.auth.publicURL`; `api.auth.existingConfigMap` names one of
yours instead, and the clusterctl components mount the optional
ConfigMap `meshi-auth`. Without Kubernetes and without the flag there is no
file: meshi has the few settings of [`--sign-in`](#flags) built in. meshi
reads the file at start and every 10 seconds,
strictly: an unknown field, a key given twice or a value out of its
range refuses the whole file, and the last valid one stays in use.
[Authentication](authentication.md#authyaml-without-the-charts-values)
has a full example; `go run ./hack/authconfig FILE` checks a file with
meshi's own reader.

A value outside its range refuses the file. A value weaker than its
floor is accepted, with a WARNING, the metric
`meshi_auth_config_below_floor{setting}` and a line in
`GET /api/v1/info` ([settings below their floor](authentication.md#settings-below-their-floor)).

| Field | Type | Default | Range | Floor |
|---|---|---|---|---|
| `publicURL` | string | none: shared tokens only, as far as there are any | `https://` with a host, or `http://` on `localhost`, `127.0.0.1` or `[::1]`; no path, query, fragment or user info | |
| `allowedHosts` | list of strings | | host names and addresses, without scheme, port or path | |
| `trustedProxies` | list of strings | | CIDRs or addresses | |
| `tokens.uiSignIn` | boolean | `true` | | |
| `sessions.idleTimeout` | duration | `15m` | `1m`–`8h` | at most `15m` (PCI DSS 8.2.8) |
| `sessions.absoluteTimeout` | duration | `8h` | `15m`–`24h` | |
| `sessions.maxPerUser` | integer | `5` | 1–50 | |
| `sessions.keyRotationInterval` | duration | `720h` | `24h`–`8760h` | |
| `sessions.codeValidFor` | duration | `15m` | `15m`–`1h`; how long a second factor counts before meshi [asks for it again](authentication.md#asking-again-for-the-second-factor). A meshi that does not know the field refuses the file: take it out before going back to one | |
| `terminal.enabled` | boolean | `false` | turns on [terminals on hosts](authentication.md#terminals-on-hosts); does nothing without `publicURL`. A meshi that does not know `terminal` refuses the file: take it out before going back to one | |
| `terminal.maxDuration` | duration | `1h` | `5m`–`24h`; a terminal never outlives its session | |
| `terminal.idleTimeout` | duration | `sessions.idleTimeout` | `1m`–`8h` | with `terminal.enabled`: at most `15m` (PCI DSS 8.2.8) |
| `users.inactiveAfter` | duration | `2160h` | `0s` (never) or `168h`–`8760h` | set, and at most `2160h` (PCI DSS 8.2.6) |
| `throttle.failuresPerAddress` | integer | `30` | 5–1000, per 10 minutes; an IPv6 address counts with its /64, one in the well-known NAT64 prefix `64:ff9b::/96` as its IPv4 address | |
| `local.enabled` | boolean | `false` | | |
| `local.bootstrap.username` | string | `""` | a DNS-1123 label of at most 63 characters | |
| `local.mfa.required` | boolean | `true` | | `true` (PCI DSS 8.4.1, 8.4.2) |
| `local.password.minLength` | integer | `12` | 8–64 | 12 with MFA (PCI DSS 8.3.6), 15 without (NIST SP 800-63B-4) |
| `local.password.maxLength` | integer | `128` | 64–1024 | |
| `local.password.composition` | string | `letters-and-digits` | `letters-and-digits` or `none` | `letters-and-digits` (PCI DSS 8.3.6) |
| `local.password.history` | integer | `4` | 0–24 | 4 (PCI DSS 8.3.7) |
| `local.password.maxAge` | duration | `0s` (never) | `0s` or `24h`–`8760h` | without MFA: set, and at most `2160h` (PCI DSS 8.3.9) |
| `local.password.temporaryLifetime` | duration | `24h` | `1h`–`168h` | |
| `local.lockout.attempts` | integer | `10` | 1–100 | at most 10 (PCI DSS 8.3.4) |
| `local.lockout.duration` | duration | `30m` | `1m`–`24h` | at least `30m` (PCI DSS 8.3.4) |
| `local.hash.algorithm` | string | `argon2id` | `argon2id` or `pbkdf2-sha256` | |
| `identityProviders` | list of [providers](#identity-providers-in-authyaml) | | each `id` once | |
| `roleBindings` | list of bindings | | as a [MeshiRoleBinding's spec](#meshirolebinding-spec) plus `name`, without `expiresAt`; each name once, and not `bootstrap`; subjects name providers of the file | |
| `audit.reads` | boolean | `false` | | |

Floors are checked only where they apply: the `local.*` floors with
`local.enabled`, `users.inactiveAfter` and `sessions.idleTimeout` with
`publicURL`, and `terminal.idleTimeout` with `terminal.enabled` too. The chart's values have the same names under `api.auth`,
but `allowedHosts` and `trustedProxies`, which are `api.allowedHosts`
and `api.trustedProxies` and go to meshi as flags. The defaults here are
meshi's; with `api.auth.signIn: two-factor` or `password` the chart writes
`publicURL`, `local.enabled: true` and `local.bootstrap.username: admin`
where the values name none, and with `password` also
`local.mfa.required: false` and a `local.password.minLength` of 15.

The chart remembers how people sign in to a release:

| Annotation | On | Value |
|---|---|---|
| `auth.meshi.zhurko.de/sign-in` | the Deployment, and the ConfigMap `<fullname>-auth` (in a release that goes over to people from the next upgrade on) | `two-factor`, `password` or `token`. An upgrade with `api.auth.signIn` empty goes by it. None: a release from before the value, which keeps the way it has, or one whose values the chart did not choose for |

### Identity providers in auth.yaml

Each entry of `identityProviders` has these fields, and exactly one
preset.

| Field | Type | Description |
|---|---|---|
| `id` | string | Names the provider in bindings, user names and URLs: a DNS-1123 label of at most 32 characters. The redirect URI is `<publicURL>/auth/callback/<id>`. |
| `displayName` | string | The button's text: "Sign in with `<displayName>`". |
| `google`, `github`, `entra`, `gitlab`, `okta`, `keycloak`, `oidc` | object | The preset and its settings, below. |
| `clientID` | string | meshi's client ID at the provider. |
| `clientSecretRef` | object | `name` and `key` of the Secret, in meshi's namespace, that holds meshi's client secret. meshi reads it every 5 minutes. |
| `clientSecretExpires` | string | The date the client secret expires (`YYYY-MM-DD`). The UI warns 30 days before, and `meshi_auth_provider_client_secret_expiry_timestamp_seconds` has it. |
| `requireMFA` | boolean | Refuses a sign-in whose `amr` shows no second factor (`mfa_required`). Refused for `google` and `github`. |
| `requireACR` | list of strings | Refuses a sign-in whose `acr` is not one of these. |
| `maxAuthAge` | duration | Sends `max_age` and refuses an `auth_time` older than this (`auth_too_old`). Refused for `github`. Longer than `sessions.codeValidFor`: a WARNING in the log, since the provider may then answer [meshi's question for a second factor](authentication.md#asking-again-for-the-second-factor) from an old sign-in. |
| `logout` | string | `local` (default): sign-out ends meshi's session only. `provider`: the browser goes on to the provider's end-session URL. Refused for `google` and `github`. |
| `extraScopes` | list of strings | Scopes to ask for besides the preset's. |
| `extraAuthParams` | map | Parameters added to the authorization request: `prompt`, `login_hint`, `domain_hint`. Parameters meshi sets itself are refused. |
| `caFile` | string | A CA bundle for a provider with a private CA. The chart sets it from `caConfigMap` (`/etc/meshi/auth-ca/<id>/ca.crt`). |

| Preset | Fields |
|---|---|
| `google` | `domains` (required): the Workspace domains allowed, checked against the ID token's `hd` |
| `github` | `organizations` (required): an active member of one may sign in; `teams`: `org/team-slug`, one of which the person must be in; `url` (GitHub Enterprise Server or GHE.com; default `https://github.com`); `apiURL` (default `<url>/api/v3`, or `https://api.github.com`) |
| `entra` | `tenantID` (required; `common`, `organizations`, `consumers` and the consumer tenant are refused); `cloud`: `global` (default), `usgov` or `china`; `groupsFrom`: `groups` (default: group object IDs), `roles` (app roles, as `role:<value>`) or `both`; `allowedGroups` |
| `gitlab` | `url` (self-managed; default `https://gitlab.com`); `groups` (full paths; required on gitlab.com); `groupsFrom`: `userinfo` (default) or `idToken` (`groups_direct`) |
| `okta` | `domain` (required, `example.okta.com`); `authorizationServer` (default `default`; `""` is the organization's own server); `allowedGroups`; `restrictedByProvider` (required without `allowedGroups`) |
| `keycloak` | `url` (required, without `/realms`); `realm` (required); `allowedGroups` (full group paths, `/meshi-users`); `restrictedByProvider` (required without `allowedGroups`) |
| `oidc` | `issuer` (required, https, compared exactly); `usernameClaim` (default `preferred_username`, then `email`, then `sub`); `emailClaim` (default `email`); `emailVerified`: `required` (Email bindings allowed) or `ignore` (default; no Email bindings); `groupsClaim` (default `groups`); `groupsFromUserinfo`; `allowedGroups`; `allowedEmailDomains`; `restrictedByProvider` (required without another restriction) |

[Authentication](authentication.md#identity-providers) has the set-up of
each provider.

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
the architecture (Hetzner Cloud, Robot's RX line), else from the host's
hardware facts: the host controller sets it when a refresh, an
inspection or an acquisition finds the architecture and the host has
none, so a Robot host gets it with its first refresh, or with its first
inspection when its product is not in Robot's catalog.

### Labels of Secrets the API creates

| Label | Value |
|---|---|
| `meshi.zhurko.de/managed-by` | `meshi` |
| `meshi.zhurko.de/account` | the account's name, on the Secrets of an account |
| `meshi.zhurko.de/host` | the host's name, cut to 63 characters, on the Secret of a host's login and that of its install |

They mark the credentials, SSH key and SSH password Secrets the API
(and so the UI) created for an account, and those it created for hosts:
of a login, and of the machine configuration of an install; see
[Secrets](#secrets). An account that names a Secret with
the `host` label is refused: `422` from the API, and `SecretNotAllowed`
on the account or the host's `Inspected` condition. A Secret that you made
for a host yourself does not have the label, unless you give it one.

### Labels and annotations of meshi's own Secrets

| Key | Kind | Value |
|---|---|---|
| `meshi.zhurko.de/system-secret` | label | `true` |
| `meshi.zhurko.de/system-item` | annotation | the item the Secret holds: `auth/keyring`, `auth/bootstrap`, `auth/users/<uid>`, `auth/resets/<uid>` |

They mark the [sign-in Secrets](#sign-in-secrets) meshi writes for
itself in its namespace. meshi uses a Secret of one of these names only
when it carries both, for the right item; a Secret of that name made by
someone else is neither read nor overwritten. Such a Secret never
carries the labels above. An account that names a Secret with
the `system-secret` label is refused: `422` from the API, and
`SecretNotAllowed` on the account or the host's `Inspected` condition.
A host's login does not use one either.

### Labels of the CRDs

| Label | Value |
|---|---|
| `cluster.x-k8s.io/provider` | `infrastructure-meshi` |
| `cluster.x-k8s.io/v1beta2` | `v1alpha1`: the version for Cluster API's contract `v1beta2` |
| `clusterctl.cluster.x-k8s.io` | empty: clusterctl takes the kind for one of a cluster |

All ten CRDs carry the first; only `MeshiCluster`, `MeshiMachineTemplate`
and `MeshiMachine` the other two. The sign-in CRDs also have the category
`meshi-auth`.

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

### meshi.zhurko.de/terminal-login

On a `MeshiHost`: the login that an administrator looked at before [a
terminal](security.md#the-terminal) used it, as the user, the port and the
SHA256 fingerprint of the host key (`root 22 SHA256:…`). meshi writes it when
that login went through. While the host's login is that one, meshi asks nobody
again whether the key is the server's. Remove it, and the next terminal asks.

### meshi.zhurko.de/operation

On a `MeshiHost`: asks for an operation. Its value is an operation
request in JSON:

```json
{"id": "6f1c0f3e9b2a4d1e", "action": "reboot", "requestedBy": "token:admin", "requestedAt": "2026-12-12T10:01:00Z", "force": false}
{"id": "0a9e7c41d2b35f68", "action": "set-rdns", "requestedBy": "user:alice", "requestedAt": "2026-12-12T10:05:00Z", "params": {"ip": "192.0.2.17", "name": "mail.example.com"}}
{"id": "5d2b8f60c3a94e17", "action": "accept", "requestedBy": "user:alice", "requestedAt": "2026-12-12T10:07:00Z", "params": {"note": "hardware RAID, both drives are there"}}
{"id": "c41b7e90f2d85a36", "action": "hold", "requestedBy": "user:bob", "requestedAt": "2026-12-17T10:00:00Z", "params": {"note": "runs the old shop"}}
{"id": "8e3f19a2c7b04d65", "action": "install", "requestedBy": "user:anna", "requestedAt": "2026-12-20T10:00:00Z", "params": {"profile": "debian-13", "hostname": "web-01.example.com", "decision": "5a0c4e4bb7a1e0f1c1f3b0a9d6c2e8f7a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9"}}
```

| Field | Type | Validation | Description |
|---|---|---|---|
| `id` | string | required, not empty | Identifies the request; a new request needs a new ID. The API uses 16 random hexadecimal digits. |
| `action` | string | required; `refresh`, `inspect`, `acquire`, `acquire-rescue`, `accept`, `power-on`, `power-off`, `power-off-hard`, `reboot`, `reset`, `set-rdns`, `install`, `hold` or `release` | The operation. meshi asks for one more by itself, `give-back`, once `spec.giveBack` of a claimed host orders it; the API refuses it from everybody, and without that order it ends as `Failed`. |
| `requestedBy` | string | | Who asked. `meshi` is meshi itself: an `acquire-rescue` with that name which this meshi did not ask for ends as `Failed`, and restarts nothing. `machine:<namespace>/<name>`, as `spec.consumerRef` of the host has it, is the only name whose `install` runs on a claimed host, and one of Talos only ([installing a claimed host](hosts.md#installing-a-claimed-host)). |
| `reason` | string | | Why meshi asked for it by itself; not for people's requests. |
| `requestedAt` | time | RFC 3339 when given | When. |
| `force` | boolean | | Lets a power action through on a claimed host. It changes nothing for the other actions. |
| `params` | map of strings | at most 16; names of a lower-case letter, then letters and digits, at most 32 characters; values of at most 256 bytes of text without control characters; only those the action takes | The action's parameters. `set-rdns` takes `ip`, one of the host's public addresses, and `name`, a fully qualified host name (one trailing dot is dropped), or `""` to remove the entry; both are required. `accept` takes `note`, required: why the host is taken as it is, 1 to 256 bytes, spaces around it dropped. `hold` takes the same `note`, why the server is left alone, and it may be left out. `release` takes `disks`, what happens to the decision about the disks: `ask` (the default) takes it back, `free` writes one that frees them for others. `inspect` takes `folders`, `"true"`, which measures the largest folders on each system's root and needs `hosts.install` in the API. `acquire-rescue` takes `then`: `back` (the default) starts the server from its disks at the end, `wait` leaves it in the rescue system; and `hard`: `"true"`, its only value, allows the reset of a server that does not shut down. `install` takes `profile`, required, the name of an OS profile (a DNS subdomain name); `profileSource`, `published` (the default) or `own`, a `MeshiOSProfile` in the host's namespace; `hostname`, required, the new system's (lower-case letters, digits and hyphens, labels of at most 63 characters joined by dots, at most 253 in all); `decision`, the hash of the decision about the disks that the person saw (64 lower-case hexadecimal digits), left out only for a server whose disks look empty and that nobody decided about; and `networkFromConfig`, `"true"`, its only value, for Talos: the network in the [machine configuration](#the-machine-configuration-of-an-install) is right for this server as it is. No other action takes any. Never a secret: anyone who reads the host reads them, and the API records them in its audit log and log. A meshi older than this field ignores it. |

The actions, what each needs and whether it runs again after an
interruption:

| Action | Permission (API) | Capabilities | Parameters | Runs again after an interruption |
|---|---|---|---|---|
| `refresh` | `hosts.operate` | `describe` | | yes |
| `inspect` | `hosts.operate`; with `folders`, `hosts.install` too | | `folders`, optional | yes |
| `acquire` | `hosts.operate` | | | yes |
| `acquire-rescue` | `hosts.operate` and `hosts.update` | `rescue` and `power` | `then`, `hard`, optional | at the step it was at |
| `accept` | `hosts.operate` and `hosts.update` | | `note` | yes |
| `power-on`, `power-off`, `power-off-hard` | `hosts.operate` | `power` | | yes |
| `reboot`, `reset` | `hosts.operate` | `power` | | no |
| `set-rdns` | `hosts.operate` and `hosts.update` | `rdns` | `ip`, `name` | yes |
| `install` | `hosts.operate` and `hosts.install` | `rescue` and `power` | `profile`, `hostname`; `profileSource`, `decision`, `networkFromConfig`, optional | at the step it was at |
| `hold` | `hosts.operate` and `hosts.update` | | `note`, optional | yes |
| `release` | `hosts.operate` and `hosts.install` | | `disks`, optional | yes |
| `give-back` | nobody asks for it | `rescue` and `power` | | at the step it was at |

`hold` changes only the `MeshiHost`, and `release` that and the decision
in the host's `MeshiHostDisks`: they ask nothing of the server, the
provider or the account. So they run while the account is
paused or after it is gone, and on a `Missing` host.

The permissions are the API's. A request written with kubectl bypasses
meshi's authorization: whoever may patch the host in Kubernetes may ask
for any action. It skips the host's name too, which the API asks for
with an `acquire-rescue`, an `install` and a `release` with
`disks=free` where something known is lost (`confirm`, which is not part
of the annotation): such a release frees the disks without it, and such
an install writes without it, within what the decision about the disks
allows. The host controller checks the action, its parameters, the
address of a `set-rdns`, whether an `accept` has anything to accept,
whether a host can be left alone or released, the capabilities, and for an
`acquire-rescue` that the host is listed, not claimed and not left
alone, whatever `force` says, that the account has an SSH key (on
Hetzner Cloud also that it trusts a rescue system's first host key, by
`acquisition.rescue.trustFirstHostKey` or
`inspection.passwordToNewHostKey`), and that the host has an
IPv4 address. It starts at most three `acquire-rescue` of an account at a
time, and on Hetzner Robot [only as many in an
hour](accounts.md#how-many-moves-an-hour) as its limit of requests leaves
room for; the others stay `Pending` until their turn comes. One that meshi asked for
itself comes after all others, and restarts a server only where all that it takes for
that holds ([back after a restart](hosts.md#when-a-server-that-waits-restarts), [a new
server](hosts.md#a-new-server-that-meshi-moves-there-by-itself)). For an `install` it checks the same (a claimed host is installed for [the machine that
claimed it](hosts.md#installing-a-claimed-host) alone), the profile, the
decision about the disks against the request's `decision`, that a server in
the rescue system whose data is to stay [shut its old system down
before](hosts.md#keep-on-waiting), and the disks against the decision twice, the second time right before the first
write; none of that can be skipped. The one exception: while the
decision is marked as used by an install that ended, the disks that the
`MeshiHostDisks`' `status.written` names count as that install's
half-written leftovers and are not compared, and whoever may patch
`meshihostdisks/status` can write that field
([security](security.md#what-rights-on-meshis-objects-mean)).

The host controller runs the request, records it in
`status.lastOperation` and removes the annotation. Until the controller
takes a request up, `status.lastOperation` holds the operation before
it; the API shows the request at once as the host's `lastOperation`,
`Pending` ([API](api.md#hosts)). A value that is not such a request
(malformed JSON, an empty `id`, an unknown action, `params` the action
does not take or refuses) ends as a `Failed`
operation with the error, and the annotation is removed.
A request whose `id` is that of the finished `status.lastOperation` is
removed without running again. [Hosts](hosts.md#with-kubectl-annotate)
has a script that writes one.

While a request waits (`Pending`: a paused account, a rate limit) the
annotation stays. If meshi stops while an operation runs (a rolling
upgrade, a lost leader lease, a crash), or cannot record how it went,
the annotation stays too, and the request is taken up again: `refresh`,
`inspect`, `acquire`, `accept`, `power-on`, `power-off`,
`power-off-hard`, `set-rdns`, `hold` and `release` run again; an
`acquire-rescue`, `install` or `give-back` goes on at the step it was at; every
other action is not sent again. A `reboot`
or `reset`, which may already
have reached the provider, ends `Failed` with `interrupted: meshi
stopped or lost its connection to the API server while the reboot ran,
after it may have reached the provider; check the server and ask again
if it is still needed` (`startedAt` kept), and the annotation is
removed.

An operation of several steps keeps its annotation until it ends, and
records each step in `status.lastOperation` before the step does
anything. After a restart it resumes at that step, by the step's rule:
a step that is safe to repeat runs again; a step that can check whether
it went through checks first, and goes on, or runs again, or (when the
check cannot tell) ends the operation as interrupted; a step that can
do neither ends it with `interrupted: meshi stopped during <step> of
<action>, after it may have reached the ISP`. An operation that ends
without success runs its cleanup for the steps that started, then ends
`Failed` with a message that ends in `; cleanup: done`, or in `;
cleanup did not finish at <step> (<why>): <what it leaves>; see
troubleshooting`.

Removing the annotation cancels:

- A request that has not run ends: `status.lastOperation` becomes
  `Failed` with `cancelled: the request was removed before the
  operation ran`, and the host gets an `OperationFailed` warning event.
  This cancels a request that waits for its paused account or after a
  rate limit.
- An operation of several steps stops after the step under way and
  runs its cleanup (`cancelled: the request was removed while <action>
  ran`). Writing another request over the annotation does the same
  (`cancelled: the request was replaced by request <id> while <action>
  ran`); the new request runs
  once the cleanup ended. A cleanup is not stopped: a request written
  during it waits in the annotation until it ended.
- An operation of one step that is running runs to its end; one left
  `Running` by a meshi that stopped ends `Failed` with `interrupted:
  the request was removed while the operation ran and meshi was
  stopped; how it went is unknown`.

The API's cancel (`DELETE /api/v1/hosts/{namespace}/{name}/actions/{id}`)
removes the annotation the same way, with the action's permissions
([API](api.md#hosts)). It refuses that for a `give-back`; where its annotation is removed with
kubectl, that try ends, and the next one follows ([hosts](hosts.md#cancelling-an-operation)). Archiving a host with kubectl while an operation
of several steps runs on it ends its forward steps (`archived: the host
was archived while <action> ran`), and only its cleanup runs.

### meshi.zhurko.de/ssh-key

On a `MeshiAccount`, written by the API: who made the key in the
account's Secret `<name>-ssh`, and its fingerprint:
`generated SHA256:...` for a key meshi made, `given SHA256:...` for a
key someone pasted. The API writes it whenever it writes a key into
`<name>-ssh` and removes it when the account stops naming that Secret.
`status.ssh.generated` is `true` only when the annotation says
`generated` with the fingerprint of the key in the Secret, so a key put
into the Secret with kubectl shows as not generated. A change of the
annotation wakes the account controller, which updates `status.ssh`.
Do not change it.

### meshi.zhurko.de/host-labels

On a `MeshiHost`, kept by the sync worker: the label keys it put on the
host from its account's `hostLabels`, sorted and comma-separated
(`env,team`). It is how the sync worker knows which labels to remove
when a key leaves `hostLabels`. Do not change it.

### auth.meshi.zhurko.de/credential-reset

On a local `MeshiUser`: asks for a credential reset through Kubernetes,
for whoever may write `MeshiUser` objects in meshi's namespace but has
no user-admin in meshi. Its value is a reset in JSON:

```json
{"id": "2026-12-12-1", "mfa": true, "reason": "lost phone, ticket 123"}
```

| Field | Type | Validation | Description |
|---|---|---|---|
| `id` | string | required, at most 128 bytes | Identifies the request; meshi handles each ID once. |
| `mfa` | boolean | | Also removes the user's TOTP and recovery codes. |
| `reason` | string | required, 3 to 500 characters | Recorded in the audit log. |

Unknown fields are refused, so a misspelt `mfa` does not reset the
password alone. meshi makes a temporary password, writes it into the
Secret `meshi-auth-resets-<uid>` (key `password`), clears a lockout,
lets an inactive user sign in again, ends the user's sessions, records the ID in `status.observedResetID`,
sets the condition `CredentialReset` and removes the annotation. The
reset is recorded as `auth.password.reset` (and `auth.mfa.reset`) with
the field manager of the annotation as the actor
([authentication](authentication.md#resets)). Without Kubernetes, [`meshi
user reset-password`](#commands) does the same and prints the password.

### auth.meshi.zhurko.de/first-administrator

On the `MeshiUser` that meshi made for `local.bootstrap.username`: meshi
made this user's own role bindings, and the value has their UIDs. While it
is there meshi makes them no second time, whatever became of them. The
bindings have it too, with the UID of the user. Do not change it:
without it on the user, the next start makes the bindings again, as long
as `local.bootstrap.username` names the user.

### auth.meshi.zhurko.de/unfinished

On the `MeshiUser` that meshi makes for the first administrator, from the
moment that it is there until its password is, some milliseconds. Its value
is `first-administrator`. When meshi ends in between, the next start deletes
the user and makes it anew. Until then nobody can sign in with it, and meshi
refuses to change it. Do not set it yourself.

### auth.meshi.zhurko.de/sign-in

On the Lease `meshi-sign-in` in meshi's own namespace, [without
Kubernetes](install.md#sign-in-for-people) only: the database's note of how
people sign in, `two-factor` or `token`, which holds where nobody says
something else with a [flag](#flags). meshi writes it together with the first
tables of a new database, and once more when `--sign-in=two-factor` or
`password` takes a database with tokens over. A database from before
`--sign-in` has none, and stays with its tokens.

### auth.meshi.zhurko.de/sign-in-groups

On a `MeshiUser` of an identity provider: those groups of the last
sign-in that a role binding named then, as a JSON list, at most 100.
meshi reads it only to find out who is the last person that can manage
access. It gives nobody a role: the groups of a session are in the
session's record.

### auth.meshi.zhurko.de/deleted-by

On a `MeshiUser` or `MeshiRoleBinding`: set by meshi's API, to the
principal's name, just before it deletes the object. A deletion leaves
no field manager behind; this tells meshi that the deletion was its
own, so it is not recorded a second time as `auth.external-change`.

## Events

meshi records Kubernetes events (through the `events.k8s.io` API) on
its objects. The sync worker reports as
`meshi.zhurko.de/sync-worker`, the host controller as
`meshi.zhurko.de/host-controller`.

| Object | Reason | Type | When |
|---|---|---|---|
| `MeshiAccount` | `UnsupportedType`, `SecretNotFound`, `SecretUnreadable`, `SecretNotAllowed`, `InvalidSecret`, `BuildFailed` | Warning | the provider could not be built |
| `MeshiAccount` | `AuthenticationFailed`, `RateLimited`, `ListFailed` | Warning | a listing failed |
| `MeshiAccount` | `HostsDiscovered` | Normal | a sync found new servers |
| `MeshiAccount` | `HostsLeftToPeople` | Normal | the sync that turned acquisition on went through and found servers that wait for a person to look at them; the note says how many ([servers that were there before](concepts.md#servers-that-were-there-before)) |
| `MeshiAccount` | `HostsMissing` | Warning | servers are no longer listed; archived hosts do not count |
| `MeshiAccount` | `KeyRegistered` | Normal | a sync registered the account's key at the ISP; the note has its name and its SHA256 fingerprint |
| `MeshiAccount` | `KeyNotRegistered` | Warning | a sync could not look for the account's key at the ISP or could not register it, for a reason that is new; the note says it, as `status.ssh.atISP` does |
| `MeshiHost` | `NewServer` | Normal | a server came that meshi [moves into the rescue system by itself](hosts.md#a-new-server-that-meshi-moves-there-by-itself), once it proves that it is new |
| `MeshiHost` | `NewServerLeft` | Normal | meshi leaves such a server to a person; the note says why |
| `MeshiHost` | `NotListed` | Warning | the account's listing no longer has the server; not for an archived host |
| `MeshiHost` | `Archived` | Normal | the host was archived; the note says by whom and why |
| `MeshiHost` | `Restored` | Normal | the host was restored from the archive; the note says its phase |
| `MeshiHost` | `OperationStarted` | Normal | an operation started |
| `MeshiHost` | `OperationWaiting` | Normal | an operation request waits: for its paused account, or 5 minutes after a rate limit |
| `MeshiHost` | `OperationSucceeded` | Normal | an operation went through |
| `MeshiHost` | `OperationFailed` | Warning | an operation failed, was refused, withdrawn (`cancelled`) or interrupted; an operation asked of an archived host fails with `the host is archived` |
| `MeshiHost` | `InRescue` | Normal, Warning | the server waits in the ISP's rescue system: it was left there, or answers there again, or was found there; as a warning, it does not answer any more |
| `MeshiHost` | `LeftRescue` | Normal, Warning | the server waits there no more: somebody took it out; as a warning, a check found that it left it |
| `MeshiHost` | `GivenBack` | Normal | the claim of the host ended after it was [given back](hosts.md#giving-a-claimed-host-back); the note says what became of its disks |
| `MeshiHost` | `DeletionWaits` | Warning | the host was deleted while it is claimed, and nobody has ordered that it be given back: it stays until then; once for each such deletion |

`Archived` and `Restored` come from whichever of the two writes the
host's new phase first. `kubectl describe` shows an object's events.
Kubernetes keeps events for about an hour by default. The host's
[history](#historyentry) keeps longer.

Sign-in records no Kubernetes events: sign-ins, sessions and changes of
users and bindings go to the [audit log](#audit-events).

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

### SSH password Secret

`spec.inspection.passwordRef` names a Secret holding the login password
under the key `password`, as in Secrets of type
`kubernetes.io/basic-auth` (an `Opaque` Secret works too). meshi drops
one line break at the end of the value; an empty value fails the
inspection:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-root-password
  namespace: default
type: kubernetes.io/basic-auth
stringData:
  password: "<the login password>"
```

### Host login Secret

A host whose [`spec.login`](#hostlogin) has the `auth` `Password` or `Key`
has the password or the private key in the Secret `<host>-login`, in the
host's namespace (a name beyond 253 characters is cut as a host's
[name](#names) is). No field can name another Secret. Otherwise whoever
may change a host could have any Secret of the namespace sent to its
server.

| Key | Holds |
|---|---|
| `password` | with `auth: Password`, the password; one line break at its end is dropped |
| `ssh-privatekey` | with `auth: Key`, the private key, in OpenSSH or PEM form and without a passphrase |
| `login` | which login the Secret is for: `auth`, `user`, `port` and `hostKey` with one space between them, the last one only where the login has it |

meshi uses the Secret only while `login` says what `spec.login` says, with
its defaults written out. So whoever may change the host, but not its
Secret, cannot have the password sent to another user, port or host key.
The API writes both. With kubectl you write both
([how](hosts.md#setting-the-login-with-kubectl)), and a Secret that you
made is never changed or deleted by meshi:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-2345678-login
  namespace: default
type: Opaque
stringData:
  login: "Password root 22 SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E"
  password: "<the login password>"
```

### The machine configuration of an install

An `install` of Talos needs a [machine configuration](profiles.md#talos),
which holds the cluster's secrets. While the install waits and runs, meshi
has it in the Secret `<host>-install`, in the host's namespace (a name
beyond 253 characters is cut as a host's [name](#names) is). No field and
no parameter can name another Secret, for the reason that holds for a
host's login.

| Key | Holds |
|---|---|
| `machineConfig` | the file, as it was given |
| `operation` | the ID of the install's operation: the file is used for that install and for no other |

The API makes it when it takes the install, immutable, and the host
controller deletes it when the install has ended or was withdrawn, and
when the host is archived. An install that waits, also on a paused
account, keeps it for as long. One that you made yourself, without
meshi's labels, is used when its `operation` is the install's ID. meshi
never changes or deletes it, and while it is there the API refuses an
`install` with a machine configuration (`409`): delete it when the
install has ended. [Security](security.md#the-machine-configuration-of-talos)
says who can read the file where.

### Secrets the API creates

When an account is created or changed through the API or the UI with
the credentials, the key or the password themselves, or with inspection
and no key (meshi makes one), when a host gets a [login of its
own](api.md#a-login-for-one-server) with a password or a key, or when
Talos is to be installed on it, the API creates the Secrets:

| Secret | Type | Holds |
|---|---|---|
| `<account>-credentials` | `Opaque` | the credentials |
| `<account>-ssh` | `kubernetes.io/ssh-auth` | the SSH private key: one you sent, or an Ed25519 key meshi made, in OpenSSH form, with the comment `meshi:<namespace>/<account>` |
| `<account>-ssh-password` | `kubernetes.io/basic-auth` | the SSH password, under `password` |
| `<host>-login` | `Opaque` | the password or the private key of the host's login, and under `login` which login it is for ([above](#host-login-secret)) |
| `<host>-install` | `Opaque` | the machine configuration of an install of Talos, and under `operation` which install it is for ([above](#the-machine-configuration-of-an-install)) |

All are labeled as [above](#labels-of-secrets-the-api-creates) and
owned by the account, those of a host by the host. Changing the
credentials through the API replaces the settings it sends in
`<account>-credentials` and keeps a `url` set there with kubectl; a new
key or password replaces the data of `<account>-ssh` or
`<account>-ssh-password`, and so does a new key
(`POST /api/v1/accounts/<namespace>/<name>/ssh-key`). Removing or moving the
inspection settings, the key or the password deletes `<account>-ssh`
or `<account>-ssh-password`, the Secrets the API made, and never the
credentials Secret, even when the inspection named it. An account that
names an existing Secret instead keeps it as it is, and the API refuses
to write over a Secret of those names that it did not make (`409`).

A new login of a host replaces all the data of `<host>-login`. The Secret
goes with the login: when somebody removes it or sets one with the
account's key, when the host is archived, and after an install that
removed the login. Where the API does not get to it, the host controller
deletes it, at the latest when meshi starts.

### Sign-in Secrets

With sign-in on, meshi writes these Secrets in its own namespace. Each
carries the label `meshi.zhurko.de/system-secret` and the annotation
`meshi.zhurko.de/system-item` ([above](#labels-and-annotations-of-meshis-own-secrets)).
meshi reads them by name and never lists or watches Secrets.

| Secret | Holds | Made | Goes |
|---|---|---|---|
| `meshi-auth-keyring` | the keys (key `keys`) that sign session records and seal sign-in cookies, with their IDs and times | by the first replica that needs it | never by itself; deleting it signs everyone out ([rotating the keyring](authentication.md#rotating-the-keyring)) |
| `meshi-auth-bootstrap` | the first administrator's one-time password: keys `username`, `password`, `uid`, `expiresAt` | when `local.bootstrap.username` is set on an installation without local users; without an `auth.yaml`, where people sign in, it is `admin` | when the password is used or expires |
| `meshi-auth-users-<uid>` | a local user's password hash, earlier hashes, TOTP seed and recovery code hashes | with the user's first password | with the user |
| `meshi-auth-resets-<uid>` | the temporary password of a [credential-reset](#authmeshizhurkodecredential-reset) annotation: keys `username`, `password`, `uid`, `expiresAt` | by the reset | once the user has chosen a new password |

`<uid>` is the `MeshiUser`'s UID. The client secrets of identity
providers are Secrets you create in meshi's namespace and name in
`clientSecretRef`, without Kubernetes with [`meshi secret
set`](#commands); meshi refuses one that carries the account labels or
the `system-secret` label.

## Owner references and finalizers

| Object | Owner | As controller | Deleting the owner |
|---|---|---|---|
| `MeshiHost` | its `MeshiAccount` | yes, with `blockOwnerDeletion` | deletes the host |
| archived `MeshiHost` | none | | leaves it |
| `MeshiHostDisks` | its `MeshiHost` | yes, with `blockOwnerDeletion` | deletes it |
| Secret the API created for an account | the `MeshiAccount` | no | deletes the Secret |
| `<host>-login` and `<host>-install` the API created | the `MeshiHost` | no | deletes the Secret |
| Secret you created | none | | leaves it |
| `meshi-auth-users-<uid>`, `meshi-auth-resets-<uid>` | the `MeshiUser` | no | deletes the Secret |
| `meshi-auth-keyring`, `meshi-auth-bootstrap` | none | | |

The garbage collector of Kubernetes does the deleting; the
`MeshiHostDisks` of a host that is gone meshi's host controller deletes
as well. Nothing changes at the ISP: the servers stay as they are.

An archived host has no owner, so it outlives its account. Archiving
through the API removes the owner reference in the same write; for a
host archived with kubectl, the host controller removes it. The sync
worker never adds it to an archived host. Restoring through the API
adds it back in the same write, and is refused (`409`) while the
account is gone or being deleted. A host restored with kubectl
(`spec.archive` removed by hand) gets its owner back at the next sync
that lists its server. An account you add again with the same name
finds its archived host and leaves it archived.

A `MeshiOSProfile` has no owner, and nothing goes with it. Cluster API
makes its `Cluster` the owner of a `MeshiCluster`, and its `Machine` that of a
`MeshiMachine`.

Every claimed host (`spec.consumerRef`), whoever claimed it, carries the finalizer
`meshi.zhurko.de/claimed`. The host controller puts it there, and takes it away with the
claim: a host that is deleted, alone or with its account, stays until its server [was given
back](hosts.md#when-the-host-or-its-account-is-deleted). Every `MeshiMachine` in a listed
namespace carries the finalizer `meshi.zhurko.de/machine`, until the cluster's system on its
server was stopped, or at once where it never had a server. meshi puts none on accounts, other
hosts, `MeshiHostDisks`,
OS profiles, `MeshiCluster`s and `MeshiMachineTemplate`s: deleting them is not held up by meshi. A local `MeshiUser` carries the finalizer
`auth.meshi.zhurko.de/credentials`: meshi deletes the user's
credentials before the object goes. A user deleted while meshi does
not run keeps the finalizer until meshi runs again or someone removes
it ([a user that cannot be deleted](authentication.md#a-user-that-cannot-be-deleted)).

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
  Hetzner's server IDs are numbers and appear as they are. The name
  never changes, also when the server is renamed at the ISP.
- **OS profiles** of your own take any Kubernetes object name but
  `layouts`, `users`, `userdata`, `firewalls` and `networks`, the names
  of ump's files. The API refuses those; a profile made with kubectl
  under such a name is `Invalid`. A published profile and one of your
  own may have the same name: lists say which is which.
- **Host titles.** The UI shows a host by its server's name,
  `status.provider.serverName`, with the object's name under it where
  the two differ, and the API sorts by it. Where the server's name is
  empty, as for a Robot server without a name, the host is shown by the
  object's name. Titles may repeat: two accounts can each have a
  `web-1`. Paths, keys and type-to-confirm use the object's name, which
  is unique in its namespace.
- **Local users** are named by whoever makes them: a lower-case
  DNS-1123 label of at most 63 characters (`alice`). The name is what
  the person types to sign in.
- **Provider users** are named `<provider id>-<user name>` at their
  first sign-in, lower-cased, with characters a name may not hold
  replaced: `github-octocat`, `corp-bob-example-com`. When that name is
  taken, or a `User` subject of a binding names it, 4 (then 8)
  hexadecimal digits of a hash of the subject are appended:
  `github-octocat-1a2b`.
- **Role bindings** take any object name; names of bindings in
  `auth.yaml`, and `bootstrap`, are reserved and refused by the API
  (`409`). Those of the first administrator are
  `first-administrator-user-admin` and `first-administrator-admin`, with
  8 hexadecimal digits behind them where such a name was taken.
- **Sessions** are named `s-` and a lower-case ULID:
  `s-01jf2k8q3v6zq3m0c1n9w4t7xb`. The keyring's keys are `k-` and a
  ULID.
- Every principal has a name, as `requestedBy`, the audit log's actor
  and `GET /api/v1/info` show it: `user:<user>`, `token:admin`,
  `token:viewer`, `proxy:<name>` (auth mode `none` behind a proxy that
  names people) or `anonymous`.

## Flags

The `meshi` binary's command line. The chart sets most of them from its
values ([the chart](helm.md#the-deployment)); `extraArgs` adds more.

`--database` runs meshi [without Kubernetes](install.md#without-kubernetes), with
a file or [with PostgreSQL](install.md#with-postgresql).
It changes some defaults, as the table says, and refuses four flags that
mean nothing there: `--kubeconfig`, `--leader-elect`,
`--leader-election-namespace` and `--cluster-namespaces`. Every other flag
works the same on both.

A word in front of the flags is a [command](#commands); without one,
meshi is the server.

| Flag | Default | What it does |
|---|---|---|
| `--database` | `$MESHI_DATABASE`, else none | `sqlite:<file>`: keep everything in this SQLite database, and reach no Kubernetes. The file is made when it does not exist, its directory is not. `postgres://<role>@<host>/<database>`: the same in a database on a PostgreSQL server ([the URL](install.md#the-url-of-the-database)), which has to be there; meshi makes the tables in it. With a password in the URL the flag is refused, and the variable is not. None: meshi keeps everything in Kubernetes. The flag with an empty value is refused; an empty variable counts as none |
| `--database-password-file` | none | the file with the password of the role on a PostgreSQL server: one line. meshi reads it for every new connection. Refused with SQLite, and beside a password in `$MESHI_DATABASE` |
| `--database-key-file` | the database's name with `.key` after it; none with PostgreSQL, where it has to be given | the file with the key that encrypts the secrets in the database; made when it does not exist, with PostgreSQL only for an empty database. Every meshi on one PostgreSQL database needs a copy of the same file. Keep a copy of it, apart from the backups of the database ([when it is lost](install.md#when-the-key-is-lost)). Refused without `--database`, and with an empty value |
| `--api-bind-address` | `:8080`; with `--database` `127.0.0.1:8080` | the address of the API and the UI, with its port. With `--database` meshi tries it before it makes or changes the database |
| `--health-probe-bind-address` | `:8081`; with `--database` `127.0.0.1:8081` | the address of the [health checks](#health-checks) with their details; `0` turns this port off, and `/healthz` and `/readyz` stay on the port of the API |
| `--metrics-bind-address` | `:8082`; with `--database` `127.0.0.1:8082` | the address of the Prometheus metrics; `0` turns them off |
| `--leader-elect` | `false` | elect a leader among the replicas; only the leader runs the controllers (the chart turns it on). Refused with `--database`: only one meshi at a time has a file open, and on a PostgreSQL server there is always an election |
| `--leader-election-namespace` | the pod's namespace | the namespace of the leader election Lease. Refused with `--database` |
| `--watch-namespaces` | all | comma-separated namespaces to watch for accounts, hosts and OS profiles |
| `--default-namespace` | `default`, or the first of `--watch-namespaces` | the namespace of meshi's accounts, hosts and OS profiles: new accounts and profiles that name none go there |
| `--cluster-namespaces` | none | comma-separated namespaces whose clusters may take servers of `--default-namespace` ([a listed namespace](cluster-api.md#list-a-namespace)). Without it meshi does nothing for clusters. meshi does not start with a namespace of the inventory in it (`--default-namespace`, `--watch-namespaces`), or with a database |
| `--multi-namespace` | `false` | show namespaces in the UI even while accounts, hosts and OS profiles are in one. Without it, the UI shows them once `--watch-namespaces` names several, or once the accounts, hosts and OS profiles a person may read are in several namespaces. `GET /api/v1/info` reports the result per person as `multiNamespace`. Changes no permission |
| `--default-sync-interval` | `15m` | the sync interval of accounts that set none; at least `1m` |
| `--max-concurrent-operations` | `4` | host operation steps that run at once. The acquisitions meshi asks for by itself take one fewer of them, all accounts together (at least 1), so that a person's request finds a worker |
| `--max-automatic-operations-per-account` | `2` | hosts of an account meshi acquires by itself at once; at least `1` ([acquisition](accounts.md#acquisition)) |
| `--acquisition-for-new-accounts` | `true` | accounts created through the API or in the UI that do not say have their hosts acquired before they are `Available`. One with an SSH key also has its servers [wait in the rescue system](accounts.md#what-a-new-account-starts-with): a host is `Available` only there, and meshi moves its server back after a restart. `false` turns both off for new accounts |
| `--ump-storage` | `https://ump.zhurko.de/dl` | the base URL of ump's storage, where meshi reads the published [OS profiles](profiles.md#the-storage) and the entries profiles name: `http` or `https`, with a host, and without an `@` (a user or a password), `?` or `#`. meshi starts without it; it is read at the first use: a look at the published profiles, or the check of a profile of your own |
| `--ump-rescue-version` | `2026.12.16` | the version of ump's rescue image an [install](hosts.md#installing-an-operating-system) loads from that storage: letters, digits, dots, hyphens and underscores, at most 64. Its installer must run detached (its manifest lists `install-run`); an image without that is refused before anything is written |
| `--auth-mode` | `token` | `token`, or `none` (every request is an admin's; only behind an authenticating proxy) |
| `--sign-in` | what the database has noted: `two-factor` for a new one, `token` for one from before this flag | how people sign in [without Kubernetes](install.md#sign-in-for-people): `two-factor`, with a password and the code of an app; `password`, without a second factor, and a password then has at least 15 characters; `token`, with the shared tokens. Several meshis on one PostgreSQL database read the same note. `two-factor` holds from then on, `password` while the flag is there, and `token` too where people have accounts already. A new database notes `token` when other machines may reach meshi without HTTPS. Refused without `--database`, with `--auth-config`, with `--auth-mode none` and with an empty value; `two-factor` and `password` also where a browser on the same machine cannot reach meshi at `localhost`, `127.0.0.1` or `[::1]` |
| `--tokens-dir` | `/etc/meshi/tokens`; with `--database` the directory `tokens` beside the database; with PostgreSQL none, as the tokens are in the database | the directory of the shared token files `admin` and `viewer` (auth mode `token`); may be empty with `--auth-config`, or on a database whose people have accounts, which a new one begins with then: no shared tokens. With `--database` meshi makes both files at a start that finds none, where the tokens are the way to sign in, and only in the directory beside the database. With PostgreSQL it makes them in the database; a directory that is named takes the place of these, and needs the same files on every machine |
| `--auth-config` | none | the path of [`auth.yaml`](#authyaml); none: shared tokens only, and with `--database` what `--sign-in` says. A directory is refused; a missing file means shared tokens only, as far as there are any, until it appears |
| `--allowed-hosts` | none | comma-separated host names and addresses the API answers for; others get `421`. None: the check is off (the chart always sets it) |
| `--trusted-proxies` | none | comma-separated CIDRs or addresses of proxies whose `X-Forwarded-For` names the client's address |
| `--node-addresses` | none | comma-separated IP addresses of the machine that meshi's container runs on, which it does not see itself, and of others whose root can take any role, such as those of the other meshis on a PostgreSQL server: [a terminal](security.md#meshis-own-server) there takes the role `admin` in all namespaces. The chart gives it the pod's node while terminals are on |
| `--proxy-user-header` | none | auth mode `none` only: the header in which a trusted proxy names the person, for the audit log and `requestedBy`; it gives no role. Needs `--trusted-proxies` or `trustedProxies` in `auth.yaml` |
| `--system-namespace` | the pod's namespace; with `--database` `meshi` | meshi's own namespace: users, role bindings, sessions and sign-in Secrets. Outside a pod and without `--database`, `--auth-config` needs it |
| `--ui-dir` | the embedded build | serve the UI from this directory (development) |
| `--kubeconfig` | `$KUBECONFIG`, else the pod's service account | the cluster to work in, outside a pod. With `--database` meshi looks at none of these, and refuses the flag |
| `--zap-log-level` | `info` | `debug`, `info`, `error`, or a number for more detail |
| `--zap-devel` | `false` | development logging: console lines, debug level |
| `--zap-encoder` | `json` | `json` or `console` |
| `--zap-stacktrace-level` | `error` | the level from which log lines carry a stack trace |
| `--zap-time-encoding` | `epoch` | `epoch`, `millis`, `nano`, `iso8601`, `rfc3339` or `rfc3339nano` |
| `--version` | | print the version and exit |

The service of the deb and rpm packages gets `--database` as
`MESHI_DATABASE` and the others as `MESHI_ARGS`, both from
`/etc/meshi/meshi.env` ([settings](install.md#with-a-package)).

One more environment variable is for the image: `MESHI_CONTAINER` says that
meshi runs in a container. An address like `:8080` is then the container's
own, and does not count as one that other machines reach (`--sign-in`). The
image sets it to `true`. Set it in an image of your own, with `--database`,
too.

`meshi -h` prints the flags. A flag meshi cannot use stops it at start with
exit code 2 and a message that names the flag. A database it cannot open
stops it with exit code 1 and one line that says why and what to do. When a
PostgreSQL server does not answer, or does not let meshi in, a start tries again
for a minute before that.

One end with the code 1 is as it should be: with PostgreSQL, a leader that could
not renew its Lease for 75 seconds, or finds that the database has lost changes,
ends at once, so that no other one leads beside it. Its last lines say `meshi ends
at once, for it has lost the lead; its service starts it again`. Let whatever runs
meshi start it again after every end, as the unit of the packages does.
Accounts sync two at once; there is no flag for it.

`--zap-log-level` 8 and above make client-go log the bodies of its
requests to the Kubernetes API and their answers, Secrets included; with
`--database` too, where the requests stay in the process.
Keep production at `info` or `debug`; the audit log is written whatever
the level.

## Commands

`meshi <command> [arguments] [flags]` does one thing on the database of a
meshi [without Kubernetes](install.md#commands), whether that meshi runs
or not. The table is about a database in a file; [below it](#commands-on-a-postgresql-server)
is what differs on a PostgreSQL server. Where meshi runs on Kubernetes, a command refuses and prints the
`kubectl` line that does the same.

| Command | What it does | `--yes` |
|---|---|---|
| `meshi help [command]` | lists the commands, or says more about one | |
| `meshi version` | prints the version, as `--version` | |
| `meshi token show admin\|viewer` | prints the shared token of the role. Refused when the role is off, or when the file holds only the SHA-256 of a token. Where people sign in with accounts of their own meshi has made no token: the command says so, and names the ways on ([a token for a script](install.md#a-token-for-a-script)) | |
| `meshi token rotate admin\|viewer` | makes a new random token of 64 hexadecimal digits. The old one ends within seconds, with the sessions that were made with it. It does not print the new one: `token show` does. A role that had none is on from then on, also where people sign in with accounts of their own | when the role has a token, and when meshi is stopped and nobody named its `--tokens-dir` |
| `meshi user list` | prints the users with their states, their roles with the namespaces, where they come from and the last sign-in. A role that a user has only through a group of a provider is not in it | |
| `meshi user initial-password` | prints the first administrator's one-time password while it is valid ([the first administrator](authentication.md#the-first-administrator)). Once it was used or has run out, it says so and names the command that makes a new one. Refused where people sign in with the shared tokens | |
| `meshi user reset-password NAME --reason WHY` | gives a local user a new one-time password and prints it, ends the user's sessions, and a lockout too, and lets an inactive user sign in again ([resets](authentication.md#resets)). With `--reset-mfa` it also removes TOTP and the recovery codes | always |
| `meshi user enable NAME` | lets a disabled or inactive user sign in again ([user states](authentication.md#user-states)) | |
| `meshi secret set NAME KEY` | writes a value from the standard input, of at most 1 MiB, into a Secret of meshi's own namespace, for the `clientSecretRef` of an [identity provider](authentication.md#identity-providers). One line break at the end does not count. meshi uses it within 5 minutes. meshi's own Secrets and those of accounts are refused | when the key has another value |
| `meshi host forget-key NAMESPACE/NAME` | removes a server's recorded SSH host key, after it has said which one it is, and the one that the server's own login saw; the next login records the key that it finds ([host keys](accounts.md#host-keys)). Refused while an operation on the host runs or waits, and while the [server's own login](#hostlogin) names a host key: set that login again | always |
| `meshi keyring rotate` | makes new session keys and ends every session ([rotating the keyring](authentication.md#rotating-the-keyring)) | always |
| `meshi database backup FILE` | writes a copy of the database to a new file, as it is at that moment, with mode `0600`. The key and the shared tokens, where there are any, are not in it: it says which key it needs and where they are. While a `rotate-key` is under way it waits for the end, 10 seconds at most. It ends with 1, with the backup written, when the key file does not have the key ([back up and restore](install.md#back-up-and-restore)) | |
| `meshi database restore FILE` | puts a backup, or the copy from before an [update](install.md#update-and-go-back), in the place of the database, after it has checked it, its version and the key file. Only while meshi is stopped. The database until then is kept as `<database>.before-<time>`, and so is a write-ahead log that lies there without its database. It takes out of it when servers were last found waiting in the rescue system, and says so ([why](install.md#servers-that-waited-at-the-backup)) | when there is a database |
| `meshi database rotate-key` | puts a new key in front of the key file, encrypts every secret with it, and removes the keys that nothing needs any more ([a new key](install.md#give-the-database-a-new-key)) | always |
| `meshi database forget-key` | for a [lost key](install.md#when-the-key-is-lost): deletes the secrets that no key in the key file opens, and nothing else, and makes a new key file when there is none. Only while meshi is stopped. It lists by name what is lost, and refuses when the key file has the key, when the file belongs to another database, when a file beside it has the key, and when one of them may have it and cannot be read. The database until then is kept as `<database>.before-<time>` | when there are secrets; at a terminal it asks for the word `forget` |
| `meshi database check` | reads the whole database and prints whether it is in order, its size, its version and the one this meshi knows, what it holds, and which key encrypts how many secrets | |

The last column says when a command asks first. At a terminal it asks,
and goes on after `y`, or after the word that it asks for. Without a
terminal it changes nothing, says what it would do, and ends with 1;
`--yes` lets it go on.

| Flag | What it does |
|---|---|
| `--database` | the database, as for the server: `sqlite:<file>` or `postgres://<role>@<host>/<database>`, else `$MESHI_DATABASE`, else the `MESHI_DATABASE` in `/etc/meshi/meshi.env`, the settings of the packaged service |
| `--database-password-file` | as for the server, for a PostgreSQL server |
| `--database-key-file`, `--tokens-dir`, `--auth-config`, `--system-namespace` | what the server was started with, where it is not the default. With the database from `/etc/meshi/meshi.env` they come from `MESHI_ARGS` there, unless you give them. Needed only while meshi is stopped, as one that runs uses its own; with PostgreSQL always. Without `--auth-config`, a database that has noted `two-factor` ([`--sign-in`](#flags)) is taken for one without an `auth.yaml`, and the commands say so; with any other, `user reset-password` and `user enable` are refused then, and `user list` takes the default of 90 days for `users.inactiveAfter`. `user list` leaves out the roles that `auth.yaml` gives. Without `--tokens-dir` the token commands use the directory `tokens` beside the database, and `token rotate` says so. A command makes no key file: where there is none of that name, it is refused. Only `database forget-key` makes one |
| `--yes` | do what cannot be undone without asking |
| `--reset-mfa` | `user reset-password`: also remove the second factor |
| `--reason` | why, 3 to 500 characters, for the audit log. `user reset-password` needs it, `user enable` takes it |

What a command shows is on the standard output, and everything else on
the standard error, so that `TOKEN=$(meshi token show admin)` gets the
token only. The exit code is 0 when it is done, also when there was
nothing to change; 1 when it failed, or needed a yes and got none; and 2
when it cannot be meant as typed.

### Commands on a PostgreSQL server

A command opens the database itself there, beside every meshi that runs, and
needs no running one. It is for the user whom the key file belongs to, and for
root, who goes on as that user. No command makes tables or brings them up to
date: it says to start the service first.

| Command | What differs |
|---|---|
| `meshi token show`, `meshi token rotate` | the tokens are in the database, unless `--tokens-dir` names a directory. A new one has 48 letters and digits, and counts for every meshi |
| `meshi database check` | says also which server it is and whether it is a standby, how the way there is protected, when a write is safe (`fsync`, `synchronous_commit`, `synchronous_standby_names`), how far its clock is off, which meshis are connected, which key a backup needs, how far a change of the key is and who lacks the new one, which keys in the key file nothing needs, with their lines, what rights the role has beyond what it needs, and whether the database may have lost changes. It reads every row and opens every secret |
| `meshi database backup FILE`, `meshi database restore FILE` | change nothing, and end with 1: they print the lines for `pg_dump`, `psql` and `pg_restore`, for this database ([back up and restore](install.md#back-up-and-restore-with-postgresql)) |
| `meshi database rotate-key` | takes two runs, as each machine has a copy of the key file, and says which one it is. The first adds a new key to the file here, below the others, and nothing uses it yet. The second has that key seal and encrypts every secret with it again, once the file was copied to every machine. It is refused, also with `--yes`, while a meshi is connected that lacks the key, and for 30 seconds after the server was started again, one of its processes has crashed, or another one has taken over. After a run that was cut off, the next one goes on, on any machine. No key leaves the files by itself ([a new key](install.md#a-new-key-with-postgresql)) |
| `meshi database forget-key` | runs while no meshi is connected, and names the machine of one that is, or of the one that has led last and was not stopped in order: that one it waits for, 90 seconds after its last sign. For 30 seconds after a start of the server it waits by itself. It refuses when nothing is encrypted with the key yet, as another machine has it then. It keeps no copy of the database, and prints the line for a backup before it asks. The new key file has to go to every machine before its meshi starts. The shared tokens go too ([a lost key](install.md#when-the-key-is-lost-with-postgresql)) |

`--new-key=ID` with these two names a key whose line you have added to the key file
yourself, where [a tool provides that file](install.md#where-a-tool-provides-the-key-file)
or meshi may not write it. ID is what `meshi database check` calls the key: 8
hexadecimal digits, and not the key. With `rotate-key` it is always the first run.
With a database in a file it is refused, as meshi makes the key itself there.

## Audit events

meshi writes one JSON line per event to its stderr, from the logger
`audit`, always, in both auth modes. [Security](security.md#the-audit-log)
shows a line and says what is never recorded.

| Field | Description |
|---|---|
| `time` | when, in UTC |
| `event` | the event's name, below |
| `outcome` | `success` or `failure` |
| `actor` | `name` (the principal's name, `kubernetes:<field manager>` for a change made with kubectl, `os:<user>` for one made with a [command](#commands), with the number where meshi finds no name for the user, or `meshi:<component>`), `kind` (`User`, `Token`, `Proxy`, `Anonymous`, `Kubernetes`, `OSUser` or `System`), `method`, `provider`, `session`; for a command that was run with sudo, `sudoUser`: who used sudo, which meshi has from the command and cannot check |
| `source` | `address`: the client's address, the peer or from `X-Forwarded-For` of a trusted proxy |
| `requestID` | the request's ID, 16 hexadecimal digits; error pages show it as the reference |
| `target` | `kind` (`MeshiUser`, `MeshiRoleBinding`, `MeshiSession`, `MeshiAccount`, `MeshiHost`, `MeshiOSProfile`, `Secret`, `Provider`, `Token`, `Database`), `namespace`, `name` |
| `reason` | a code, or the reason a person gave; for a command without one, its name, such as `meshi token rotate` |
| `details` | more facts, never a secret: `method`, `provider`, `count`, a binding before and after; for `api.write`, a host action's `action`, `force` and `params`, a cancel's `id` and `action`, and an account's `sshKey` (`set`, `generated`, `replaced`, `rotated`, `removed`) and `password` (`set`, `replaced`, `removed`) and `account`, and a host's `login` (`set`, `replaced`, `removed`), `loginAuth`, `loginUser`, `loginPort` and `hostKey`; for `operation.*`, the operation's `action`, `operationID`, `requestedBy`, `force`, `params`, `message`, and `step` and `cleanup` for several steps, and `login` (`removed`) where the host's own login was removed as the operation ended |

Events that meshi's controllers record (`operation.*`), those of
commands and `database.changes-lost` have no address as `source` and no
`requestID`.

| Event | When |
|---|---|
| `audit.started` | meshi starts |
| `audit.stopping` | meshi stops |
| `auth.login.success` | a sign-in, with method and provider |
| `auth.login.failure` | a failed sign-in, with the code as `reason` |
| `auth.mfa.success` | the code step of a local sign-in passed; or a person proved their second factor [again](authentication.md#asking-again-for-the-second-factor), then with the person and their session as the actor. `details` has the `factor` (`totp`, or `provider` with the `provider`), and what it was for (`for`, `host`) as the page gave it |
| `auth.mfa.failure` | it failed; `reason` `wrong_code`, `code_used`, `locked`, or `too_many_codes` when meshi takes no code in this session any more |
| `auth.recovery_code.used` | a recovery code was used |
| `auth.mfa.enrollment.started` | a user began to set up a new app right after a sign-in with a recovery code (`after` `recovery_code` in `details`), or was refused |
| `auth.mfa.enrolled` | a user set up TOTP; `after` `recovery_code` in `details` where it followed such a sign-in |
| `auth.mfa.reset` | a user-admin, the credential-reset annotation or `meshi user reset-password` removed a user's TOTP |
| `auth.recovery_codes.renewed` | a user made new recovery codes |
| `auth.password.changed` | a user changed their password |
| `auth.password.reset` | a user-admin, the credential-reset annotation or `meshi user reset-password` reset a password |
| `auth.lockout` | a local user was locked after failed sign-ins |
| `auth.unlock` | a user-admin unlocked a user |
| `auth.token.failure` | a failed bearer token: the first 10 per address and minute one by one, the rest with `count` |
| `auth.tokens.changed` | a token file appeared, changed, went away or was refused (`too_short`, `invalid`), with the first 8 hex digits of the token's SHA-256 while the role is on |
| `auth.token.rotated` | `meshi token rotate` made a new shared token; the role is the `target`. `auth.tokens.changed` follows when meshi has read it |
| `auth.session.failure` | a session cookie that failed its check, or came without [its page's value](security.md#over-http-the-value-of-the-page) (`reason` `page_value_required`), counted as `auth.token.failure` |
| `auth.unavailable` | the keyring or a user's Secret could not be read; once a minute while it lasts |
| `auth.token.session` | a shared token was exchanged for a UI session |
| `auth.throttled` | an address refused with `429 too_many_failures`, for failed authentications or for too many provider sign-in starts (`kind` `address` or `provider_start`); the first refusals one by one, then a count |
| `auth.provider.tested` | a user-admin ran a test sign-in |
| `auth.identity_conflict` | a provider sign-in met an email pinned to another subject |
| `auth.config.loaded` | `auth.yaml` was read, with its SHA-256 and the settings below their floor. Without a file, at the start: the settings that meshi has built in, with `built-in` as `target` and `secondFactor` in `details` |
| `auth.config.rejected` | `auth.yaml` was refused, with the reason |
| `auth.external-change` | a user or binding was created, changed or deleted outside meshi's API, with the field manager |
| `session.created` | a session was made |
| `session.ended` | a session ended, with the [reason](#session-end-reasons). Of one that ended with `credentials_changed` or `mfa_required` it comes when the record goes, about five minutes later |
| `session.mac_invalid` | a cookie named a session record that fails its MAC: written or copied outside meshi; one per request, while the log's WARNING comes at most once a minute with `skipped` |
| `user.created` | a user was made: by a user-admin, at a provider sign-in, or the first administrator |
| `user.updated` | a user's name for display or email changed, or all its sessions were ended (`change` `signed-out`) |
| `user.deleted` | a user was deleted |
| `user.disabled`, `user.enabled` | a user was disabled or enabled, with the reason |
| `user.deactivated` | a user was marked inactive after `users.inactiveAfter` |
| `user.reactivated` | a user-admin, a reset with the annotation or with `meshi user reset-password`, or `meshi user enable` reactivated an inactive user |
| `binding.created`, `binding.updated`, `binding.deleted` | a role binding changed through the API, or meshi made or deleted one of the first administrator (actor `meshi:bootstrap`), with the binding before and after |
| `keyring.created` | a replica made the keyring |
| `keyring.rotated` | the leader added a key and removed retired ones; key IDs only |
| `keyring.replaced` | `meshi keyring rotate` made a new key and removed all the others; key IDs only. One `session.ended` (`key_retired`) for each session follows |
| `bootstrap.created` | the first administrator's one-time password was made |
| `bootstrap.used` | it was used |
| `bootstrap.expired` | it expired unused |
| `access.denied` | a `403`, and a `404` for a namespace the caller cannot read, with permission, namespace and path; `reason` `second_factor_required` for a change that needs [a second factor again](authentication.md#asking-again-for-the-second-factor); CSRF refusals at most 10 per address and minute, then a count |
| `account.key.registered` | a sync registered the public half of an account's key at the ISP (actor `meshi:account-controller`, kind `System`); the account is the `target`, and `details` has its `type`, the key's `name` at the ISP and its `fingerprintSHA256`. A key that the ISP had already, and a try that failed, make none, nor does a key that an `acquire-rescue` or an `install` registers |
| `api.write` | a write to accounts, hosts and OS profiles, done or not: method, path, target, status. An allowed check of a profile or of an install (`?dryRun=true`) writes nothing and leaves none, and a profile's event never holds its YAML, nor an install's its machine configuration. An archive's `reason` is the reason the person gave; a refused one has the error code. For a host action, its `action`, `force` and `params` in `details`. For a host's own login, what the request does to it (`login`: `set`, `replaced`, `removed`), and for one that is set `loginAuth`, `loginUser`, `loginPort` and `hostKey` (a fingerprint), never the password or the key. For an account's inspection, `sshKey` (`set`, `generated`, `replaced`, `removed`) and `password` (`set`, `replaced`, `removed`) in `details`, never a value; for its acquisition, `acquisition` (`on`, `off`); for `acquisition.rescue`, `rescueRequired` (`on`, `off`, `not answered`), `trustFirstHostKey` and `newServers` (`on`, `off`), for a patch only what it changed, with `rescueRequiredBefore`, `trustFirstHostKeyBefore` and `newServersBefore`; `force` (`true`) for another key while servers of the account still let the old one in; for the registration of its key at the ISP, `registerKey` (`on`, `off`), when the account is created with inspection settings and when a patch changes it; and `account` (its namespace and name) when it is created with inspection settings. A new key (`POST .../ssh-key`) records `sshKey: rotated` when it replaced the key in `<name>-ssh`, else `sshKey: generated`. |
| `disks.decided` | a person saved a decision about a server's disks through the API, or a release with `disks=free` wrote one (the actor `meshi:host-controller`, with `operationID` and `requestedBy` in `details`), or the account's rule for new servers did (that actor, `requestedBy` `meshi`, `reason` `new server`); `details` has `way`, `allow`, `source`, `free`, `hash`, how many things are lost (`lost`), how much they hold (`lostUsed`, bytes) and up to 20 of their names (`lostNames`, then `and 14 more`); never a folder's name, never the note |
| `disks.decision-removed` | a person took a decision back through the API, or a release with `disks=ask` did (as above), or the server of a decision by the account's rule is no new one any more (as above); `details` as for `disks.decided`, of the decision taken back |
| `giveback.ordered` | a claimed host is [to be given back](hosts.md#giving-a-claimed-host-back) (actor `meshi:host-controller`, kind `System`), once for each order, as the host controller first sees it. `details` has the `consumer` whose claim it is, `disks` (`Erase` or `Keep`), and what the order says of itself: `by`, `at`, `provisioned` and `thenHold`. Who wrote it is in the cluster's own audit log |
| `giveback.given-up` | a person gave up on it (`giveUp`); `details` has the `consumer`, the `operationID`, and as `message` what is known of the disks. `giveback.ended` follows |
| `giveback.ended` | the claim ended (that actor); `details` has the `consumer`, the `operationID`, whether the disks were `erased` and the host is `held` (`true` or `false`), and as `message` what became of the disks. Where meshi was stopped right after the claim ended, it may come twice |
| `host.claimed` | a [machine of a cluster](cluster-api.md#which-server-a-machine-gets) took a host (actor `meshi:cluster-machines`, kind `System`); the host is the `target`, and `details` has the `consumer`, `clusters/first-abc`. Its installs have the events of operations, and `giveback.ordered` says when it is to go back |
| `host.consumer-gone` | a claimed host's machine is gone (that actor), once each time that meshi finds it; `details` has the `consumer` and as `reason` that of the condition [`ConsumerFound`](#meshihost-conditions). Nothing was done to the server |
| `api.read` | a read, with `audit.reads: true` only |
| `shell.opened` | a person opened [a terminal](security.md#the-terminal) on a host, or it did not open: then the `outcome` is `failure`, and the `reason` is the `problem` or the end's reason that [the API](api.md#a-terminal-on-a-host) gives (a missing right is `access.denied`). `details` has the terminal's `id`; `user`, `address`, `port`, `hostKey` and whose `login` it is (`rescue`, `host`, `installed`, `account`); `with`, the fingerprint of the key, `password`, or `none` where the server asked for nothing; `looked`, whether the person confirmed the host key `now` or somebody did `before`; the kind of second `factor` (`code`, `sign_in`) and when it was given (`factorAt`); meshi's own address and port of the connection (`localAddress`); and `endsAt`, the latest end. Each as far as it was known |
| `shell.closed` | an open terminal ended; `reason` as the API gives it, and in `details` its `id`, the `duration`, and how many bytes went each way (`bytesToServer`, `bytesFromServer`). It is missing where meshi was killed or crashed, and may be where a leader of several [on PostgreSQL](install.md#when-another-server-takes-over) ended at once while something held the terminal |
| `operation.succeeded` | an operation on a host went through; recorded by the host controller (actor `meshi:host-controller`, kind `System`) when the host's history gets the entry, so not for meshi's own `refresh` and `inspect`, nor for an `acquire` of its own that was no longer due. `details` has as `reason` why meshi asked for a move by itself (`restarted`, `new server`), and for an `acquire-rescue`, whichever way it ended, `then` (`back` or `wait`) and `hard` (`true` or `false`), also where the request did not name them, and `clean` where meshi knows how the server's own system ended before the rescue system started: `true` where it shut down, `false` where it was cut off |
| `operation.failed` | an operation failed, was refused or was interrupted; for meshi's own requests, only the first of failures that repeat |
| `operation.cancelled` | an operation was cancelled, or a waiting request withdrawn |
| `secret.set` | `meshi secret set` wrote a value into a Secret; `details` has the `key`, and as `change` what it did, never the value |
| `host.key.forgotten` | `meshi host forget-key` removed a host's recorded SSH host keys; `details.hostKey` is the fingerprint of the one that the account's login recorded, `details.loginHostKey` of the one that the host's own login saw, each where there was one |
| `database.key.added` | the first run of `meshi database rotate-key` on a PostgreSQL server: there is a new key, which nothing uses yet. `details` has its ID as `keyID`, and as `sealKeyID` that of the key which seals until the second run |
| `database.key.rotated` | `meshi database rotate-key` made a new key for the secrets in the database; key IDs only. On a PostgreSQL server that is the second run, and `details` has the ID as `keyID`, how many `secrets` were encrypted again, and as `unneeded` the keys that can leave the key files; with the `outcome` `failure` the new key seals, and the rest waits for the next run |
| `database.key.forgotten` | `meshi database forget-key` deleted the secrets of a [lost key](install.md#when-the-key-is-lost); `details` has the IDs of the lost key as `keyID` and of the new one as `newKeyID`, how many `secrets` there were, and as `kept` the file with the database until then, which there is none of on a PostgreSQL server. With the `outcome` `failure` that server did not say whether it is stored |
| `database.changes-lost` | the database on a PostgreSQL server [may lack its last changes](install.md#when-another-server-takes-over), as another server has taken over, or a backup was put back (actor `meshi:database`, kind `System`). One of the processes on the database notices it first, a meshi or a command, and only that one records it, once for each loss. `details` has when it was as `lostAt`, by the clock of the database, as `message` why, and as `lastChangeAt` the time of the last change that is not lost, if the database knows it. At a start it can come before `audit.started` |
| `database.restored` | `meshi database restore` put a backup in the place of the database; `details` has `from`, and as `kept` the file with the database until then |

`operation.*` events name the host as `target` and never the requester
as the actor: a kubectl request's `requestedBy` is not checked.
`details.message` has the operation's message, cut to 256 characters.
For an operation of several steps, `details.step` is the step it ended
at and `details.cleanup` how its cleanup went: `none` (it succeeded),
`done`, `did not finish at <step>`, `did not start` (the action's
cleanup named steps it does not have, or too many) or `unknown action`
(the action no longer runs in steps, as after a downgrade). An `install`
that reached the decision about the disks adds `decision` (its hash),
`way`, and how many things it loses (`lost`) and how much they hold
(`lostUsed`, bytes). An `install` that removed the host's own login adds
`login`: `removed`. Where meshi was stopped right after it removed the
login, the event does not say so. The login of a host that somebody
archived with kubectl goes without an audit event; meshi's log says it.

## Health checks

meshi answers two questions, each on two ports. They need no sign-in.

| Question | On `--api-bind-address` (8080), for anybody | On `--health-probe-bind-address` (8081), for whoever runs meshi |
|---|---|---|
| `GET /healthz`: does it run? | `200 ok` | `200 ok` |
| `GET /readyz`: can it serve people? | `200 ok`, or `503 not ready`, and nothing more | `200 ok`, or `500` with the checks and which of them failed. `/readyz?verbose` always lists them, and `/readyz/<check>` asks one and says why it failed |

A load balancer, or a program that watches over meshi, asks `/readyz` on
the port of the API. With `ok` people can use this meshi. With `not ready`
send them to another replica, if there is one. There is no need to start
that meshi again: it says `ok` by itself when the reason is gone. The
reason is in its log
([troubleshooting](troubleshooting.md#readyz-says-not-ready)).

- **Each replica answers for itself**, whether it leads or not. Both
  ports have the same checks.
- **On the port of the API the answer comes within 3 seconds.** A check
  that takes longer has failed. The answer is up to one second old: the
  checks run once in that time, however many ask.
- **The port 8081 has no such limit.** It runs the checks for each
  request, and one that hangs holds the answer up for as long as it does:
  who asks there needs a limit of their own.
- **Any host name goes**, also one that is not in `--allowed-hosts`, as a
  load balancer asks by address.
- **Only these two paths**: `/readyz/` and `/readyz/<check>` are `404` on
  the port of the API.

| Check | It passes |
|---|---|
| `ping` | always |
| `cache` | once meshi has read its objects into memory. It goes on to pass while the Kubernetes API does not answer: what is in memory can still be seen, and changes fail. The leader ends then after some seconds, as it cannot keep its Lease, and starts again |
| `api` | while meshi listens on the port of the API |
| `auth` | with `--auth-config`: once meshi has read `auth.yaml` and tried to turn sign-in sessions on. Before that it would sign out who comes with one. With `--auth-mode none`: once it has read the file, as the audit log names nobody behind a proxy that only the file trusts before that |
| `database` | with `--database`: while meshi can read the database. It need not be able to write. With PostgreSQL it fails too while the key file here lacks the key that the database encrypts with |

So `ok` does not say that changes can be saved. While they cannot, as with
a full disk or a Kubernetes API that does not answer:

- **The shared tokens go on to work** and show what meshi has read: in the
  API, and in the UI when [sign-in sessions](authentication.md#sessions)
  are off.
- **Sign-in sessions end soon.** That somebody is active is a change too.
  When meshi cannot store it, it signs people out 15 minutes
  (`sessions.idleTimeout`) after the last activity that it could store,
  also in the middle of their work. A new session is a change as well, so
  nobody can sign in until changes can be saved again. With PostgreSQL the time
  in which meshi could not reach the server does not count, as long as the same
  meshi goes on to run; the leader [does not](install.md#when-another-server-takes-over).

`meshi_database_errors_total` of the [metrics](#metrics) counts what could
not be saved in the database: watch that beside `/readyz`. Nor does `ok`
say that the ISPs answer, or that the accounts are synced: the metrics and
the accounts' [conditions](#meshiaccount-conditions) do.

## Metrics

meshi serves Prometheus metrics on `--metrics-bind-address`:
controller-runtime's (reconciles, work queues, the Go runtime) and its
own.

| Metric | Type | Labels | What it says |
|---|---|---|---|
| `meshi_api_event_streams` | gauge | `kind` (`session`, `token`, `anonymous`) | event streams open |
| `meshi_api_token_uses_total` | counter | `role` | requests and sign-ins with a shared token; alert on the admin token as break-glass |
| `meshi_audit_write_errors_total` | counter | | audit events that could not be written; meshi goes on serving, so alert on it |
| `meshi_auth_config_valid` | gauge | | 1 when the last read of `auth.yaml` was valid or found no file; 0 when it was refused and the last valid one stays in use |
| `meshi_auth_config_below_floor` | gauge | `setting` | 1 for each setting weaker than its floor |
| `meshi_auth_token_files` | gauge | `role`, `state` (`ok`, `verifier`, `missing`, `too_short`, `invalid`) | 1 for the current state of each shared token, in its file or in a PostgreSQL database |
| `meshi_auth_throttled_total` | counter | `kind` (`address`, `user`, `provider_start`) | requests refused with `429 too_many_failures` |
| `meshi_auth_sign_ins_total` | counter | `method`, `provider`, `result` (`success`, `failure`) | sign-ins |
| `meshi_auth_failures_total` | counter | `method` (`oidc`, `github`, `local`, `token`, `session`), `reason` (an error code) | failed authentications |
| `meshi_auth_lockouts_total` | counter | | local users locked |
| `meshi_auth_sessions` | gauge | `method` | sessions, as the leader counted them at its last clean-up (every minute) |
| `meshi_auth_keyring_stale_seconds` | gauge | | 0 while the keyring is read, else the seconds since the last good read: a replica without a keyring serves no sessions |
| `meshi_auth_keyring_newest_key_age_seconds` | gauge | | the age of the newest key; it drops when the leader adds one |
| `meshi_auth_provider_ready` | gauge | `provider` | 1 when an identity provider is ready, 0 while its button shows Unavailable |
| `meshi_auth_provider_client_secret_expiry_timestamp_seconds` | gauge | `provider` | when the client secret expires (`clientSecretExpires`, the end of that day in UTC); absent when not set |
| `meshi_hosts_disks` | gauge | `word` (`has-data`, `cannot-tell`, `old-system`, `blank`, `not-looked`) | hosts, not archived, by what is on their disks; counted from the cache when Prometheus asks |
| `meshi_hosts_disks_free` | gauge | `reason` (`Blank`, `Freed`, `Policy`, `Undecided`, `Decided`, `KeepsData`, `Changed`, `RunOut`, `NotLooked`) | hosts, not archived, by the reason of their condition `DisksFree`; `Undecided`, `Changed` and `RunOut` wait for a person |
| `meshi_hosts_rescue` | gauge | `state` (`Ready`, `Moving`, `NoAnswer`, `NotThere`) | hosts, neither archived nor `Missing`, by [where their servers are, seen from the ISP's rescue system](hosts.md#what-the-host-says): all of the accounts that require it, and of the others those that somebody moved there or asked to move |
| `meshi_hosts_give_back` | gauge | `state` (`Stopping`, `Erasing`, `Waiting`) | claimed hosts, not archived, that are [being given back](hosts.md#giving-a-claimed-host-back), by how far that is. One that stays `Waiting` needs a person |

With `--database` there are these too:

| Metric | Type | Labels | What it says |
|---|---|---|---|
| `meshi_database_size_bytes` | gauge | `file` (`database`, `log`) | the size of the database's file, and of its write-ahead log. With PostgreSQL only `database`, the size of the whole database on the server |
| `meshi_database_request_duration_seconds` | histogram | `type` (`read`, `write`) | how long the database took for meshi's requests; the streams of changes do not count |
| `meshi_database_errors_total` | counter | `type` | requests that the database itself failed, as with a full or broken disk, or did not answer in time, and readiness checks that could not read it; meshi's log has the causes. A request that meshi refuses, such as a conflict, does not count |
| `meshi_database_last_write_timestamp_seconds` | gauge | | when the last write succeeded; absent until the first one since the start |

And with PostgreSQL:

| Metric | Type | Labels | What it says |
|---|---|---|---|
| `meshi_database_lock_wait_seconds` | histogram | | how long each write of this meshi waited for the one before it, of whichever meshi |
| `meshi_database_listening` | gauge | | 1 while a connection hears at once of what the other meshis write. While it is 0 this meshi looks for them itself, every second to every five seconds |
| `meshi_database_history_changes_total` | counter | | how often this meshi found the database on another server, started again or put back from a backup, so that it read everything anew |

Good alerts: `meshi_audit_write_errors_total` increasing,
`meshi_auth_keyring_stale_seconds > 300`, `meshi_auth_config_valid ==
0`, `meshi_auth_provider_ready == 0`, a client secret that expires
within 14 days, and any use of the admin token where people sign in as
themselves. With a database also `meshi_database_errors_total`
increasing, and a last write that is older than a few times the shortest
sync interval: every sync writes the account's status. With PostgreSQL only one
meshi syncs, so take the newest last write of all of them.

## Error codes

Every error of the API is `{"error": {"code", "message"}}`, with
`reason` on a `401 session_ended` and on the two `403` of the second
factor, `permission` and `namespace` on other `403`, and `rules` on a `422 password_policy` ([API](api.md#errors)).

| Code | HTTP | When |
|---|---|---|
| `bad_request` | 400 | malformed JSON, an unknown field, a bad query; with 426, a request to [a terminal's path](api.md#a-terminal-on-a-host) that is not the handshake of a WebSocket |
| `unauthorized` | 401 | no credentials |
| `invalid_token` | 401 | a bearer token that is no shared token |
| `invalid_session` | 401 | a session cookie that is malformed, has a wrong secret or names a record that fails its MAC; a sign-in step whose step cookie is missing, forged or expired, or whose person got another password or app meanwhile |
| `session_ended` | 401 | the session ended; `reason` says why |
| `page_value_required` | 401 | with an `http` publicURL, the cookie of a local user's session or sign-in step without the value of its page in `X-Meshi-Page`, or with a wrong one |
| `invalid_credentials` | 401 | a local sign-in or a change of one's own credentials failed: wrong password or code, unknown or locked user. The answer never says which. With the `reason` `clock`: the code that is to confirm a new app is right for another time, up to 10 minutes away |
| `user_disabled` | 401 | a local sign-in of a disabled user |
| `user_inactive` | 401 | a local sign-in of an inactive user |
| `forbidden` | 403 | a permission the caller lacks, named with its namespace; also a cross-site change, a sign-in or sign-out from another origin, and [a terminal](api.md#a-terminal-on-a-host) from another origin or for a shared token |
| `escalation` | 403 | a change that would give someone a permission the caller lacks |
| `self_grant` | 403 | a change of a binding that names the caller |
| `csrf_header_missing` | 403 | a change without a bearer token and without `X-Meshi-CSRF: 1` |
| `second_factor_required` | 403 | the change lets somebody in or gives a right, and came without a ticket in `X-Meshi-Factor` that counts; `reason` `code` or `sign_in` says how to get one ([API](api.md#a-second-factor-again)) |
| `second_factor_unavailable` | 403 | meshi cannot check a second factor of this caller, or takes no code in this session any more; `reason` says why ([API](api.md#a-second-factor-again)) |
| `not_found` | 404 | no such object, or one in a namespace the caller cannot read; a sign-in route while sessions are off |
| `method_not_allowed` | 405 | a known path, another method; `Allow` names the methods it takes |
| `conflict` | 409 | already exists, a stale `resourceVersion`, a configuration binding, an operation request that is not done, a claimed or a held host (or, for a release, a claimed one or one that is not held), an archived host (or, for a restore, one that is not archived), a host whose account does not list its server any more, a paused or missing account, a Secret that is not meshi's, an expired TOTP set-up, an operation request from before a PostgreSQL database [lost its last changes](install.md#when-another-server-takes-over) that somebody wants to withdraw or replace. With the `reason` `too_many_codes`: a set-up that has taken its 10 codes |
| `last_user_admin` | 409 | the change would leave no enabled user with `access.manage` |
| `code_used` | 409 | the code of an authenticator app was used already; it does not count toward the lockout |
| `misdirected_host` | 421 | a `Host` meshi does not answer (`--allowed-hosts`) |
| `invalid` | 422 | validation; the message names the field |
| `unknown_user` | 422 | a binding written through the API names a `User` that does not exist |
| `password_policy` | 422 | a new password breaks a rule; `rules` lists them |
| `too_many_failures` | 429 | the throttle of the client address or of the user name; `Retry-After` |
| `too_many_streams` | 429 | an event stream cap (10 per session, 50 per token role or address, 500 per replica); `Retry-After: 30` |
| `internal` | 500 | anything else; meshi's log has the details under the request's ID |
| `unavailable` | 503 | the event stream is not served on this server; ump's storage could not be read for a published OS profile; with `--database`, the database does not answer or cannot store anything, such as with a full disk; the write of a new account got no answer, and the message says what may be there; more plans for disks, or more host keys being read, at once than the replica takes (`Retry-After: 1`) |
| `auth_unavailable` | 503 | the keyring or the secret store cannot be read for now, or a session made a moment ago on another replica cannot be read yet, or more password checks run at once than the replica takes (`Retry-After: 2`); `Retry-After`. The session stays |

### Session end reasons

The `reason` of a `401 session_ended`, and of the audit event
`session.ended`:

| Reason | Why |
|---|---|
| `idle` | no activity for `sessions.idleTimeout` |
| `absolute` | `sessions.absoluteTimeout` after the sign-in |
| `signed_out` | the person signed out |
| `revoked` | someone ended it: in the UI, through the API, or by deleting the `MeshiSession` |
| `evicted` | the user signed in once more than `sessions.maxPerUser` allows; the oldest session ends |
| `replaced` | a new sign-in in the same browser |
| `user_disabled` | the user was disabled |
| `user_deleted` | the user was deleted, or deleted and made again under the same name |
| `credentials_changed` | the password or the second factor changed or was reset |
| `mfa_required` | the session of a local user began without a second factor, and `local.mfa.required` asks for one now |
| `token_rotated` | the shared token of a token session changed or was turned off |
| `key_retired` | the session's signing key left the keyring |

A `401` has the other reasons only while the session has its record, which
most keep for less than a minute ([Sessions](authentication.md#sessions)).
Without one it says `revoked`, whatever ended the session; the audit event has
the reason.

### Sign-in error codes

A failed provider sign-in redirects to
`/?signin_error=<code>&ref=<request ID>`; the sign-in page shows a
sentence for each code. [Authentication](authentication.md#on-the-sign-in-page)
says what to check.

| Code | When |
|---|---|
| `state_mismatch` | the provider's answer does not belong to this browser's sign-in, or names another issuer |
| `login_expired` | the sign-in took more than 10 minutes, or its login cookie is gone |
| `provider_error` | the provider answered with an error, or with something meshi could not use |
| `provider_unavailable` | the provider is not configured, not ready, or did not answer |
| `restricted` | the person is outside the provider's allowed domains, organizations, teams or groups |
| `no_access` | the person passed the provider's checks, but no binding names them |
| `mfa_required` | `requireMFA` or `requireACR` did not pass |
| `auth_too_old` | the provider's `auth_time` is older than `maxAuthAge` |
| `email_unverified` | a check needed a verified email and the email is not |
| `identity_conflict` | the email is pinned to another subject of the provider |
| `user_disabled` | the person's `MeshiUser` is disabled |
| `user_inactive` | the person's `MeshiUser` is inactive |
| `too_many_groups` | Microsoft Entra ID's group overage, or more than 1,000 groups |
| `invalid_token` | the provider's ID token or userinfo answer failed a check: signature, issuer, audience, `nonce`, `azp`, `iat`, userinfo's `sub`, or a signed userinfo answer's `iss` and `aud` |
| `auth_unavailable` | meshi cannot read its keyring |
| `too_many_failures` | too many sign-ins started from the address: more than 30 a minute; an IPv6 address counts with its /64, one in the well-known NAT64 prefix `64:ff9b::/96` as its IPv4 address |

### Password rules

The `rule` of each entry of `rules` in a `422 password_policy`:

| Rule | The new password |
|---|---|
| `too_short` | has fewer characters than `local.password.minLength` |
| `too_long` | has more characters than `local.password.maxLength` |
| `invalid` | is not valid UTF-8 |
| `letters_and_digits` | lacks a letter or a digit, with `composition: letters-and-digits` |
| `common` | is on the list of common passwords |
| `context` | contains the user name, a word of the display name or of the email, or `meshi` |
| `reused` | is one of the user's last `local.password.history` passwords |
