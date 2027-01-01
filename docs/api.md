<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Inventory API (v1)

The API the UI uses, served by `meshi` on `--api-bind-address` under
`/api/v1`. JSON in and out (`Content-Type: application/json`), times in
RFC 3339 (UTC), sizes in bytes as integers. The machine-readable
description is `GET /api/v1/openapi.yaml` (unauthenticated,
`internal/apiserver/openapi.yaml`).

The inventory routes are a view of the custom resources
(`MeshiAccount`, `MeshiHost`, `MeshiHostDisks`, `MeshiOSProfile`):
anything they show is in them, anything they change is a change to them.
The published OS profiles are the exception: meshi reads them from ump's storage. kubectl
and GitOps work alongside.
The routes for sign-in, sessions, users and role bindings are a view of
`MeshiUser`, `MeshiSession` and `MeshiRoleBinding` in meshi's own
namespace, and are served only while `auth.yaml` sets `publicURL`
([Authentication](authentication.md)), or where a meshi without Kubernetes
[has people sign in](install.md#sign-in-for-people) by itself.

## Authentication and roles

### Credentials

Every request under `/api/v1` needs a principal, except `openapi.yaml`
and the sign-in routes marked public below. A principal is one of:

- `Authorization: Bearer <token>`: a shared token, the file `admin` or
  `viewer` of `--tokens-dir`. Scripts use it.
- The session cookie of a sign-in session, `__Host-meshi-session`
  (`meshi-session` with an `http` publicURL). The UI uses it when
  `auth.yaml` sets `publicURL`, on publicURL's host only. With an `http`
  publicURL that host is `localhost`, `127.0.0.1` and `[::1]`, each with
  its port, and the session of a local user needs a second value: the
  answer that sets the cookie has it in the header `X-Meshi-Page`, and
  every request with the cookie sends it back in the same header, the
  event stream included. Without Kubernetes and without an `auth.yaml` the
  sessions are there too, on these three names with any port. The same holds between the steps of a local
  sign-in: each answer has the value for the next step. Without it the
  answer is `401 page_value_required`
  ([why](security.md#over-http-the-value-of-the-page)).
- Nothing, with `--auth-mode none`: every request is `admin`'s. For use
  behind an authenticating proxy only; `GET /api/v1/info` says so
  ([Auth mode none behind
  oauth2-proxy](authentication.md#auth-mode-none-behind-oauth2-proxy)).

In auth mode `token`, an `Authorization` header of any scheme is read as
a bearer token, and the cookie on the same request is not read. A token
that is no shared token is `401 invalid_token`.

Tokens are compared in constant time. An empty or missing file turns
its role off. So does a token shorter than 32 characters, with an ERROR
line in meshi's log that names the file. meshi reads the files again at
most every 5 seconds, so a rotated token counts within that.

Requests that change something (`POST`, `PUT`, `PATCH`, `DELETE`):

- Without a bearer token they carry `X-Meshi-CSRF: 1`, or get `403
  csrf_header_missing`. In auth mode `none` every change needs the
  header, `Authorization` or not. The UI sends it; scripts with a token
  need nothing more.
- A change a browser sends from a page of another origin
  (`Sec-Fetch-Site: cross-site`, or `same-site` for a sibling host name)
  is `403 forbidden`. Requests without the header (curl, scripts), the
  UI's own (`same-origin`) and ones the user started (`none`) go
  through ([Cross-site requests](security.md#cross-site-requests)).

Any request but `/healthz` and `/readyz` may also get:

- `421 misdirected_host` for a host name meshi does not answer. It
  answers the names of `--allowed-hosts` and the host of `publicURL`,
  for an `http` one every name of the same machine
  ([The Host check](security.md#the-host-check)).
- `429 too_many_failures` with `Retry-After` once the client address
  failed to authenticate too often (30 times in 10 minutes by default).
  Behind an Ingress, meshi sees the client address only when
  `--trusted-proxies` lists the Ingress controller.
- `503 auth_unavailable` with `Retry-After` while the session keyring
  or the secret store cannot be read. The session stays; try again.

### Roles and permissions

Each route needs a permission. Roles hold permissions per namespace
([Roles and permissions](authentication.md#roles-and-permissions)):

| Role | Permissions |
|---|---|
| `viewer` | `inventory.read` |
| `operator` | `viewer`'s, `hosts.operate`, `hosts.update`, `accounts.sync`, `hosts.install` |
| `admin` | `operator`'s, `hosts.force`, `hosts.shell`, `hosts.delete`, `accounts.write` |
| `user-admin` | `access.read`, `access.manage`; in all namespaces only |

- The shared token `admin` holds the role `admin` in every namespace,
  `viewer` the role `viewer`. Neither holds `access.read` or
  `access.manage`: users and role bindings are managed by people with
  `user-admin`. In auth mode `none` every request holds `admin` in every
  namespace.
- A path with a namespace needs the permission there. Other paths need
  it in some namespace, and the handler checks the rest:
  `accounts.write` in the namespace of a new account or OS profile,
  `hosts.force` for a forced action, `hosts.update` for an action that
  changes a setting at the ISP (`set-rdns`, `acquire-rescue`), takes a
  host as it is (`accept`) or leaves a server alone (`hold`),
  `hosts.install` for one that writes a new system to a server
  (`install`) or frees a held host (`release`).
- `hosts.shell` alone opens [no terminal](#a-terminal-on-a-host): that is for a
  signed-in person, and never for a shared token, though the token `admin`
  holds the permission.
- Lists, the summary and the event stream hold only the namespaces
  where the caller holds `inventory.read`. `?namespace=` of a namespace
  the caller cannot read finds nothing.
- An object in a namespace the caller cannot read is `404`, as if it
  did not exist.
- A change the caller may not make in a namespace it reads is `403
  forbidden`, with `permission` and `namespace` in the error.
- Grants are computed again for every request: a changed binding
  applies at once.

The tables below name each route's permission. `openapi.yaml` has it as
`x-meshi-permission`: a permission, `authenticated` (any principal) or
`public` (none).

## Errors

Every error is

```json
{"error": {"code": "not_found", "message": "meshihost default/robot-main-2345678 not found"}}
```

Some carry more fields:

```json
{"error": {"code": "forbidden", "message": "user:alice does not hold the permission hosts.operate in namespace team-a",
           "permission": "hosts.operate", "namespace": "team-a"}}
```

- `permission` and `namespace` on a `403` (`namespace` is `*` for a
  permission needed in all namespaces),
- `reason` on a `401 session_ended`, why the session ended (`idle`,
  `absolute`, `revoked`, ...),
- `reason` on a `403 second_factor_required` and a `403
  second_factor_unavailable`
  ([a second factor again](#a-second-factor-again)), and `clock` on a `401
  invalid_credentials` and `too_many_codes` on a `409 conflict` while an app
  is set up ([Sign-in](#sign-in)),
- `rules` on a `422 password_policy`, each `{"rule", "message"}`.

A `401` carries `WWW-Authenticate: Bearer realm="meshi"`; a `429` and a
`503 auth_unavailable` carry `Retry-After` in seconds.

| HTTP | code |
|---|---|
| 400 | `bad_request` (malformed JSON, unknown field, bad query) |
| 401 | `unauthorized`, `invalid_token`, `invalid_session`, `session_ended`, `page_value_required`, `invalid_credentials`, `user_disabled`, `user_inactive` |
| 403 | `forbidden`, `escalation`, `self_grant`, `csrf_header_missing`, `second_factor_required`, `second_factor_unavailable` |
| 404 | `not_found` |
| 405 | `method_not_allowed` (a known path, another method; `Allow` names the methods it takes) |
| 409 | `conflict` (already exists, an operation request is not done, a host is claimed or held (or, to release it, is claimed or not held), a host is archived (or, to restore it, is not), its account does not list the server any more, the account is paused or missing, the Secret is not meshi's, a stale `resourceVersion`, a binding of `auth.yaml`), `last_user_admin`, `code_used` |
| 421 | `misdirected_host` |
| 422 | `invalid` (validation: the message names the field), `unknown_user`, `password_policy` |
| 426 | `bad_request` (a request to [a terminal's path](#a-terminal-on-a-host) that is not the handshake of a WebSocket) |
| 429 | `too_many_failures`, `too_many_streams` |
| 500 | `internal` |
| 503 | `unavailable` (this server has no event stream; ump's storage cannot be read; meshi's own database cannot be read or written; nobody knows whether [an account](#accounts) was created; too much of one kind is asked for at once: `Retry-After` says when to try again), `auth_unavailable` |

With a [database of its own](install.md#without-kubernetes), meshi
answers a request that the database failed with `503 unavailable` and a
general message; the cause is in meshi's log only. While the disk is
full, reads go on and writes are answered so, until there is room again.

[Error codes](reference.md#error-codes) says what each code means, and
lists the reasons a session ends and the rules of a password.

Request bodies are JSON, at most 1 MiB (64 KiB on the sign-in and
session routes); unknown JSON fields are `400`.

## Objects

### Host

```json
{
  "namespace": "default",
  "name": "robot-main-2345678",
  "account": "robot-main",
  "provider": "hetzner-robot",
  "serverID": "2345678",
  "serverName": "worker-07",
  "kind": "bare-metal",
  "product": "AX41-NVMe",
  "location": "fsn1-dc14",
  "providerStatus": "running",
  "arch": "amd64",
  "ipv4": "192.0.2.17",
  "ipv6": "2001:db8:10:7::/64",
  "power": "on",
  "phase": "Available",
  "maintenance": false,
  "description": "",
  "labels": {"meshi.zhurko.de/account": "robot-main", "role": "worker"},
  "hardware": {
    "source": "ssh",
    "arch": "amd64",
    "cpu": {"model": "AMD Ryzen 5 3600 6-Core Processor", "cores": 6, "threads": 12, "type": ""},
    "memoryBytes": 68719476736,
    "disks": [{"name": "nvme0n1", "sizeBytes": 512110190592, "type": "nvme",
               "model": "SAMSUNG MZVL2512HCJQ-00B00", "serial": "S675NX0T100001",
               "wwn": "eui.002538b111b00001", "firmwareRevision": "GXA7801Q",
               "health": "ok", "healthMessage": "smartctl: PASSED"},
              {"name": "nvme1n1", "sizeBytes": 512110190592, "type": "nvme",
               "model": "SAMSUNG MZVL2512HCJQ-00B00", "serial": "S675NX0T100002",
               "wwn": "eui.002538b111b00002", "firmwareRevision": "GXA7801Q",
               "health": "ok", "healthMessage": "smartctl: PASSED"}],
    "nics": [{"name": "enp35s0", "mac": "00:00:5e:00:53:11", "speedMbps": 1000}],
    "description": [],
    "dmi": {"...": "..."},
    "firmware": "uefi",
    "bmc": {"present": "yes", "mac": "00:00:5e:00:53:1a", "ipv4": "192.0.2.41"},
    "collectedAt": "2026-12-12T10:00:00Z"
  },
  "price": {"amount": 39, "currency": "EUR", "period": "month", "source": "manual"},
  "providerPrice": null,
  "consumer": null,
  "since": "2025-06-15",
  "sinceSource": "manual",
  "firstSeen": "2026-12-01T09:00:00Z",
  "lastSeen": "2026-12-12T10:00:00Z",
  "detailsUpdated": "2026-12-12T10:00:00Z",
  "removedAt": null,
  "lastOperation": {
    "id": "6f1c0f3e9b2a4d1e",
    "action": "reboot",
    "state": "Succeeded",
    "message": "",
    "requestedBy": "token:admin",
    "reason": "",
    "requestedAt": "2026-12-12T10:01:00Z",
    "startedAt": "2026-12-12T10:01:01Z",
    "finishedAt": "2026-12-12T10:01:04Z",
    "step": "",
    "stepIndex": 0,
    "stepCount": 0,
    "progress": "",
    "cleanup": false
  },
  "acquisition": {"state": "acquired", "message": "every check passed", "arrival": "", "arrivalMessage": ""},
  "disks": {"word": "has-data", "sentence": "Debian 13, and a volume group \"data\" with 5 volumes, at least 772 GB used",
            "count": 3, "size": 5025007411200, "at": "2026-12-12T10:00:00Z", "from": "running",
            "shape": "297e05db314372d9", "reason": "",
            "decision": "None", "way": "", "by": "", "decidedAt": null, "gate": false,
            "free": {"status": "False", "reason": "Undecided", "message": "there is something on its disks: decide what happens to it"},
            "waits": true},
  "rescue": null,
  "moveFailed": "",
  "archive": null,
  "hold": null,
  "historyAt": "2026-12-12T10:01:04Z",
  "conditions": [
    {"type": "Listed", "status": "True", "reason": "Listed", "message": "", "lastTransitionTime": "2026-12-01T09:00:00Z"}
  ],
  "createdAt": "2026-12-01T09:00:00Z"
}
```

- `name` is the object's name, `<account>-<serverID>`: unique in the
  namespace and never changed, so the paths below use it.
  `serverName` is the server's name at the ISP, as the last sync read
  it (`""` for a Robot server without a name); it may repeat across
  accounts and change at the ISP. The UI names a host by `serverName`,
  or by `name` where `serverName` is empty.
- `hardware`, `price`, `providerPrice`, `consumer`, `since`,
  `lastOperation`, `disks`, `rescue`, `archive`, `hold`, the times other
  than `createdAt` are `null` when unknown; strings are `""`, lists `[]`,
  maps `{}` (never `null`).
- `price` is the price that counts: the one set by hand (`spec.price`,
  `source` `manual`) where there is one, else the provider's (`source`
  `provider`). `providerPrice` is the provider's alone, whichever wins.
  `amount` is a number (the CRD keeps a decimal string). Hetzner Cloud
  servers have their server type's monthly net price at their location;
  Hetzner Robot states no price, so a Robot host has `null` until you
  set one.
- `since` is the day the server came to you, `YYYY-MM-DD`: the date set
  by hand (`spec.since`, `sinceSource` `manual`), else the UTC date of
  `firstSeen` (`sinceSource` `firstSeen`); `null` and `""` with
  neither. It is never `createdAt`, when the object was made. A deleted
  and re-created host is first seen again, and loses `spec.since`.
- `consumer` is `{"apiVersion", "kind", "namespace", "name"}`.
- `removedAt` is when the account's listing lost the server (the
  `Listed` condition turned `False`); `null` while the ISP lists it.
- `historyAt` is the time of the last entry of the host's history
  (`null` without one). Host events carry no history: a client that
  watches hosts reads the detail again when `historyAt` changes. Times
  are to the second: an entry recorded in the same second as the one
  before leaves `historyAt` as it was.
- `rescue` says whether the server [waits in the ISP's rescue
  system](hosts.md#a-server-that-waits-in-the-rescue-system), or why not.
  It is `null` while nobody ever moved it there or asked for that, unless
  its account [requires
  it](accounts.md#servers-that-wait-in-the-rescue-system):

  ```json
  {"state": "Ready", "message": "ready in the rescue system", "runs": "",
   "since": "2026-12-23T18:40:12Z", "readyAt": "2026-12-23T19:10:12Z", "by": "user:anna", "clean": true,
   "returns": [], "before": null}
  ```

  `state` is `Ready` (it let meshi in when it was last asked), `Moving` (it
  is on its way there, or somebody asked for that and the move waits for
  its turn), `NoAnswer` (it waited there, and nothing answers now),
  `NotThere` (it left the rescue system, is not ready there, or was never
  moved there), or one a later release adds. A server that is `Ready` stays
  so until its next move starts. `before` is how many moves of the account
  [start before this host's](hosts.md#one-move-after-another), as an
  `acquire-rescue` that waits for its turn; `null` where none waits.
  `runs` says of a server that is `NotThere` whether it may run a rescue
  system all the same: `Rescue` (one runs there, as far as meshi knows),
  `Unknown` (nobody knows which system runs, and nobody asked for the
  server's own one), `Leaving` (nobody has seen which system runs, but the
  server is in use: somebody asked that it start from its disks, or an
  operation on it failed), or one a later release adds;
  `""` for any other server. Of one that is `Moving` it says what held
  before, `Rescue` too where it waited there.
  `message` says what holds, `since` since when the state
  does, and `readyAt` when the rescue system last let meshi in, to about
  half an hour (`null` for one that nobody made ready). `by` is who moved the
  server there, or
  took it out: `meshi` where that moves the server there by itself, and `""`
  where nobody asked for it, as after a power cut. `returns` are the times at which
  meshi began to move the server [back by
  itself](hosts.md#when-a-server-that-waits-restarts) since somebody moved it there,
  at most the last three. `undecided` is `true` while meshi has yet to say whether it
  moves a server back that restarted, for a minute or two; `message` says why not after
  that, or a move is asked for. `ownSystemKnown` says whether meshi knows a host key of
  the server's own system: it moves back no other. The
  host's `phase` depends on it only where the account requires that its
  servers wait there; `conditions` has `InRescue` then, with `state` as its
  reason. `clean` says how the server's own system
  ended before the move there: `true` when it shut down, `false` when meshi cut it
  off while it ran, `null` where nobody knows, as of a server that the ISP handed over
  there, or once the server left the rescue system or was off since
  ([hosts](hosts.md#what-the-host-says)). The host keys and the rest of
  [`status.waiting`](reference.md#hostwaiting) are not in the answer.
- `moveFailed` is why the host's last `acquire-rescue` did not go through,
  while its server does not wait in the rescue system, nobody asked for another
  move, and no system was installed on it since. It is `""` for any other host,
  for one that is archived or `Missing`, and where somebody cancelled the move.
- `archive` is `null` unless the host is archived (`phase`
  `Archived`):

  ```json
  {"reason": "returned", "archivedBy": "user:alice", "archivedAt": "2026-12-12T11:00:00Z",
   "price": {"amount": 39, "currency": "EUR", "period": "month", "source": "manual"},
   "since": "2025-06-15", "sinceSource": "manual"}
  ```

  `price` and `since` are the host's as it was archived. An archive
  written with kubectl without them shows the host's current ones.
- `hold` is `null` unless somebody holds the host as it is
  ([held hosts](hosts.md#held-hosts-and-release)):

  ```json
  {"reason": "InUse", "operationID": "0b4c9d27a1e65f38", "by": "user:bob",
   "at": "2026-12-12T11:00:00Z", "note": "runs the old shop"}
  ```

  `reason` is `InUse` (a person left the server alone), `Install` (an
  install runs, or ran, on the server: it runs a system meshi installed
  outside a cluster, [installing](hosts.md#installing-an-operating-system)),
  `GivenBack` (a cluster [gave the server back](hosts.md#giving-a-claimed-host-back), and its
  disks were not all erased, or whoever ordered that wanted it held; `note` says what is
  known of them) or one a later release adds: show a reason you do not know as
  a hold like any other. `operationID`, `by` and `note` are `""`, and
  `at` is `null`, where a hold written with kubectl leaves them out. A
  `Missing` host may be held too: ask `hold`, not `phase`, whether a host
  is.
- `lastOperation` is the last operation asked of the host. A request
  the host controller has not taken up yet shows here at once, as
  `Pending` ([actions](#hosts)), although the host's
  `status.lastOperation` still holds the operation before it. While an
  operation of several steps is under way, forward or cleaning up, it
  shows that operation, not a request written meanwhile.
- `phase`: `Archived`, `Missing`, `Claimed`, `Held`, `Maintenance`,
  `Pending`, `Available` ([phase](reference.md#phase)).
- `acquisition` is the host's condition `Acquired`
  ([acquisition](concepts.md#acquisition)), `message` why. With the
  `state` `waiting`, `inProgress`, `failed` or `ruledOut` the host stays
  `Pending` (unless another phase comes first); with `acquired`,
  `overridden` (a person accepted the host), `grandfathered` (it was
  `Available` when the account's acquisition was turned on),
  `notRequired` (the account's acquisition is off) or `""` (no sync has
  seen the host since meshi has acquisitions) it does not. `arrival` is
  `Before` for a server that was there when the account's acquisition was
  turned on: meshi logs in to such a server only
  when somebody asks for it ([servers that were there
  before](concepts.md#servers-that-were-there-before)). `message` then
  says what to do next with a host that is `waiting`. It is `New` for a [new
  server](hosts.md#a-new-server-that-meshi-moves-there-by-itself), which meshi moves into
  the rescue system by itself where its account says so. Of a server that came as one and
  that meshi left to a person it is `Before`, and `arrivalMessage` says why. Both are `""`
  for every other server.
- `disks` says in short [what is on the server's
  disks](hosts.md#what-is-on-the-disks), as the last look found it that
  went through: `word` (`has-data`, `cannot-tell`, `old-system`, `blank`
  or `not-looked`), a `sentence`, how many disks there are and their size
  together, when that was (`at`) and whether the server's own system
  (`running`) or the rescue system (`rescue`) answered (`from`). `shape`
  is the same for servers whose disks look alike. `reason` is why the
  last look failed, `""` when it did not; the other fields are then of
  the look before. It is `null` when nobody looked or decided yet. The
  whole is [below](#what-is-on-the-disks). The rest is about the
  [decision](#deciding-about-the-disks): `decision` says where it is
  (`None`, `Decided`, `Free`, `Changed` or `RunOut`), `way`, `by` and
  `decidedAt` are the decision's, `gate` says that the host is `Pending`
  until its disks are free (an acquisition set it, or an install that
  kept the data; with the `way` `keep` it is `Pending` without it too, unless
  its account has it wait in the rescue system and the install can start there),
  `free` is the host's condition `DisksFree` (`null` before meshi wrote
  one), and `waits` says that somebody is to decide: the condition says
  `Undecided`, `Changed` or `RunOut`, the host is neither claimed nor
  archived, and nobody left the server alone.
- `power`: `on`, `off`, `unknown`.
- `hardware.source`: `catalog`, `api`, `ssh`.
- `hardware.memoryBytes` is 1024-based as RAM is sold (64 GB = 64 × 2^30);
  disk sizes from the provider are 1000-based as drives are sold
  (512 GB = 512 × 10^9), one entry per drive; an inspection reports
  the sizes the kernel sees. `cpu.threads` is `0` when the source does
  not state it (a catalog rarely does).
- An inspection (`hardware.source` `ssh`) also reads each disk's `wwn`
  and `firmwareRevision`, `firmware` (`uefi` or `bios`; `""` when
  unknown) and `dmi`, what the firmware says of the machine:

  ```json
  {"systemVendor": "Supermicro", "systemProduct": "SYS-5019C-M", "systemSerial": "S123456X1234567",
   "systemUUID": "00000000-0000-0000-0000-3cecef000001", "boardVendor": "Supermicro",
   "boardProduct": "X11SCM-F", "boardSerial": "ZM12345678", "biosVendor": "American Megatrends Inc.",
   "biosVersion": "2.1", "biosDate": "03/14/2024"}
  ```

  `dmi` is `null` when nothing was read; a value the maker left as a
  placeholder is `""`, and so are the serials and the UUID when the
  inspection did not log in as root. A disk's `health` (`ok`,
  `failed`, `unknown`; `healthMessage` says why) and `bmc`
  (`{"present": "yes", "mac": "00:00:5e:00:53:a1", "ipv4": "192.0.2.50"}`,
  `present` `yes`, `no` or `unknown`) are an acquisition's: after an
  inspection, which runs no `smartctl`, `nvme` or `ipmitool`, they are
  `""` and `null` ([HostHardware](reference.md#hosthardware)).

**HostDetail** (`GET` of one host) is a Host plus

```json
{
  "details": [
    {"name": "Contract", "fields": [{"key": "paid_until", "label": "Paid until", "value": "2027-01-01"}]}
  ],
  "inspection": {"hostKey": "SHA256:...", "lastInspected": "2026-12-12T10:00:00Z", "lastError": ""},
  "login": {"auth": "Password", "user": "root", "port": 22, "hostKey": "SHA256:..."},
  "acquisitionRecord": {
    "expected": {"source": "catalog", "memoryBytes": 68719476736,
                 "disks": [{"name": "", "sizeBytes": 512000000000, "type": "nvme", "...": "..."}, {"...": "..."}],
                 "...": "..."},
    "result": "Acquired", "message": "every check passed",
    "operationID": "c0a8012f5e6b7d90", "via": "running", "by": "meshi", "at": "2026-12-12T10:00:00Z",
    "checks": [
      {"name": "diskHealth", "result": "passed", "message": "no disk fails its health check"},
      {"name": "diskCount", "result": "passed", "message": "the server has 2 disks, the provider names 2"},
      {"name": "memory", "result": "passed", "message": "the server has 64 GB of 64 GB of memory"}
    ],
    "acquiredAt": "2026-12-12T10:00:00Z", "failedAt": null, "grandfatheredAt": null, "override": null
  },
  "reverseDNS": [
    {"address": "192.0.2.17", "name": "worker-07.example.com"},
    {"address": "2001:db8:10:7::25", "name": "mail.example.com"}
  ],
  "accountCapabilities": ["inventory", "describe", "rename", "rdns", "power", "rescue", "hardware"],
  "inspectionConfigured": true,
  "ssh": {"user": "root", "address": "192.0.2.17", "port": 22, "whose": "account",
          "hostKey": "SHA256:...", "login": "root 22 SHA256:...", "lookedAt": false,
          "confirmedLogin": "", "terminalProblem": "", "terminalMessage": ""},
  "accountExists": true,
  "history": [
    {"time": "2026-12-01T09:00:00Z", "type": "Discovered", "phase": "", "action": "", "state": "",
     "operationID": "", "by": "", "message": ""},
    {"time": "2026-12-12T10:00:00Z", "type": "Operation", "phase": "", "action": "acquire", "state": "Succeeded",
     "operationID": "c0a8012f5e6b7d90", "by": "meshi",
     "message": "acquired: AMD Ryzen 5 3600 6-Core Processor, 6 cores, 64 GB RAM, 2 disks; every check passed"},
    {"time": "2026-12-12T10:01:04Z", "type": "Operation", "phase": "", "action": "reboot", "state": "Succeeded",
     "operationID": "6f1c0f3e9b2a4d1e", "by": "token:admin", "message": ""}
  ],
  "installs": [
    {"operationID": "9d2e7a41c0b35f68", "profile": "debian-13", "profileSource": "published",
     "hostname": "web-01.example.com", "system": "Debian GNU/Linux 13", "admin": "ump",
     "rescueVersion": "2026.12.16", "imageVersion": "2026.12.16", "way": "erase", "decision": "5a0c…",
     "kept": 0, "keptRoot": "", "oldSystem": false,
     "by": "user:anna", "startedAt": "2026-12-12T11:00:00Z", "finishedAt": "2026-12-12T11:09:00Z",
     "state": "Succeeded", "message": "Debian GNU/Linux 13 is installed as web-01.example.com. Held until someone releases it"}
  ],
  "giveBack": null
}
```

`inspection` is `null` before the first inspection or acquisition. Its
`hostKey` is the SSH host key that meshi's next login must see. For a
host without a login of its own, that is the key the account's first
login recorded. For one with a login, it is the key somebody confirmed,
else the one this login saw last, else the recorded one.

`login` is the host's [own login](#a-login-for-one-server), with the
defaults of what `spec.login` leaves out, and `null` for a host that is
logged in to as its account says. `auth` says whether there is a password
or a private key; the answer never has either. `inspectionConfigured`
says whether meshi has something to log in with: the host's own login, or
else the `inspection` settings of its account. It is `false` too for a
login with the account's key where the account has none.

`ssh` is the login that [a terminal](#a-terminal-on-a-host) on the host takes,
whether terminals are on or not, and the same for everybody who reads the host;
`null` for an archived one. `whose` says whose login it is: `rescue` (the
rescue system that the server waits in), `host` (the host's own), `installed`
(the administrator of the system that meshi installed) or `account`. `hostKey`
is the fingerprint that has to answer, and `login` the user, the port and that
key in one text; both are `""` while meshi knows no host key. `lookedAt` says
that an administrator confirmed this very login before. `confirmedLogin` is the
login that one confirmed last, in the same form, or `""`: with another `login`
it says what has changed since. `terminalProblem` says why no terminal can open
now, as far as meshi knows without asking the server, and `terminalMessage`
says it in a sentence: `operation` (an operation of several steps has the
server), `half-written` (an install did not finish), `no-ipv4`, `no-ssh` (meshi
installed a system there that has none) or `no-login`; `""` when nothing is
known.

`acquisitionRecord` is `status.acquisition`
([HostAcquisition](reference.md#hostacquisition)): what the provider
says the server has, the last acquisition and its checks, and who
accepted the host (`override`: `{"by", "at", "note"}`); `null` before
there is any of it. `arrival` is not in it, but in `acquisition`, which
the list of hosts has too. It stays when acquisition is turned off:
`acquisition.state` says what holds now. `reverseDNS` is
`status.reverseDNS`: the reverse DNS (PTR) entries the ISP has for the
server's addresses, the primary IPv4 first, as the last `refresh` or
`set-rdns` read them; `[]` before the first read and where the
account's provider has no `rdns` capability. A `name` of `""` is an
address without one. `accountExists` is
`false` when the host's account is gone: an archived host outlives it.
`history` is `status.history`, oldest first, at most 100 entries; the
[types](reference.md#historyentry) are `Discovered`, `Phase`,
`Missing`, `Listed`, `Operation`, `Archived`, `Restored`,
`Installed` and `Terminal`, and later releases add more. `installs` is
`status.installs` ([HostInstall](reference.md#hostinstall)), oldest
first, at most 10: the installs that reached the installer, with the
profile, the versions, the decision's way and hash, who asked and how
each ended (`Running`, `Succeeded` or `Failed`); `[]` without any.
`system` is `""` until the new system answered. With the way `keep`,
`kept` is how many volumes and partitions with data stayed, and
`keptRoot` the folder with the old system's files, where they were kept
too. `oldSystem` says that the server runs the system that it ran before
that install, or has it on its disks as it was: the install wrote nothing,
or the server started that system again.

`giveBack` is `status.giveBack`
([HostGiveBackStatus](reference.md#hostgivebackstatus)): how a claimed host is [given
back](hosts.md#giving-a-claimed-host-back), or how that ended the last time; `null` while
nobody ever ordered it, and again once the same object has claimed the host anew. The
order itself is not written here: meshi writes it for a [machine of a
cluster](cluster-api.md#when-a-machine-goes), and a person with kubectl.

```json
{"consumer": {"namespace": "clusters", "name": "first-abc"}, "state": "Erasing",
 "stoppedAt": "2026-12-17T10:04:00Z", "tries": 0, "nextAt": null,
 "done": 1240000000000, "total": 4000787030016, "message": ""}
```

`state` is `Stopping` (the cluster's system may still run), `Erasing` (it cannot start any
more), `Waiting` (meshi does nothing with the server now: `message` says what it waits for,
and `nextAt` when it tries again after a try that failed) or `Ended` (`message` says what became of the disks); later releases may add
others. `stoppedAt` is since when nothing of the cluster runs there, `null` while that is not
sure, whatever the state. `done` and `total` are
bytes, `0` before an erase began.

The record's `via` is where that acquisition read the hardware:
`running`, the system the server runs, or `rescue`, the ISP's rescue
system; `""` without one, and for a record from before meshi told the
two apart.

### Account

```json
{
  "namespace": "default",
  "name": "robot-main",
  "type": "hetzner-robot",
  "description": "",
  "paused": false,
  "syncInterval": "15m0s",
  "credentialsSecret": "robot-main-credentials",
  "hostLabels": {},
  "inspection": {"sshKeySecret": "robot-main-ssh", "passwordSet": false, "passwordToNewHostKey": false, "user": "root", "port": 22, "auto": false, "registerKey": true},
  "ssh": {
    "publicKey": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJPphGimEHK50dSB7Wo+UdlHuO2EB3In5JIRsQvbKO25 meshi:default/robot-main",
    "fingerprintSHA256": "SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE",
    "fingerprintMD5": "0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16",
    "generated": true,
    "message": "",
    "atISP": {"name": "meshi-default-robot-main-0fd0d53a", "message": ""}
  },
  "ready": true,
  "synced": true,
  "message": "",
  "lastSyncTime": "2026-12-12T10:00:00Z",
  "lastSyncAttempt": "2026-12-12T10:00:00Z",
  "lastSyncError": "",
  "hosts": 12,
  "capabilities": ["inventory", "describe", "rename", "rdns", "power", "rescue", "hardware"],
  "acquisition": {"enabled": true, "enabledSince": "2026-12-01T09:00:02Z", "notAcquired": 3,
    "rescue": {"required": true, "answered": true, "newServers": true, "newSince": "2026-12-01T09:15:02Z", "newProblem": "",
               "trustFirstHostKey": false, "problem": "",
               "counts": {"Ready": 9, "Moving": 1, "NoAnswer": 0, "NotThere": 2},
               "openToOldKey": [], "movesAnHour": 5, "syncRequestsAnHour": 52}},
  "keysAtISP": [
    {"fingerprintMD5": "0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16",
     "fingerprintSHA256": "SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE",
     "name": "meshi-default-robot-main-0fd0d53a", "registeredAt": "2026-12-12T10:03:11Z"}
  ],
  "conditions": [],
  "createdAt": "2026-12-01T09:00:00Z"
}
```

- `syncInterval` is the effective interval (the account's or the
  manager's default), in Go's duration form.
- `inspection` is `null` when not configured. `sshKeySecret` is the
  Secret with the key (`""` for an account with a password only);
  `passwordSet` says whether the account has a password, never which;
  `registerKey` whether each sync keeps the public key at the ISP ([the
  key at the ISP](accounts.md#the-key-at-the-isp)).
- `ssh` is the public half of the account's key and its fingerprints,
  `generated` when meshi made it, or `message` when meshi cannot use
  the key (the other fields are `""` then). It is `null` without a key,
  and while meshi has not read the key yet. Most answers take it from
  the account's `status.ssh` ([reference](reference.md#accountssh)),
  with the line and both fingerprints worked out again from the one key
  in its `publicKey`, so the fingerprints are always those of the line;
  a `publicKey` that is not exactly one key is `null`. The
  answer of a request that wrote or changed the key (a create, a patch,
  a new key) takes it from that key, so it never shows the old one.
  After such a request has replaced or removed a key meshi made, the
  other answers (`GET`, the list, the event stream) have `null` until the
  account controller has read the account's key again, not the old key
  `status.ssh` still holds. There is no way to get the private half.
- `ssh.atISP` is what the last sync that looked found of the key at the
  ISP: its `name` there, `""` when the ISP does not have it, and as
  `message` why a sync could not look or register it, else `""`. It is
  `null` while `registerKey` is off, and until a sync has looked for the
  present key: in the answer to a create and to a new key it is always
  `null`, and a patch keeps it only when the key stays the same.
- `acquisition` is the account's [acquisition](accounts.md#acquisition)
  setting; an account that has none has `enabled` `false`.
  `enabledSince` is when a sync first brought every listed host in line
  with it, `null` before that and while it is off. `notAcquired` counts
  the account's hosts that are `waiting`, `inProgress`, `failed` or
  `ruledOut`, archived and `Missing` ones left out.
- `acquisition.rescue` is what the ISP's rescue system is to the account's
  hosts ([servers that wait in the rescue
  system](accounts.md#servers-that-wait-in-the-rescue-system)):
  - `required` says whether a host is `Available` only while its server
    waits there. `null` is as `false`, and says that nobody has answered
    yet; `answered` is `false` then.
  - `newServers` says whether meshi moves [new servers there by
    itself](accounts.md#new-servers-by-themselves). `newSince` is since when a server that
    comes is a new one: `null` while the setting is off, and until meshi has listed the
    same servers twice, at least 10 minutes apart. `newProblem` says why no server of the
    account is a new one any more: the account had more than 2000 servers. Else it is `""`,
    also while the account is paused or `problem` says something; meshi moves no new server
    then either.
  - `trustFirstHostKey` says whether meshi trusts [a rescue system's first
    host key](accounts.md#a-rescue-systems-first-host-key). It says nothing
    of `inspection.passwordToNewHostKey`, which allows the same.
  - `problem` says what keeps the account's servers from waiting there,
    whether it is required or not; `""` when nothing is known to.
  - `counts` are the hosts by the `state` of their `rescue`, archived and
    `Missing` ones left out: every host where it is required, otherwise
    those that somebody moved there or asked to move.
  - `openToOldKey` are the names of the hosts, archived ones too, whose
    servers [may still let an older key of the account
    in](accounts.md#another-key-while-servers-wait), until meshi has seen
    that they restarted.
  - `movesAnHour` is how many moves of the account start in an hour at
    most, and `syncRequestsAnHour` how many requests its syncs take in that
    time, [which is why](accounts.md#how-many-moves-an-hour); both `null`
    for Hetzner Cloud. With `0` no move starts until `syncInterval` is longer.
- `keysAtISP` are the public keys meshi registered at the ISP, in a sync
  or for an `acquire-rescue` or an `install`, oldest first, at most 16;
  `[]` before the first. They stay at the ISP when the account gets
  another key ([accounts](accounts.md#the-key-at-the-isp)); meshi does
  not look whether they are still there.
- `message` is the message of the first condition that is not True,
  else `""`.
- Credentials, keys and passwords are never returned.

### OSProfile

An OS profile of your own, a `MeshiOSProfile` ([OS
profiles](profiles.md#profiles-of-your-own)):

```json
{
  "source": "own",
  "namespace": "default",
  "name": "web",
  "yaml": "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n",
  "os": "debian-13",
  "family": "image",
  "archs": ["amd64", "arm64"],
  "description": "",
  "valid": {"status": "True", "reason": "Valid", "message": "ump takes the profile"},
  "checked": true,
  "installable": true,
  "reason": "",
  "keepReason": ""
}
```

- `yaml` is the profile, whole. Everything else but the name is what
  meshi's last check found.
- `checked` says that the last check read this `yaml`. It is `false` for
  a moment after a write; `valid` is then still the answer for the text
  before, or `Unknown` without a reason for a new profile.
- `valid.status` is `True`, `False` or `Unknown`, with the reasons of the
  [condition](reference.md#meshiosprofile-conditions).
- `archs` are the architectures the storage's list names for the system;
  empty when it names none or could not be read.
- `installable` says whether meshi can [install](hosts.md#installing-an-operating-system)
  the profile; `reason` says why not, in ump's words, and is `""` when it
  can. Both are worked out from `yaml` on each request, as `install`
  checks it, whatever `valid` says: a `yaml` that ump cannot read is not
  installable, with ump's message. While the storage cannot be read, a
  profile counts as installable ([whether a profile can be
  installed](profiles.md#whether-a-profile-can-be-installed)).
- `keepReason` says why the profile's system cannot take an old one's
  place [while the data stays](hosts.md#keeping-the-data), in ump's
  words (`NixOS cannot be put into existing partitions yet: choose disk
  by disk`); `""` when it can, and for a system that ump does not know.

### PublishedProfile

A profile ump's storage publishes ([OS
profiles](profiles.md#published-profiles)):

```json
{
  "source": "published",
  "name": "debian-13",
  "os": "debian-13",
  "family": "image",
  "archs": ["amd64", "arm64"],
  "description": "Debian 13 on every disk as one linear volume group; ...",
  "offered": true,
  "problem": "",
  "installable": true,
  "reason": "",
  "keepReason": ""
}
```

- `offered`: meshi offers the profile itself. The others are ump's and
  may be used as well.
- `problem`: why meshi, or the ump in it, cannot use it, as far as the
  list tells: "this meshi's ump does not know the family ...", "this
  meshi's ump does not know what ... needs (...); a newer meshi may".
  Empty when nothing is known.
- `installable` and `reason`: as for a profile of your own. `reason` is
  the `problem` where there is one, else what ump's installation library
  says of the profile's file. `keepReason` too is as for a profile of
  your own.

`source` and `name` together name a profile: a published one and one of
your own may have the same name.

## Endpoints

### `GET /api/v1/info`

Any principal.

```json
{"version": "v0.1.0", "role": "admin", "authMode": "token",
 "defaultNamespace": "default", "namespaces": ["default"], "multiNamespace": false,
 "readOnly": false, "storage": "kubernetes", "acquisitionDefault": true, "terminal": false,
 "principal": {"name": "token:admin", "kind": "Token", "method": "token", "mfa": false},
 "auth": {"sessions": false, "methods": ["token"]}}
```

- `role` is the shared token's role, else the highest role the caller
  holds in some namespace (`admin`, `operator`, `viewer`, then
  `user-admin`), `""` for none.
- `namespaces` are those the caller reads, sorted: with
  `inventory.read` in all namespaces, those with accounts, hosts or OS
  profiles plus the default one; else those it holds `inventory.read` in.
- `multiNamespace` is true when the UI should show namespaces: with
  `--multi-namespace`, when `--watch-namespaces` names more than one,
  or when the accounts, hosts and OS profiles the caller may read are in
  more than one namespace. A namespace the caller may read with nothing in it
  does not count, and neither do those it may not read (a user-admin
  without an inventory role counts none). It changes nothing the API
  allows ([one namespace or several](install.md#one-namespace-or-several)).
- `readOnly` is true when the caller holds no permission that changes
  anything, in any namespace (a viewer).
- `storage` is where meshi keeps its objects: `kubernetes`, or `sqlite` or
  `postgres` for a database of its own, in a file or on a PostgreSQL server
  ([without Kubernetes](install.md#without-kubernetes)).
- `acquisitionDefault` is whether an account created without
  `acquisition` has it on (`--acquisition-for-new-accounts`).
- `terminal` is true when meshi gives [terminals](#a-terminal-on-a-host) and
  the caller is a signed-in person. On which hosts, the permission
  `hosts.shell` says. For a shared token it is always false.
- `principal` is who the caller is:
  - `name`: `user:<name>`, `token:<role>`, `proxy:<name>` or
    `anonymous`. Operations record it as `requestedBy`, and the audit
    log as the actor.
  - `kind`: `User`, `Token`, `Proxy` or `Anonymous`.
  - `method`: `token`, `local`, `oidc`, `github`, `proxy` or `none`.
  - For a user also `user`, `displayName`, `provider` (`oidc` and
    `github`), the provider's `groups` at sign-in, `mfa` (a second
    factor was used) and `authTime` (when the person signed in).
- `auth.sessions` is true when sign-in sessions are on for this host;
  `auth.methods` lists the sign-in methods that are on (`token`,
  `local`, `oidc`, `github`, `none`). Callers with `access.read` also
  get `auth.belowFloor`, the settings of `auth.yaml` weaker than their
  floor (`setting`, `value`, `floor`, `source`; [Settings below their
  floor](authentication.md#settings-below-their-floor)).
- `auth.people` is there for the shared admin token alone. It says how
  people get accounts of their own on this meshi, so that the token can be
  left to scripts, and says nothing of how the sign-in is set up. `how` is
  one of:

  | `how` | People |
  |---|---|
  | `accounts` | can sign in already, with accounts of their own |
  | `flag` | come with `--sign-in=two-factor`. `container: true` says that meshi runs in a container of its image, and `replaces` names the flag in whose place it goes |
  | `https` | need HTTPS in front of meshi and an `auth.yaml` first: over `http` they do not sign in where this meshi listens (another address than `127.0.0.1`, or a port that changes), or not at the name of the request |
  | `file` | come with the `auth.yaml` that `--auth-config` names, which is missing, does not say it, or was refused |
  | `chart` | come with the chart's `api.auth.signIn: two-factor`. `ownNamespace: true` says that new ISP accounts go to meshi's own namespace, where the chart refuses people: set `defaultNamespace` first |

  meshi does not see at which address a browser has its page when a proxy
  stands in front. The UI sees it, and says what else that address takes.

The UI calls it to check a token.

### `GET /api/v1/provider-types`

The supported provider types and the settings each takes, from ump's
registry, for the add-account form. Hidden settings (`url`) are left out.
Any principal.

```json
[{"name": "hetzner-robot", "description": "Hetzner dedicated servers (Robot web service)", "kind": "bare-metal",
  "fields": [{"key": "login", "label": "Web service login", "help": "...", "secret": false, "required": true, "default": "", "choices": []},
             {"key": "password", "label": "Web service password", "help": "", "secret": true, "required": true, "default": "", "choices": []}]},
 {"name": "hetzner-cloud", "...": "..."}]
```

### `GET /api/v1/summary?namespace=`

```json
{
  "hosts": {"total": 20, "byPhase": {"Available": 15, "Pending": 1, "Maintenance": 1, "Held": 1, "Claimed": 0, "Missing": 2},
            "byProvider": {"hetzner-robot": 12, "hetzner-cloud": 8},
            "byLocation": {"fsn1-dc14": 5}, "byPower": {"on": 18, "off": 2, "unknown": 0},
            "byAcquisition": {"waiting": 1, "inProgress": 0, "failed": 0, "ruledOut": 0}, "waitDecision": 1,
            "byRescue": {"Ready": 9, "Moving": 1, "NoAnswer": 0, "NotThere": 2},
            "availableReady": 8, "unpriced": 3,
            "archived": 4, "archivedListed": 1},
  "capacity": {"cores": 248, "threads": 456, "memoryBytes": 1236950581248, "diskBytes": 30786325577728},
  "monthlyCost": [{"currency": "EUR", "amount": 812.4}],
  "accounts": {"total": 3, "ready": 2, "failing": 1}
}
```

Archived hosts count in `hosts.archived` only: not in `total`,
`byPhase`, `byProvider`, `byLocation`, `byPower`, `byAcquisition`,
`capacity` or `monthlyCost`. `hosts.byAcquisition` counts the hosts,
neither archived nor `Missing`, that their account's acquisition keeps
from being `Available`; `hosts.waitDecision` those, neither archived
nor `Missing`, that wait for a decision about their disks (the filter
`disks=decide`); `hosts.byRescue` those that have a `rescue`, neither
archived nor `Missing`, by its `state` (the filter `rescue`);
`hosts.availableReady` the `Available` ones whose servers wait in the ISP's
rescue system, ready for an install.
`hosts.archivedListed` is how many of them the
ISP still lists (a cancelled Robot server until its term ends): the ISP
may still bill them. Those of a deleted account do not count: nothing
lists them any more. `capacity` and `monthlyCost` count the hosts that
are neither archived nor `Missing`. `monthlyCost` sums each host's price
per currency, the one set by hand where there is one, else the
provider's; hourly prices count as 730 hours. `hosts.unpriced` is the
number of those hosts with no price at all (Robot states none). Every
phase but `Archived`, every power key and the four keys each of
`byAcquisition` and `byRescue` are present (zero when none). Needs `inventory.read`,
and counts the namespaces where the caller holds it (with `namespace`,
that one; one the caller cannot read counts nothing).

### Accounts

| Method and path | Permission | Body | Answer |
|---|---|---|---|
| `GET /api/v1/accounts?namespace=` | `inventory.read` | | `{"items": [Account]}` sorted by namespace, name |
| `POST /api/v1/accounts` | `accounts.write` | AccountCreate | `201` Account |
| `GET /api/v1/accounts/{namespace}/{name}` | `inventory.read` | | Account |
| `PATCH /api/v1/accounts/{namespace}/{name}` | `accounts.write` | AccountPatch | Account |
| `DELETE /api/v1/accounts/{namespace}/{name}` | `accounts.write` | | `204`; its hosts go with it, archived ones stay; `409` when one is claimed or held, or while one of them, archived ones included, has an operation of several steps under way or requested |
| `POST /api/v1/accounts/{namespace}/{name}/sync` | `accounts.sync` | | `202` Account; sets the sync-requested annotation |
| `POST /api/v1/accounts/{namespace}/{name}/ssh-key` | `accounts.write` | `{"force": false}`, optional | Account; a new SSH key meshi makes ([below](#a-new-ssh-key)) |

AccountCreate:

```json
{
  "namespace": "default",
  "name": "robot-main",
  "type": "hetzner-robot",
  "description": "",
  "syncInterval": "15m",
  "paused": false,
  "hostLabels": {"env": "prod"},
  "credentials": {"login": "#ws+example", "password": "..."},
  "existingSecret": "",
  "inspection": {"sshPrivateKey": "-----BEGIN OPENSSH PRIVATE KEY-----...", "existingSecret": "", "password": "...", "passwordToNewHostKey": false, "user": "root", "port": 22, "auto": false, "registerKey": true},
  "acquisition": {"enabled": true, "rescue": {"required": false, "newServers": false, "trustFirstHostKey": false}}
}
```

- `namespace` defaults to `defaultNamespace`; `name` must be a DNS-1123
  subdomain of at most 40 characters (host names append the server ID).
  When meshi watches some namespaces only (`--watch-namespaces`), a
  namespace it does not watch is `422`, reads of such a namespace find
  nothing, and changes or deletions of its objects are `404`.
- Exactly one of `credentials` and `existingSecret`. `credentials` keys
  must be the settings `GET /api/v1/provider-types` lists (`422` names
  an unknown or a missing required one). Hidden settings are `422` too:
  `url` sends the account's requests and credentials elsewhere, so set
  it in the Secret with kubectl or GitOps (rights to write the Secret),
  not with an API token. The API creates the Secret
  `<name>-credentials` (labeled `meshi.zhurko.de/managed-by: meshi` and
  `meshi.zhurko.de/account: <name>`, owned by the account), then the
  account.
- When the account is not made, the Secrets of the request are deleted again.
  When the store gives no answer to the write, meshi looks whether the account
  is there, and answers `201` if it is. When it cannot tell, it deletes
  nothing and answers `503`: `nobody knows whether meshiaccount <account>
  was created: ...`. The message names the Secrets that may be left. Look for the
  account before you send the request again
  ([troubleshooting](troubleshooting.md#nobody-knows-whether-an-account-was-created)).
- `inspection` is optional. The key, one of four ways:
  - `sshPrivateKey` left out or `""`, and no `existingSecret`: meshi
    makes an Ed25519 key and creates `<name>-ssh` with it (type
    `kubernetes.io/ssh-auth`, labeled and owned as above). The account
    gets the annotation `meshi.zhurko.de/ssh-key: generated SHA256:...`.
  - `sshPrivateKey`: the API checks it parses and has no passphrase
    (`422` if not) and creates `<name>-ssh` with it (annotation
    `given SHA256:...`).
  - `existingSecret`: the account names that Secret; the API writes
    nothing.
  - `"sshPrivateKey": null`: no key. The account then needs a password
    (`422` otherwise: `inspection: the account would have neither a key
    nor a password to log in with; give a password, or leave
    sshPrivateKey out for a key meshi makes`).

  A Secret `<name>-ssh` that the API did not make is `409`. The answer's
  `ssh` has the new key's public half. The password: `password` (at most 1024 bytes, no
  control characters, else `422`; the answer never repeats it) goes
  into `<name>-ssh-password` (type `kubernetes.io/basic-auth`, key
  `password`, labeled and owned as above); a Secret of that name is
  `409`. `passwordToNewHostKey: true` lets the password go to servers
  whose host key meshi has not recorded yet; on a Hetzner Cloud account
  it also allows what `acquisition.rescue.trustFirstHostKey` does
  ([accounts](accounts.md#a-password-instead-of-a-key-or-as-well)).
  `registerKey` has each sync register the public half of the key at the
  ISP ([the key at the ISP](accounts.md#the-key-at-the-isp)):

  | `registerKey` | Result |
  |---|---|
  | left out, and the settings end without a key | off |
  | left out, in new settings with a key (a create, or a patch that adds `inspection`) | on |
  | left out, in a patch of settings that are there | as before |
  | `true` or `false` | that |
  | `null` | off |

- `acquisition` says whether each server is looked at before its host
  is `Available` ([acquisition](accounts.md#acquisition)): the servers
  the account has already when somebody asks for it, those that come
  later by meshi itself. Left out, it
  is the server's default (`acquisitionDefault` of `GET /api/v1/info`);
  `null` writes no setting, which is off; `{}` is `422`
  (`acquisition.enabled: must be true or false`).
- `acquisition.rescue` is optional. `required` `true` has a host be
  `Available` only while its server [waits in the rescue
  system](accounts.md#servers-that-wait-in-the-rescue-system), and meshi move a
  server [back by itself](hosts.md#when-a-server-that-waits-restarts) that restarted
  there. **Left out for a new account, it is `true`** where acquisition is on and the
  account has an SSH key: send `false` for hosts that are `Available` whatever their
  servers run. Without acquisition or a key the question stays open, and the UI asks
  it; so it does with `null`.
  `newServers` `true` has meshi [restart new servers](accounts.md#new-servers-by-themselves)
  of the account into the rescue system by itself, where their fresh system may be erased
  then. It needs `hosts.install` in the account's namespace besides `accounts.write`
  (`403`), and `required` `true` (`422`, `acquisition.rescue.newServers: needs
  acquisition.rescue.required: a new server is moved to wait in the rescue system`). Left
  out, or `null`, it is off: no account gets it from the API that does not ask for it.
  `trustFirstHostKey` `true` has meshi trust [a rescue system's first host
  key](accounts.md#a-rescue-systems-first-host-key). It is `false` where the request does not
  have it: a new Hetzner Cloud account that is to have `required` by itself gets it all
  the same, and the answer's `problem` says what is missing. `required` `true` in a
  request for an account that cannot do it is `422`, with one of these after
  `acquisition.rescue.required: `:

  | Message | What is missing |
  |---|---|
  | `needs acquisition.enabled: a host is acquired before it is Available; send required: false to turn both off` | acquisition is off |
  | `servers cannot wait in the rescue system: the account has no SSH key, and the rescue system lets nobody in without one` | a key: a password alone does not do |
  | `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)` | that setting, or `passwordToNewHostKey` |
  | `servers cannot wait in the rescue system: <type> has no rescue system that meshi can start`, or `<type> has no power control` | an ISP that can do it |
- An `existingSecret` or `inspection.existingSecret` that names one of
  meshi's own Secrets (label `meshi.zhurko.de/system-secret`: the
  keyring, the bootstrap password, users' credentials) is `422`. So is
  one that names the Secret meshi made for a [login of a
  host's own](#a-login-for-one-server) (label `meshi.zhurko.de/host`):
  its password is for that one server. While sign-in sessions are on, so
  is an account in meshi's own namespace ([Labels and annotations of
  meshi's own
  Secrets](reference.md#labels-and-annotations-of-meshis-own-secrets)).
- `POST` needs `accounts.write` in the account's namespace: `404` when
  the caller cannot read the namespace, `403` when it reads it only.
- `syncInterval` is a Go duration of at least `1m`.
- `description` is at most 1024 characters. Characters, not bytes, as
  Kubernetes counts them: `é` or `日` is one. More is `422`.
- `hostLabels`: at most 64 entries. More is `422` (`hostLabels: must
  have at most 64 entries, not 65`), and so are keys under
  `meshi.zhurko.de` (the key itself, keys under `meshi.zhurko.de/` and
  its subdomains' keys), keys that are no label keys and values that
  are no label values. The API takes no `hostLabels` that Kubernetes
  would refuse.

AccountPatch: any of `description`, `paused` (`true` or `false`; `null`
is `422`), `syncInterval` (`""` clears it), `hostLabels` (replaces the
map), `credentials` (rotates: the managed Secret's data is replaced with
what you send, which must hold every setting the account needs, checked
as in create; a `url` set in the Secret with kubectl stays; the Secret
`<name>-credentials` is made again when it is gone; the account syncs at
once with the new ones; for an account on an existing Secret `409`), `inspection` (as in create, or
`null` to remove it; the SSH Secrets the API made, `<name>-ssh` and
`<name>-ssh-password`, are deleted with it, a Secret named with
`existingSecret` or by kubectl never), `acquisition` (`{"enabled":
true}` or `{"enabled": false}`; `null` removes the setting, which turns
it off), `force` (below). An `inspection` for an account that has none yet
takes the key as in create: left out, meshi makes one.

In a patch's `acquisition`, `rescue` left out stays as it is, and so does
each of its three fields, with one exception: `required` `false` or `null` turns
`newServers` off where the request does not name it. `"rescue": null` removes all of them,
which takes the answer back: the UI asks again. A patch after which the account would
require the rescue system and lack what that needs is `422`, as in create:
one that turns acquisition off and leaves `required` `true`, that removes
the key, or that turns `trustFirstHostKey` off on Hetzner Cloud. Turning
`required` on or off restarts no server; the hosts' phases follow at once,
also on a paused account. Turned on, a server that waits in the rescue system
already is moved back from then on when it restarts.

A create, and a patch that names `acquisition`, record `acquisition:
on` or `acquisition: off` in the `api.write` audit event, and what the
request made of the three settings: `rescueRequired` (`on`, `off` or `not
answered`), `newServers` and `trustFirstHostKey` (`on` or `off`), a patch only those
that it changed, with `rescueRequiredBefore`, `newServersBefore` and
`trustFirstHostKeyBefore`.
A create with
`inspection`, and a patch that changes `registerKey`, record
`registerKey: on` or `registerKey: off`.

On a cluster whose CRDs are older than meshi, a create and a patch that
turn `registerKey` on, also by leaving it out, answer `500`:

```
the MeshiAccount CRD in the cluster (meshiaccounts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know
spec.inspection.registerKey; upgrade meshi's CRDs (docs/install.md), then try again, or send registerKey: false
```

Nothing is stored then, no Secret either. A request that gives
`acquisition.rescue`, and one for a new account that would have `required` by itself,
answer `500` there in the same way (`... does not know
spec.acquisition.rescue; ... or send acquisition.rescue: null`).

In a patch's `inspection` for an account that has inspection already, a
key or a password left out (or `""`) is kept (meshi makes no key then:
that is the [new key](#a-new-ssh-key) request), a new one replaces it (written into `<name>-ssh` or
`<name>-ssh-password`; a Secret of that name the API did not make is
`409`, and so is a new password for an account that names a password
Secret of its own, whatever its name: change that Secret with
kubectl), and `null` removes it (`"sshPrivateKey": null`, `"password":
null`) and deletes the Secret the API made for it. The account must keep
a key or a password: removing the last one is `422` (`inspection: the
account would have neither a key nor a password to log in with; keep
one, or turn inspection off (inspection: null)`). `user`, `port`, `auto`
and `passwordToNewHostKey` are taken as sent, their defaults when left
out; `registerKey` stays as it is when left out, and goes off with the
key. The API keeps the account's `meshi.zhurko.de/ssh-key` annotation
with the key it writes into `<name>-ssh`, and removes it when the
account stops naming that Secret. The audit event `api.write` records
`sshKey` and `password` as `set`, `replaced` or `removed`, `sshKey` as
`generated` for a key meshi made, with the caller; never a value. A patch
checks every Secret it writes (the credentials, the key, the password)
before it writes the first, so a `409` for one of them changes nothing.
When another request (or kubectl) writes `<name>-ssh` between the
patch's key and its change of the account, the patch changes nothing on
the account and answers `409` (`the SSH key of meshiaccount
default/robot-main changed meanwhile; ask again`): the annotation names
the key that went in last.

A patch that changes the account's key, or takes it away (`inspection:
null` too), is `409` while an `acquire-rescue` of one of the account's hosts
is under way, or an `install` is requested or under way (`meshiaccount
default/robot-main has acquire-rescue under way on robot-main-2345678;
wait for it or cancel it`): the rescue system is armed with the key, and
an install gives its public half to the new system. An `acquire-rescue` that
waits for its turn does not count. It is `409` as well
while servers of the account are in a rescue system that was not started
with the new key, and goes on letting the old key in (`2 servers of
meshiaccount default/robot-main wait in the rescue system
(robot-main-2345678, robot-main-2345679), and they go on letting the old
key in as root until they restart: send force: true to change the key all
the same`). With `"force": true` in the patch the key is changed, no
server restarts, and the audit event has `force: true` ([another key while
servers wait](accounts.md#another-key-while-servers-wait)). It does not
help against the first of the two.

Deleting an account deletes its hosts but the archived ones, so it is
`409` while one of them is claimed (`consumerRef`) or held
(`spec.hold`), as deleting such a host itself is. Archived hosts stay:
they have no owner. The API first removes the account's owner reference
from an archived host that still has one (archived with kubectl a moment
before).

#### A new SSH key

`POST /api/v1/accounts/{namespace}/{name}/ssh-key`, without a body or with
`{"force": true}`, makes a new Ed25519 key for an account with inspection and writes it
into `<name>-ssh`: the data of a Secret the API made is replaced, and a
missing one is created, labeled and owned as above. `sshKeyRef` then
names `<name>-ssh` and the annotation says `generated`. `registerKey`
stays as it is; with it on, a sync starts at once and registers the new
key at the ISP. An account that logs in with a password only gets the
key next to its password; one that names a Secret of its own is pointed
at `<name>-ssh`, and its Secret stays as it is. The answer is the
Account with the new key's `ssh`.

- `422` for an account without inspection (`inspection: meshiaccount
  default/robot-main has no SSH settings (spec.inspection); turn SSH on
  first`).
- `409` when a Secret `<name>-ssh` is there that the API did not make,
  with advice; and when another key went into `<name>-ssh` before the
  account named the new one (`the SSH key of meshiaccount
  default/robot-main changed meanwhile; ask again`), which leaves the
  account as it was; and while an `acquire-rescue` or an `install` of
  one of the account's hosts is requested or under way, or, without
  `force`, while servers of the account are in a rescue system, as for a
  patch.
- `403` without `accounts.write` in the namespace, `404` for an account
  that is not there or that the caller may not read.
- The audit event `api.write` records `sshKey: rotated` when the key
  replaced one in `<name>-ssh`, `sshKey: generated` when the Secret was
  new; meshi's log has `account SSH key rotated` (or `generated`) with
  the new fingerprint and the caller.

Servers that hold the old public key keep it, and no longer let meshi
in by key: meshi removes nothing from them
([accounts](accounts.md#a-new-key)).

### OS profiles

| Method and path | Permission | Body | Answer |
|---|---|---|---|
| `GET /api/v1/osprofiles?namespace=` | `inventory.read` | | `{"items": [OSProfile]}`, your own, sorted by namespace, name |
| `POST /api/v1/osprofiles?dryRun=` | `accounts.write` | `{"namespace", "name", "yaml"}` | `201` OSProfile; with `dryRun=true`, `200` and nothing stored |
| `GET /api/v1/osprofiles/{namespace}/{name}` | `inventory.read` | | OSProfile |
| `PATCH /api/v1/osprofiles/{namespace}/{name}?dryRun=` | `accounts.write` | `{"yaml"}`, which replaces the text whole | OSProfile |
| `DELETE /api/v1/osprofiles/{namespace}/{name}` | `accounts.write` | | `204` |
| `GET /api/v1/osprofile-catalogue` | `inventory.read` | | the published profiles, below |
| `GET /api/v1/osprofile-catalogue/{name}` | `inventory.read` | | a published profile's file, below |

```console
$ curl -s -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    "$API/osprofiles?dryRun=true" \
    -d '{"name": "web", "yaml": "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"}'
```

- `POST` without `namespace` takes the default namespace. It needs
  `accounts.write` there: `404` when the caller cannot read the
  namespace, `403` when it reads it only.
- The text is checked before it is stored, as far as that goes without
  the storage. `422` names the field, `yaml` or `name`, with ump's
  message: a field ump does not know, a `name` in the text that is not
  the profile's, a key reference that means nothing in meshi ([keys of
  users](profiles.md#keys-of-users)), a text beyond meshi's
  [limits](profiles.md#limits) (65536 bytes, no YAML aliases, no repeated
  keys), a name that cannot name a profile. A namespace meshi does not watch is `422` as
  well, and so is meshi's own while sign-in sessions are on. `409` when
  the profile exists.
- Of two changes of a profile at once, the later one stays. `409` when
  the profile keeps changing while meshi tries.
- `GET` may be behind a write for a moment; the answer of the write has
  the profile as it is stored.
- Whether the storage has the entries the profile names is not checked
  then. The answer has `checked: false`, and a `GET` a moment later has
  the result in `valid`.
- **`dryRun=true`** checks the write and stores nothing. The answer is
  the profile as it would be, with `valid` from a whole check, the
  storage's entries included, or the error the write would get. An
  allowed check leaves no `api.write` event in the audit log. Any other value than
  `true` and `false` is `400`.
- kubectl writes skip these checks. The profile then says `Invalid` in
  `valid`.

`GET /api/v1/osprofile-catalogue`:

```json
{
  "storage": "https://ump.zhurko.de/dl",
  "builtin": false,
  "fetchedAt": "2026-12-16T10:00:00Z",
  "error": "",
  "profiles": [PublishedProfile]
}
```

- The offered profiles come first, in meshi's order, then the others.
- `builtin`: the storage has no index, and the list is the one meshi's
  ump was built with.
- The answer is `200` also when the storage cannot be read. `error` then
  says why, and `profiles` is the list read before, or empty.
  `fetchedAt` is when the list was read, `null` when it never was.
- meshi keeps the list for an hour and asks again a minute after a
  failure at the earliest. A request waits at most 10 seconds for the
  storage.

`GET /api/v1/osprofile-catalogue/{name}` answers `{"source":
"published", "name", "yaml", "problem"}`: `yaml` is the file as the
storage has it, its comments included, or `""` when this meshi's ump
cannot read it, or when it is beyond meshi's
[limits](profiles.md#limits); `problem` then says why, and also why a file
it can read cannot be installed. `404` for a name the list does not have, `503
unavailable` when the storage cannot be read.

### Hosts

| Method and path | Permission | Body | Answer |
|---|---|---|---|
| `GET /api/v1/hosts?namespace=&account=&phase=&provider=&location=&power=&acquisition=&disks=&rescue=&q=&selector=` | `inventory.read` | | `{"items": [Host], "total": n}` |
| `GET /api/v1/hosts/{namespace}/{name}` | `inventory.read` | | HostDetail |
| `GET /api/v1/hosts/{namespace}/{name}/disks` | `inventory.read` | | [HostDisks](#what-is-on-the-disks) |
| `POST /api/v1/hosts/{namespace}/{name}/disks/plan` | `inventory.read` | DiskWish | [DiskPlan](#deciding-about-the-disks) |
| `PUT /api/v1/hosts/{namespace}/{name}/disks/decision` | `hosts.install` | DiskDecisionRequest | HostDisks |
| `DELETE /api/v1/hosts/{namespace}/{name}/disks/decision?resourceVersion=` | `hosts.update` | | HostDisks |
| `PATCH /api/v1/hosts/{namespace}/{name}` | `hosts.update` | HostPatch | HostDetail |
| `DELETE /api/v1/hosts/{namespace}/{name}` | `hosts.delete` | | `204`; `409` when claimed or held, or while an operation of several steps is under way or requested |
| `POST /api/v1/hosts/{namespace}/{name}/login/host-key` | `hosts.update` | `{"port": 22}`, optional | [HostKeyAnswer](#a-login-for-one-server) |
| `PUT /api/v1/hosts/{namespace}/{name}/login` | `hosts.update` | HostLoginInput | HostDetail |
| `DELETE /api/v1/hosts/{namespace}/{name}/login` | `hosts.update` | | HostDetail |
| `GET /api/v1/hosts/{namespace}/{name}/terminal` | `hosts.shell`, a signed-in person | | [a WebSocket](#a-terminal-on-a-host); `404` while terminals are off |
| `POST /api/v1/hosts/{namespace}/{name}/actions` | `hosts.operate`; `hosts.update` too for `set-rdns`, `accept`, `acquire-rescue` and `hold`; `hosts.install` too for `install`, `release` and `inspect` with `folders`; `hosts.force` too with `force` | Action | `202` `{"operation": Operation}`; `200` for an `install` with [`?dryRun=true`](#checking-an-install) |
| `DELETE /api/v1/hosts/{namespace}/{name}/actions/{id}` | `hosts.operate`; and what the action needs besides (`hosts.update` for `set-rdns`, `accept`, `acquire-rescue` and `hold`, `hosts.install` for `install` and `release`); `hosts.force` too on a claimed host | | `202` `{"operation": Operation}`, as it stood; `404` when the host has no request of that ID; `409` for a cleanup, a running operation of one step, or a `give-back` |
| `POST /api/v1/hosts/{namespace}/{name}/archive` | `hosts.update` | `{"reason": "..."}`, optional | HostDetail |
| `DELETE /api/v1/hosts/{namespace}/{name}/archive` | `hosts.update` | | HostDetail |

Filters are exact matches and combine (AND); `phase`, `provider`,
`location`, `power`, `acquisition`, `disks` and `rescue` take
comma-separated lists;
`acquisition` takes the states of a Host's `acquisition.state`
(`?acquisition=waiting,inProgress,failed,ruledOut` lists the hosts that
are not acquired), `disks` the words of its `disks.word`
(`?disks=has-data,cannot-tell` lists the hosts with something to lose;
a host nobody looked at counts as `not-looked`, and so does one whose disks looked
empty until an install wrote to them), and `decide` for the
hosts that wait for a decision about their disks (`disks.waits`), and
`rescue` the states of its `rescue.state` (`?rescue=Ready` lists the hosts
whose servers wait in the rescue system), and `MoveFailed` for the hosts
whose last move there did not go through (`moveFailed`). The list leaves archived hosts out unless `phase`
names `Archived`: `?phase=Archived` lists the archive. `q` matches,
case-insensitively, a substring of the name, server name, server ID,
IPv4, IPv6, product, location, CPU model or description. `selector` is a
Kubernetes label selector (`role=worker,env!=dev`); a bad one is `400`.
`total` is the number of items.

Items come in the UI's order: by namespace, then by server name,
ignoring case, then by object name (`name`), so two servers of one name
keep a stable order. A host with an empty `serverName` sorts by its
object name in its place.

HostPatch (all optional):

```json
{"maintenance": true, "description": "disk 2 replaced", "labels": {"role": "worker", "old": null},
 "price": {"amount": 49.5, "currency": "EUR", "period": "month"}, "since": "2024-03-01"}
```

`labels` merges: a value sets, `null` removes. Keys under
`meshi.zhurko.de/` and invalid keys or values are `422`. `description`
takes at most 1024 characters, as for accounts.

`price` sets your price (`spec.price`), which wins over the provider's;
`null` removes it. It needs all three fields: `amount` a number from 0
to less than 1,000,000,000 with at most 6 decimals, `currency` three
capital letters, `period` `month` or `hour`; a wrong value is `422`
naming the field (`price.amount: ...`); a wrong JSON type (an amount as
a string) or a field it does not have (`source`) is `400`. `since` sets
the day the server came to you (`spec.since`): a date, `YYYY-MM-DD`,
not after today; `null` removes it. The answer shows `price` and
`since` as they now count. See [your price and your
date](hosts.md#your-price-and-your-date).

The API writes as field manager `meshi` and has Kubernetes check the
patch strictly. A cluster whose MeshiHost CRD is older than meshi does
not know `spec.price` and `spec.since`; there a patch with them is
`500` with a message that names the CRD and says to upgrade it
([upgrade](install.md#upgrade)), not a success that drops them.

Deleting a host removes it from the inventory only; if its account
still lists the server, the next sync brings it back (`Pending`),
without its `arrival`: with acquisition on, meshi logs in to it by itself. (Where the
account has meshi take its [new servers](accounts.md#new-servers-by-themselves), it comes
back with `Before`, and meshi does not.)
To keep a record of a server you gave up, archive it instead.

An archived host takes the PATCH of `price`, `since`, `description` and
`labels`, to correct its record; `maintenance` is `409`. A change of
`price` or `since` changes the archive's `price` and `since` with it.
A patch with `price`, `since` or `maintenance` is locked to the host's
`resourceVersion`, as archiving is: a host archived or restored
meanwhile is read again and checked again.

#### What is on the disks

`GET /api/v1/hosts/{namespace}/{name}/disks` answers everything the last
look found that went through. It only reads: `inspect`, `acquire`,
`acquire-rescue` and `install` look.

```json
{
  "host": "robot-main-2345678",
  "resourceVersion": "48213",
  "survey": {
    "at": "2026-12-12T10:00:00Z", "from": "running",
    "hash": "87e97baee0f9b94efbb36520b518d7a6f19088c950f1b7b5cc0dcbf544cead00", "stale": false,
    "word": "has-data", "sentence": "Debian 13, and a volume group \"data\" with 5 volumes, at least 772 GB used",
    "up": 18523400,
    "machine": {"vendor": "ASUSTeK COMPUTER INC.", "product": "", "serial": "", "uuid": "a1b2c3d4-0000-1000-8000-d05099000001"},
    "systems": [{"name": "Debian 13", "id": "debian", "version": "13", "hostName": "worker-07", "root": "t12", "running": true}],
    "disks": [{"key": "d4405e864f0", "name": "nvme0n1", "model": "SAMSUNG MZVL2512HCJQ-00B00",
               "id": {"kind": "serial-nvme", "value": "s675nx0t100001"}, "size": 512110190592, "kind": "nvme",
               "readOnly": false, "seenAs": [], "unusable": "", "word": "has-data"}, {"...": "..."}],
    "things": [{"key": "t6", "on": ["t5"], "kind": "volume", "name": "data/pg",
                "id": {"kind": "lv", "value": "w0rurb-k39w-dtnl-hx2j-meml-vowm-kvftsd"}, "holds": "xfs", "label": "pgdata",
                "start": 0, "size": 499999834112, "used": 280000000000, "at": ["/var/lib/postgresql"],
                "mounted": true, "written": -1, "role": "data", "needs": [], "folders": []}, {"...": "..."}],
    "groups": [{"kind": "lvm", "name": "data", "uuid": "qym5br-zkic-qqor-1ndy-t524-mmt7-xjssyx", "level": "", "size": 4000783007744, "free": 2300737454080,
                "disks": ["dca709b3269"], "members": ["t5", "t6", "..."], "missing": 0}],
    "notes": [{"code": "locked", "text": "\"data/vault\" is encrypted and locked", "key": "t9"}],
    "tooMany": 0
  },
  "reason": ""
}
```

- `survey` is `null` when nobody looked, when no look went through, when
  another version of meshi wrote it in a form this one does not know, and
  when an install wrote to the disks since, and the look had found them
  empty. `reason` says why the last look failed, that meshi cannot read
  what it found, or `an install wrote to its disks since meshi last looked
  at them`. `resourceVersion` is the `MeshiHostDisks`'s, `""` without one.
- `nothingToLose` is `true` while a decision holds that lets everything on the
  disks go: `acquire-rescue` then resets the server when it does not shut down,
  without `hard`. The UI asks for `hard` by it.
- `stale` is `true` when the look is older than seven days.
- `things` are what lies on the disks: partitions, arrays, volumes,
  containers, snapshots, and whole disks that hold something. `on`,
  `needs`, a system's `root` and a group's `disks` and `members` name
  disks and things by their `key`, which is good within one answer.
- Sizes are in bytes, `up` and `written` in seconds; `written` is how
  long before the look something was last written to. `-1` is a number
  that is not known.
- `folders`, on the root of a system, are folders where data usually is
  and places where more of the root's file system is mounted, with their
  sizes. No names or contents of files are in the answer.
- With more than 512 things (or 64 disks), `tooMany` is how many there
  are, and `things` and `groups` (and `disks`) are `[]`.
- The names, labels and places come from the server. Show them as text,
  and as the server's.

A change is an event of the host on the [stream](#get-apiv1events): read
this again when the host's `disks.at`, `disks.decision` or
`disks.decidedAt` changes.

With the right to install in the namespace, `folders` also holds the
folders that an `inspect` with the parameter `folders` measured: the 64
largest up to two levels deep on each system's root, not only the known
data folders; for others the answer leaves them out.

#### Deciding about the disks

A person decides what may happen to a server's disks
([hosts](hosts.md#what-happens-to-a-servers-disks)). The decision is
ump's: the API takes a wish, has ump make the decision from the stored
look, and words nothing itself. Nothing here reaches a server, and a
decision starts nothing.

The wish (DiskWish), at most 32 KiB:

```json
{"way": "disks", "allow": "listed",
 "disks": [{"key": "d4405e864f0", "use": "system"}, {"key": "d4187e1379f", "use": "system"}, {"key": "dca709b3269", "use": "leave"}],
 "volumes": []}
```

- `way` is `erase` (everything, but the provider's volumes, USB and
  read-only disks), `disks` (each disk of the look once, with `use`
  `system`, `erase` or `leave`) or `keep` ([keep the data, replace the
  system](hosts.md#keeping-the-data)).
- `allow` is `listed` (or left out) for a server that was looked at.
  For one that nobody looked at, a decision without a look: `ifBlank`,
  `ifOldSystem` or `anything`, with `way` `erase`.
- `volumes` are the keys of the provider's volumes that are to be erased
  too.
- `keep` is for the way `keep`, and may be left out: `{"root": "",
  "keepRoot": false, "format": []}`. `root` is the key of the thing with
  the old root, needed where there are two old systems; `keepRoot` keeps
  the old system's files in a folder of the new one; `format` are the
  keys of further volumes to format.

`POST .../disks/plan` answers what the wish would do, and stores nothing.
The body may add `free`, to learn whether saving it so needs the name,
and `profile` with `profileSource`, as an `install` takes them, to learn
whether that system can be installed so (DiskPlan):

```json
{"resourceVersion": "48213",
 "disks": [{"key": "d4405e864f0", "use": "system", "text": "erased for the new system: …"}, {"...": "..."}],
 "gone": [{"key": "t14", "kind": "volume", "role": "system", "system": true, "name": "md1", "disks": ["d4405e864f0", "d4187e1379f"],
           "at": "", "mounts": [], "canErase": false,
           "text": "Debian 13", "holds": "ext4", "closed": false, "size": 510000000000, "used": 12000000000,
           "mounted": true, "folders": ["/srv"], "count": 0}],
 "stays": [{"kind": "volume", "role": "data", "name": "data/pg", "...": "..."}],
 "problems": [], "warnings": [],
 "hash": "5a0c…", "loses": true, "lost": {"count": 3, "used": 13000000000},
 "kept": 5, "expires": "2027-01-19T10:00:00Z", "needsName": false, "nothingToLose": false}
```

- `problems` say why the wish cannot be fulfilled, each with the `field`
  of the wish and the `key` of the disk where it is about one, in ump's
  words: `"md1" lies on nvme0n1 and nvme1n1: choose the same for both`.
  `hash` is `""` then. `warnings` are ump's too, such as an old system
  that stays.
- With the way `keep`, a problem with the `field` `way` says that it is
  not possible on this server, or not with that `profile`; one with
  `keep.root`, that there are two old systems and which one goes is to be
  chosen; one with `keep.format[0]`, that this volume cannot be
  formatted. The `hash` does not depend on `profile`.
- `key` of an item is the thing's in `survey.things`, `""` where it
  stands for more than one, and in a saved decision. `disks` is `[]` for
  something nobody can say the disk of: it counts as gone. The rest is of
  the way `keep`: `at` is where the old system has what goes (`/` for its
  root), `mounts` where the new system mounts what stays (`{"at": "/var.old",
  "was": "/var", "needs": ""}`, `was` where that is another place than
  before, `needs` `unlock` where somebody has to give a passphrase), and
  `canErase` that the wish may name it in `keep.format`.
- `loses` says whether anything known is lost; `lost` how many things
  and how much they hold, as far as that is known. `kept` is how many
  volumes and partitions with data stay. `expires` is when the
  decision would run out if it were saved now: 30 days where something
  known is lost, else `null`. It is `null` as well while meshi sees the
  server ready in the rescue system, or a move there is under way: [no
  decision runs out then](hosts.md#when-a-decision-holds). `needsName` says
  that saving it needs the host's object name in `confirm`. `nothingToLose`
  says that everything on the disks may go once it is saved, as the same field
  of `GET .../disks` says it of the decision that is kept.
- A plan takes at most 5 seconds, and a replica makes at most 4 at a
  time; others wait for their turn within that time, else `503`.

`PUT .../disks/decision` saves it. The body (DiskDecisionRequest) is the
wish, with the `hash` and `resourceVersion` of the plan the person saw,
`free`, a `note` (at most 256 bytes of text) and, where `needsName` says
so, `confirm`:

```json
{"way": "erase", "hash": "5a0c…", "resourceVersion": "48213", "free": true, "note": "for the new shop", "confirm": "robot-main-2345678"}
```

The API makes the decision again from the stored look and takes it only
when its hash is the one the person saw; it writes it locked to that
`resourceVersion`. A list of what is lost from the client is no field:
`gone`, `stays` or `text` in the body are `400`. `free` lets others use
the server without another question. The name is needed when `free` is
on and something known is lost, and for a decision without a look that
frees the server or allows `anything`. `free` is refused for a decision
that leaves data on a disk it writes to, as the way `keep` does. Saving
the same wish after a newer look renews a decision. The answer is the HostDisks, with:

```json
{"decision": {"way": "erase", "allow": "listed", "free": true, "source": "Person", "like": "", "policy": "",
              "by": "user:anna", "at": "2026-12-20T10:00:00Z", "expires": "2027-01-19T10:00:00Z",
              "note": "for the new shop", "disks": [{"...": "..."}], "gone": [{"...": "..."}], "stays": [],
              "usedBy": "", "hash": "5a0c…", "survey": "87e9…", "words": "erase everything: …",
              "loses": true, "lost": {"count": 7, "used": 772000000000}, "kept": 0, "keepRoot": false, "problem": ""},
 "lastCheck": {"operationID": "6f1c0f3e9b2a4d1e", "at": "2026-12-20T09:58:00Z", "result": "Same",
               "decision": "", "survey": "87e9…", "differences": [], "plan": ""},
 "condition": {"status": "True", "reason": "Freed", "message": "anna said on 20 Dec that its disks may be erased"}}
```

- `decision` is `null` while nobody decided. `source` is `Person`,
  `Release` for one a release wrote, or `Policy` for one of the account's rule for [new
  servers](hosts.md#a-new-server-that-meshi-moves-there-by-itself): `policy` is
  `newServers` then, and `by` `meshi`. `Same` comes later. You can take back or replace the
  rule's like any other.
  `problem` says why meshi cannot read a stored decision; the lists are
  empty then, and the host counts as undecided.
- `lastCheck` is the last look compared with the decision (`decision`
  is its hash), or without one with the look before: `result` `Same`,
  `Different` or `Refused`, and the `differences` in ump's words. `plan`
  is what ump's installer said it would write, as its JSON, where an
  install with the way `keep` asked it; it can name folders of the old
  system, so it is `""` for those without `hosts.install`.
- `condition` is the host's condition `DisksFree`, judged again by the
  clock on every read ([reasons](reference.md#meshihost-conditions)).
- `written` is `null` unless an install took the decision: then it is
  what that install may write to, `{"operationID", "at", "disks":
  [{"key", "model", "size", "use"}]}`, `use` being `system` or `erase`
  and `key` the disk's in the look the decision was made from (`""`
  where meshi cannot tell which disk there it is). A retry of a
  half-written install counts these disks as its own. `disks` is `[]` where
  the database [lost its last
  changes](troubleshooting.md#a-host-says-that-the-database-lost-its-last-changes)
  with them.
- `afterwards` is `null` until an install looked at its new system:
  `{"operationID", "at", "result", "missing"}`, `result` `Passed`,
  `Failed` (`missing` says what was to stay and is not there) or
  `NotLooked`.
- `lastCheck.operationID` is the operation whose look it was; an install
  stores its second look there before it goes on or ends.

While an install under way has not yet taken the decision (`usedBy` is
`""`), the decision can still be changed or taken back: the install then
ends with nothing written. Once it took it, both are `409` until the
install ended.

`DELETE .../disks/decision?resourceVersion=48214` takes it back, locked to
that version (`422` without one, `404` when there is no decision).

Refusals:

| Status | Text |
|---|---|
| `409` | `bob decided about ax41-05 2 minutes ago: erase everything. Look at it again` |
| `409` | `ax41-05 was looked at again since you opened this: data/mail (40 GB) is new` |
| `409` | `an operation is under way on ax41-05: cancel it first`: an operation other than an install |
| `409` | `an installation is under way on ax41-05: cancel it first`: an install took the decision |
| `409` | `ax41-05 is claimed by …: what is on it is the cluster's` |
| `409` | `bob left ax41-05 alone on 17 Dec: it is in use. Release it first` |
| `409` | `nobody has looked at the disks of ax41-05: look at it first, or decide without looking` |
| `409` | `an install wrote to the disks of ax41-05 since meshi last looked at them: look again, or decide without a look`: a decision from a look that found the disks empty |
| `409` | `an install wrote to the disks of ax41-05 after this look: look at the server first`: a decision that keeps the data, from a look older than the last install that wrote. Where that install did not go through: `...: install again as it was decided then, or look at the server first`; the decision that it had is taken again |
| `409` | `ax41-05 is archived: restore it first` |
| `422` | the plan's problem, with its field: `disks[2].use: "data" lies on V1G0AAAA and V1G0BBBB: choose the same for both` |
| `422` | `free: a server whose data is kept is not for others` |
| `422` | `hash: this is not the decision that the plan showed: ask for the plan again` |
| `422` | `confirm: type the host's name to confirm (robot-main-2345678)`: the host's object name |

Saving and taking back are recorded in the audit log as `disks.decided`
and `disks.decision-removed` ([security](security.md#deciding-about-the-disks)).

#### A login for one server

A host is logged in to with its account's SSH settings. A server that
needs another user, port, key or password gets a [login of its
own](hosts.md#a-server-with-a-login-of-its-own). It
counts as a whole: a field left out has its default, not the account's
value. Setting one starts nothing: ask for `acquire` or `inspect`
afterwards.

`POST .../login/host-key` reads the host key that the server shows, for a
person to compare with what the server's console or the ISP says. meshi
connects to the host's own IPv4 address (`status.addresses.ipv4`) on the
`port` (22 when it is left out or `0`) and to nothing else, and sends no
credentials. Nothing changes, and it leaves no event in the audit log. A
refused permission does.

```json
{"address": "192.0.2.17", "port": 22, "hostKey": "SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E",
 "keyType": "ecdsa-sha2-nistp256", "known": "", "problem": ""}
```

- `hostKey` is the key's SHA256 fingerprint, as `ssh-keygen -l` shows it;
  of a host certificate, the certificate's key. A server has several host
  keys: this is the one it shows meshi, and so the one to put into the
  login.
- `known` is the key that somebody confirmed for the host's login, else
  the one a login saw last; `""` for none. Where it differs from
  `hostKey`, the server was installed anew, somebody confirmed another of
  its keys, or another machine answers.
- `problem` says why no key could be read; `hostKey` is `""` then. It is
  `the host has no IPv4 address`, `nothing answered on port 22 within 10
  seconds`, `the server refuses connections on port 22` or `what answers
  on port 22 did not show an SSH host key`.

It is `409` for an archived host and for one whose server the account does
not list any more, `422` for a `port` that is none, and `503` with
`Retry-After` when more than 4 host keys are read at once.

`PUT .../login` sets the login, or replaces all of it:

```json
{"auth": "Password", "user": "root", "port": 22, "password": "...", "sshPrivateKey": "",
 "hostKey": "SHA256:pFYxIHsPxiuI6Mr1Jv8yD1aZbGQ5vYk7mCq0nLxWt2E"}
```

- `auth` is `AccountKey` (the default: the account's key, with this `user`
  and `port`), `Password` (meshi tries the account's key first, where
  there is one) or `Key` (never the account's).
- `user` is `root` and `port` is `22` when they are left out. An empty
  text is left out too, and so is the port `0`.
- `password` belongs to `Password`, `sshPrivateKey` to `Key`, with the
  same rules as an [account's](#accounts). They come with every request:
  there is no way to keep the one before, or to get it back out.
- `hostKey` is the fingerprint somebody confirmed. `Password` needs it: a
  password goes only to that key. Without it, a login with a key goes to
  the host key that is `known`, or else trusts the first one it is shown.

meshi writes the login into `spec.login` and then the password or the key
into the Secret [`<host>-login`](reference.md#host-login-secret), which
also says which login it is for. So of two requests at once, meshi never
sends the password of one to the port or the host key of the other. All
of these refusals come before anything is written:

| Status | Text |
|---|---|
| `422` | every wrong field at once, such as `port: must be between 1 and 65535, not 70000`, `password: is required for auth Password`, `hostKey: is required for auth Password: a password goes only to a host key that somebody confirmed` or `sshPrivateKey: does not belong to auth Password`. No text repeats what was sent, but for a port |
| `422` | `auth: the host's login uses the account's key, and the account has none` |
| `409` | `worker-07 is archived: restore it first` |
| `409` | `worker-07 is not listed by its account any more, and its address may be another server's by now` |
| `409` | `worker-07 has inspect, asked for by alice; wait for it`: an operation is requested or under way |
| `409` | `worker-07 is being installed for meshimachine clusters/first-abc, or such an install did not finish: nobody confirms a host key for it`: an [install for the cluster](hosts.md#installing-a-claimed-host) that claimed the host is asked for, runs, or left it held |
| `409` | `the Secret robot-main-2345678-login was not made by meshi: change it there, or delete it` |
| `500` | the cluster's MeshiHost CRD is older than meshi and does not know `spec.login` (upgrade the CRDs) |

A held host and one in maintenance take a login too, and so does a claimed one that is
not being installed: it is only stored. Two refusals come after `spec.login` was written. meshi then sends
nothing to the server that was not given for the login the host has: where
only the password is a new one, the one before stays in use. The same
request again sets the login:

| Status | Text |
|---|---|
| `409` | `the login of worker-07 changed meanwhile; ask again`: another request set or removed one at the same time, or archived the host |
| `500` | `the login of worker-07 is stored, its password is not: ask again` (or `its private key is not`) |

`DELETE .../login` removes the login, and its Secret where meshi made it.
The host is logged in to as its account says again. The answer is `200`
also for a host without a login, which every archived host is, and it goes
through when the account does not list the server any more. For a host
with a login it is `409` while an operation is requested or under way.

meshi itself removes a login once an install has taken the server's old
system away, and when the host is archived. The `api.write` audit event
of a `PUT` and a `DELETE` has in its `details` what it does to the `login`
(`set`, `replaced`, `removed`), and for a `PUT` whose fields are right
`loginAuth`, `loginUser`, `loginPort` and `hostKey`, whether it went
through or not, and never the password or the key.

#### A terminal on a host

`GET /api/v1/hosts/{namespace}/{name}/terminal` opens a shell on the server,
over a WebSocket. It is there only while `terminal.enabled` of `auth.yaml` is
true; else the path answers `404 not_found`, as one that does not exist. [The
terminal](security.md#the-terminal) says what it takes to get one, and what
that is worth. meshi's own page is [the button Terminal](ui.md#a-terminal-on-the-server)
of the UI.

**The handshake** is a `GET` with the session's cookie and an `Origin` that is
the one of `publicURL` to the letter. Where `publicURL` is a name of this
machine, it is the address that was asked (`http://localhost:9090` through a
port-forward on that port). An `Authorization` header is not taken. The
answers before the WebSocket:

| HTTP | code | When |
|---|---|---|
| `401` | `unauthorized`, `invalid_session`, `session_ended` | there is no session, or it ended; or a wrong token in an `Authorization` header, which [counts as everywhere](#errors) |
| `403` | `forbidden` | `hosts.shell` is missing in the namespace, the `Origin` is another one, or it is a shared token: in an `Authorization` header, or typed into the sign-in page |
| `404` | `not_found` | terminals are off, or the caller does not read the namespace |
| `426` | `bad_request` | this is not the handshake of a WebSocket, or a proxy took that out of it |
| `503` | `auth_unavailable` | meshi cannot check the session now |

A browser tells its page nothing about a refused handshake. So all that comes
later is said in messages, a page's 11th terminal included.

**Messages** are text frames with a JSON object, at most 64 KiB, and unknown
fields are refused. The page begins, within 5 seconds:

```json
{"type": "open", "ticket": "<X-Meshi-Factor's value>", "login": "root 22 SHA256:...",
 "looked": true, "confirm": "", "cols": 80, "rows": 24}
```

- `ticket` is [the proof of the second factor](#a-second-factor-again). While
  terminals are on, `POST /api/v1/session/factor` gives none to people whom
  meshi cannot ask, nor for a sign-in at a provider whose `maxAuthAge` is longer
  than `sessions.codeValidFor`.
- `login` is the text `ssh.login` of the host that the person saw. Another one
  than the host's login now, and nothing logs in.
- `looked` says that the person compared the host key and that it is the
  server's. It is needed while `ssh.lookedAt` is `false`.
- `confirm` is the host's name, typed, for a host that a cluster claimed.
- `page` is the value of `X-Meshi-Page`, where the session has one (an `http`
  `publicURL`): a browser sends no header of its own with a handshake.
- `cols` and `rows` are 1 to 1000.

meshi answers with one of these two:

```json
{"type": "opened", "id": "4f1c9a7e2b6d8035", "endsAt": "2026-12-12T11:00:00Z", "idleSeconds": 900}
{"type": "ended", "reason": "not-opened", "problem": "no-ssh", "message": "This server does not accept SSH, ..."}
```

`id` is the terminal's in the audit log. After `opened`, binary frames are what
is typed, and what the shell shows. The other messages:

| From | Message | What it means |
|---|---|---|
| the page | `{"type": "resize", "cols": 100, "rows": 30}` | the new size |
| the page | `{"type": "shown", "bytes": 4096}` | it has drawn so many bytes since it said so last. With 512 KiB not drawn meshi stops reading from the server |
| the page | `{"type": "active"}` | a person pressed a key or used the mouse in the terminal; send it at most every 30 seconds. Nothing else counts against `terminal.idleTimeout`, and it counts as activity of the session |
| the page | `{"type": "extend", "ticket": "..."}` | with a new proof the end moves to `terminal.maxDuration` from now, and `opened` comes again. Without one that counts comes `{"type": "not-extended", "factor": "code", "message": "..."}`, and the terminal goes on until the end it had |
| the page | `{"type": "ping"}` | is meshi still there? A browser shows its page nothing of the WebSocket's own signs of life. It counts as no use of the terminal |
| meshi | `{"type": "pong"}` | the answer to `ping`, at once |
| meshi | `{"type": "typed", "bytes": 32768}` | so much more of what was typed went to the server; it comes with every 32 KiB. A page keeps at most 256 KiB on the way, or the terminal ends |
| meshi | `{"type": "ended", ...}` | its last message; then it closes the connection |

The `reason` of `ended`:

| `reason` | When |
|---|---|
| `not-opened` | there is no terminal; `problem` says why, below |
| `exited` | the shell ended |
| `closed` | the page closed the connection, does not answer any more, or sent something that meshi does not know |
| `server-gone` | the connection to the server broke, or it gave no sign of life three times in a row, 25 seconds apart |
| `idle` | no `active` for `terminal.idleTimeout` |
| `time-limit` | `terminal.maxDuration` is over |
| `session-ended` | the session ended |
| `not-allowed` | `hosts.shell` is gone; with the `problem` `own-server`, the host is meshi's own machine, or one of `--node-addresses`, and `hosts.shell` is not there in all namespaces |
| `turned-off` | `terminal.enabled` is false now |
| `host-changed` | an operation of several steps began on the server, the host was archived or deleted, or its address or login changed |
| `not-checked` | meshi could not check the session: once while the terminal opens, twice in a row while it is open |
| `stopping` | meshi stops or restarts, also with new values of the chart |

The `problem` of `not-opened`, beside those of `ssh.terminalProblem` ([the
host's detail](#host)):

| `problem` | What stands in the way |
|---|---|
| `factor` | no ticket that counts; `factor` is `code` or `sign_in`, or why there is none, as in [a second factor again](#a-second-factor-again) |
| `login-changed` | the host has another login than the page showed: read the host again |
| `not-looked` | nobody has confirmed this host key yet |
| `no-host-key` | meshi knows no host key: inspect the host first |
| `host-key` | the server shows another key (`hostKey`) than the one meshi knows (`knownHostKey`) |
| `confirm` | the host is claimed, and its name was not typed |
| `no-ssh` | nothing takes SSH on that port now; `message` says whether meshi knows the server from before |
| `no-answer` | nothing answers on that port in 20 seconds |
| `refused`, `new-password` | the server refused the login; or it took the password and wants a new one or something else |
| `no-terminal` | the server gives this key or this user no terminal |
| `credentials` | the key or the password cannot be read |
| `no-host` | the host is archived, deleted, or cannot be read |
| `broken` | the connection ended before a shell started, or the server sent more than a login needs |
| `too-many` | the session has 10 terminals open on this replica |
| `message` | the page did not say in 5 seconds what to open, or said it wrong |

#### Archive and restore

`POST .../archive` archives a host: a server you gave up. meshi keeps
its record and history, counts it nowhere (the hosts list, the
capacity, the monthly cost) and runs no operations on it. The body is
optional (none, or an empty one with any Content-Type); `reason` takes
at most 1024 characters (`422` beyond). The
API writes `spec.archive` (the reason, `archivedBy` the caller's
principal name, `archivedAt` now, the host's price and date) and
removes the host's owner reference to its account and its [own
login](#a-login-for-one-server) in the same write,
locked to the host's `resourceVersion`: a host that changed meanwhile
is read again and checked again. A restored host has no login of its own
until somebody sets one. The `api.write` audit event has the
reason as its `reason`. It answers:

- `409` when the host is claimed, is held (`bob left worker-07 alone on
  12 Dec: it is in use. Release it first`), has an operation request
  that is not done yet, cleans up after an operation of several steps
  (`... is cleaning up after <action>; wait for it`), or is archived
  already,
- `422` when the reason is too long,
- `500` when the cluster's MeshiHost CRD is older than meshi and does
  not know `spec.archive` (upgrade the CRDs).

`DELETE .../archive` restores it: it removes `spec.archive` and adds
the owner reference back in the same write. `409` when the host is not
archived, and when its account is gone or being deleted: nothing would
sync the host, so it would count as the live server its last listing
had, for good. Add the account again first, or delete the host. The
answer's `phase` is the host's phase without the archive.

Both answer at once; the host controller adds the `Archived` or
`Restored` entry to the history and records the event a moment later.
An archived host's actions are `409`; one asked with kubectl ends
`Failed` (`the host is archived`). See
[archiving a host](hosts.md#archiving-a-host).

Action:

```json
{"action": "reboot", "force": false}
{"action": "set-rdns", "params": {"ip": "192.0.2.17", "name": "mail.example.com"}}
{"action": "accept", "params": {"note": "hardware RAID, both drives are there"}}
{"action": "acquire-rescue", "confirm": "robot-main-2345678"}
{"action": "acquire-rescue", "params": {"then": "wait"}, "confirm": "robot-main-2345678"}
{"action": "acquire-rescue", "params": {"then": "wait", "hard": "true"}, "confirm": "robot-main-2345678"}
{"action": "hold", "params": {"note": "runs the old shop"}}
{"action": "release"}
{"action": "release", "params": {"disks": "free"}, "confirm": "robot-main-2345678"}
{"action": "inspect", "params": {"folders": "true"}}
{"action": "install", "params": {"profile": "debian-13", "hostname": "web-01.example.com", "decision": "5a0c…"},
 "confirm": "robot-main-2345678"}
{"action": "install", "params": {"profile": "talos-1.15", "hostname": "web-01", "decision": "5a0c…"},
 "machineConfig": "version: v1alpha1\nmachine: ...", "confirm": "robot-main-2345678"}
```

`action` is one of `refresh`, `inspect`, `acquire`, `acquire-rescue`,
`accept`, `power-on`, `power-off`, `power-off-hard`, `reboot`, `reset`,
`set-rdns`, `install`, `hold`, `release`
([what each does](hosts.md#what-each-action-does)). There is one more, `give-back`, which
nobody asks for but meshi itself (`422`, `action: nobody asks for give-back but meshi
itself, once spec.giveBack of a claimed host orders it`). `params` are the
action's parameters, strings by name; only `set-rdns`, `accept`,
`hold`, `release`, `inspect`, `acquire-rescue` and `install` take any.
`accept` takes:

- `note`: why the host is taken as it is, one line of 1 to 256 bytes;
  spaces around it are dropped.

`hold` takes:

- `note`: why the server is left alone, one line of at most 256 bytes;
  spaces around it are dropped. It may be `""` or left out.

`release` takes:

- `disks`: what happens to the decision about the disks. `ask` (the
  default) takes it away: whoever uses the server next decides. `free`
  decides that everything on the disks may be erased, by others too
  ([deciding about the disks](#deciding-about-the-disks)); it needs a
  look at the disks, and, where there is data or something nobody can
  tell, the host's name in `confirm`; `422` while a decision keeps the
  server's data.

`inspect` takes:

- `folders`: `true` measures the folders up to two levels deep on each
  system's root as well (the 64 largest), not only the known data
  folders, and needs `hosts.install`. Their names are shown only to
  people with that right.

`acquire-rescue` takes:

- `then`: where the server is left once it was read. `back` (the default)
  starts it from its disks again, or switches it off again where it was
  off. `wait` leaves it in the rescue system, ready for an install, until
  somebody restarts it
  ([hosts](hosts.md#a-server-that-waits-in-the-rescue-system)); the
  host's `rescue` says so from then on. Any other value is `422`.
- `hard`: `true` allows the reset of a server that does not shut down within 5
  minutes, and at once of one whose power the ISP does not tell. What its system
  has not written yet is lost. Left out, such a server runs on, and the operation
  fails ([hosts](hosts.md#when-the-server-does-not-shut-down)). It has no effect
  on a server that shuts down, nor on one that answers nothing, whose disks were
  empty at the last look, and on which meshi began no install since: that is
  reset at once in any case. Any other value is `422`, `false` too.

`set-rdns` takes:

- `ip`: one of the host's public addresses: its IPv4, an address of
  its IPv6 prefix, or another address its `reverseDNS` lists. The API
  keeps its canonical form (`2001:DB8::1` becomes `2001:db8::1`).
- `name`: the name the address is to point to, a fully qualified host
  name (one trailing dot is dropped); `""` removes the entry, and
  Hetzner Cloud then gives an IPv4 address its default name again.

A Hetzner Cloud token with Read permission cannot set entries: the
operation fails with Hetzner's message.

`install` takes ([installing an operating
system](hosts.md#installing-an-operating-system)):

- `profile`: the OS profile's name. Required.
- `profileSource`: `published` (the default), a profile ump's storage
  publishes, or `own`, a `MeshiOSProfile` in the host's namespace.
- `hostname`: the new system's hostname: labels of lower-case letters,
  digits and hyphens, 1 to 63 characters each, that neither start nor
  end with a hyphen, joined by dots; at most 253 characters, no dot at
  the end. Required.
- `decision`: the `hash` of the [decision about the
  disks](#deciding-about-the-disks) the caller saw, 64 lower-case
  hexadecimal digits. Left out only for a server whose disks look empty
  and that nobody decided about: meshi then decides in the caller's name
  to write only to blank disks. If an install wrote to the disks since that
  look, look again or decide first.
- `networkFromConfig`: `true` says that the network in Talos's machine
  configuration is right for this server as it is. Without it, a file
  that sets up the network itself and does not name the server's address
  is refused, as the server might not come back. Any other value is
  `422`, and so is the parameter for another system than Talos.

`machineConfig` stands beside `params`, not in them, and only an
`install` of Talos takes it, and needs it: the text of the [machine
configuration](profiles.md#talos), as `talosctl gen config` writes one
for each kind of machine. It holds the cluster's secrets. meshi stores it
in a Secret of its own, [`<host>-install`](reference.md#the-machine-configuration-of-an-install),
until the install has ended, and shows it nowhere: no answer, record,
event, log line or audit event has it. `""` is none. With the rest of the
body it may have 1 MiB.

`confirm` is the host's name, for `acquire-rescue`: it has the server shut down
and restarts it into the ISP's rescue system, with either `then`, and
whatever runs on it stops ([what it
does](hosts.md#acquiring-through-the-rescue-system));
for `install`, which restarts it twice, or once where it [waits in the
rescue system](hosts.md#an-install-on-a-server-that-waits), and writes a new
system to its disks; and for a `release` with `disks` `free` where
something may be lost.
The other actions ignore it, and a request by annotation has none.

`params` of `{}` or `null` are none. The API writes an
`OperationRequest` (a new random ID, `requestedBy` the caller's
principal name: `user:alice`, `token:admin`, `proxy:<name>` or
`anonymous`, and the `params` as checked) into the host's
`meshi.zhurko.de/operation` annotation and answers `202` with the
operation as `Pending`. Its `api.write` audit event has the `action`,
`force` (`true` or `false`) and, once they pass their checks, the
`params` as JSON in its `details`, whether the request went through or
not. A caller without `hosts.operate` is refused before the body is
read: that event has only the method, path and status. It answers:

- `403` for `set-rdns`, `accept`, `acquire-rescue` and `hold` when the
  caller lacks `hosts.update` in the host's namespace, for `install`,
  `release` and an `inspect` with `folders` when it lacks
  `hosts.install`, and
  with `force` when it lacks `hosts.force`,
- `422` for an `acquire-rescue` or `install` whose `confirm` is missing
  or is not the host's name (`confirm: type the host's name to confirm
  (robot-main-2345678)`),
- `422` for `params` the action does not take (any for an action other
  than `set-rdns`, `accept`, `hold`, `release`, `inspect`,
  `acquire-rescue` and `install`, or other names than theirs), a
  missing one, or one the action refuses (`params.name:
  "worker_1.example.com" is no host name: ...`), and for an `ip` that is
  not one of the host's public addresses,
- `409` when the host has an operation request that is not done yet
  (the annotation is there). For an `acquire-rescue` that [waits for its
  turn](hosts.md#one-move-after-another) the answer says that it can be
  withdrawn (`meshihost default/robot-main-2345678 has an acquire-rescue
  request (id ...) that waits for its turn and has not started: withdraw
  it, then ask again`). A move back that [meshi asked for
  itself](hosts.md#when-a-server-that-waits-restarts) and that waits is in nobody's way:
  an `acquire-rescue`, a power action, an `install` and a `hold` take its place, and
  an archive and a decision about the disks go through (one that keeps the data ends
  the move back). For other actions the answer is
  `... restarted while it waited in the rescue system, and meshi moves it back there:
  cancel that, or wait for it`,
- `409` while the host cleans up after an operation of several steps
  (`... is cleaning up after <action>; wait for it`),
- `409` when the host is archived,
- `409` for a power action on a claimed host without `force`, and for an
  `acquire-rescue` or `install` on a claimed host or on a server
  somebody left alone (`hold`), whatever `force` says,
- `409` on a host that is [to be given back](hosts.md#giving-a-claimed-host-back): for
  `power-on`, `reboot` and `reset`, whatever `force` says (`worker-07 is being given back,
  and reboot would start the cluster's system on it again: the last try failed, and the
  next one is at 14:20 UTC: ...`), and for every other action while meshi works on the
  server (`worker-07 is being given back, and takes no other operation while meshi works
  on it: its disks are being erased, 31 %`),
- `409` for `acquire-rescue` on a host held for an install that did not
  succeed, whatever `force` says: its disks may be half-written, and
  `acquire-rescue` would start the server from them (`the disks of
  worker-07 may be half-written by an install, and acquire-rescue would
  start the server from them: install again, or release it first`),
- `409` for `acquire-rescue` when the account does not list the host's
  server (`Missing`), and for `install` (`meshiaccount
  default/robot-main does not list the server of worker-07; install
  needs it listed`),
- `409` for `install` on a host that waits for its acquisition, failed it
  or is ruled out (`worker-07 is Pending: acquire or accept it first`),
  or whose details nobody read yet (`worker-07 is Pending: its details
  are not read yet: refresh it first`),
- `409` for `install` where the [decision about the
  disks](#deciding-about-the-disks) does not let it: a server with
  data that nobody decided about (`worker-07 has data, and nobody
  decided what happens to it`), no `decision` while there is one (`anna
  decided about worker-07 2 minutes ago: install with that decision`),
  another one than there is (`anna decided something else about
  worker-07 2 minutes ago`), one taken back (`the decision about the
  disks of worker-07 was taken back: decide again`), one that no longer
  holds (the message of `Changed` or `RunOut`), and one another install
  has taken (`an installation is under way on worker-07: cancel it
  first`),
- `409` for `install` with a decision of the way `keep` while the server is
  in the rescue system, unless it waits there and its old system [shut down
  before](hosts.md#keep-on-waiting) (`rescue.clean` is `true`): `worker-07
  waits in the rescue system, and an install that keeps its data cannot start
  there: nobody knows whether its old system was shut down cleanly: ...`, and
  what to do,
- `409` for `accept` unless the host's acquisition is `waiting`,
  `failed` or `ruledOut` (`... needs no accept: it is acquired`),
- `409` for `hold` and `release` on a claimed host, whatever `force` says
  (`worker-07 is claimed by meshimachine default/md-0-abc: what is on it is
  the cluster's`), and for `hold` on one that is held (`bob left worker-07
  alone on 12 Dec: it is in use`),
- `409` for `release` on a host that is not held (`worker-07 is not
  held`, and where its history knows who released it last `: bob released
  it on 12 Dec`), and for one with `disks` `free` whose disks nobody
  looked at (`nobody has looked at the disks of worker-07: look at it
  first, or release it with disks=ask`), or whose disks an install wrote to
  since, and the look had found them empty (`an install wrote to the disks of
  worker-07 since meshi last looked at them: look at it first, or release it
  with disks=ask`); `422` for one whose `confirm` is missing where it is
  needed,
- `409` when the host's account does not exist (`... is not there;
  nothing can run its operations`),
- `422` for `acquire-rescue` and `install` when the account has no SSH
  key, when it is a Hetzner Cloud account that does not [trust a rescue
  system's first host key](accounts.md#a-rescue-systems-first-host-key),
  and when the host has no IPv4 address,
- `422` for an `install` whose profile cannot be installed on the
  host: one the storage does not publish or the namespace does not have,
  one that does not resolve, one for another architecture than the
  server's (`params.profile: the profile published/debian-13 is for
  arm64, and worker-07 is amd64`), one ump's installer does not
  cover (its `reason`, [OSProfile](#osprofile)), and, where the decision
  has the way `keep`, one whose system cannot take the old one's place
  (its `keepReason`). While the storage does not answer, the profile is
  checked by the install only,
- for an `install` with Talos and its machine configuration:
  - `422` for a `machineConfig` with another action (`machineConfig: only
    install takes one`) or for another system (`machineConfig: only Talos
    takes a machine configuration, and the profile published/debian-13 is
    for debian-13`), for Talos without one (`machineConfig: is required:
    ...`), and for one that ump cannot read. ump's sentence names the
    file's keys, kinds and lines, and no value,
  - `422` when the file names the host otherwise than `hostname`
    (`params.hostname: the machine configuration names the host "web-02",
    and the request "web-01": change one of them; each machine of a
    cluster needs a name of its own`), for a network in it that needs
    `networkFromConfig`, and when servers reach ump's storage over `http`,
    but for one at a private address (`params.profile: ...`),
  - `409` when the decision gives Talos more than one disk (`Talos takes
    one disk, and the decision about the disks of ax41-05 gives it 2:
    decide again`), and when somebody made a Secret of that name by hand
    (`the Secret robot-main-2345678-install was not made by meshi: change
    it there, or delete it`),
  - `409` when somebody cancelled the install before the file was stored
    (`the install was cancelled meanwhile: ask again`), and `500` when it
    could not be stored: meshi takes the request back then (`the machine
    configuration could not be stored, and the install was cancelled: ask
    again`). Where that fails too, the answer says to look at the host and
    to cancel the install there,
- `422` for `inspect` and `acquire` when meshi has nothing to log in with
  (`action: acquire needs something to log in with: the account has no
  inspection settings (a key or a password for SSH), and the host has no
  login of its own`),
  or an action whose capability the account's provider lacks (`power`
  for the power actions, `describe` for `refresh`, `rescue` and `power`
  for `acquire-rescue` and `install`, `rdns` for `set-rdns`); an account that has not
  synced yet has no capabilities, and then the host controller checks,
- `409` when the account is paused.

`hold` and `release` change only the host. What is said above of the
account does not stop them: they also run while it is paused, and when it
is not there. While any operation of the host is requested or under way,
they are `409` with `an operation is under way on worker-07: cancel it or
wait for it (inspect, asked for by alice)`. They ask for no confirmation
of their own: a client shows its user first whose hold a release ends.

Operation:

```json
{"id": "6f1c0f3e9b2a4d1e", "action": "reboot", "state": "Pending", "message": "",
 "requestedBy": "token:admin", "reason": "", "requestedAt": "2026-12-12T10:01:00Z", "startedAt": null, "finishedAt": null,
 "step": "", "stepIndex": 0, "stepCount": 0, "progress": "", "cleanup": false}
```

`requestedBy` is `meshi` for what meshi asked for by itself. `reason` says why it
did: `restarted` for a server that waited in the rescue system, restarted, and is
[moved back](hosts.md#when-a-server-that-waits-restarts), `new server` for [one of
those](hosts.md#a-new-server-that-meshi-moves-there-by-itself) that meshi moves there;
`""` for everything else.
Later releases may add values.

`step`, `stepIndex`, `stepCount`, `progress` and `cleanup` are for an
operation of several steps, which `acquire-rescue`, `install` and `give-back` are. `step` is
the step under way, forward or of its cleanup, or the one it ended at.
While it runs, `stepIndex` is the step's place (from 1) among the
action's steps, or among the cleanup's steps while `cleanup` is `true`,
and `stepCount` how many there are; both are `0` otherwise. An
`acquire-rescue` ends with `stay` or with `boot-back`, as its `then` says,
and has seven steps either way. `progress`
is its last progress line while it runs, empty once it ended. The
checkpoint, the parameters and the started steps of
`status.lastOperation` are not shown.

From then on the host's `lastOperation` in the API shows the request:
as in the answer (`Pending`, the same `id`) until the host controller
takes it up, then as the controller records it (`Running`, then
`Succeeded` or `Failed`). This holds for requests written with kubectl
too; one that is no valid request shows once the controller records
it as `Failed`. The host's `status.lastOperation` in Kubernetes has a
request only once the controller takes it up. A `refresh`, power or
`set-rdns` operation that hits the provider's rate limit, or an
`acquire` that has to ask the provider for the hardware, goes back to
`Pending` and runs again 5 minutes later. An `acquire-rescue` stays
`Pending` until its turn comes among those of its account; its `message`
says what it waits for ([one move after
another](hosts.md#one-move-after-another)). An operation of several steps stays
`Running` from its first step to its end, through its cleanup.

`DELETE .../actions/{id}` cancels the operation of that ID. With
`?waiting=true` it withdraws a request that waits, and nothing else: an
operation that has begun meanwhile goes on (`409`, `acquire-rescue has begun,
and goes on`). It removes
the request from the annotation, with a patch locked to the host it
read, after the action's own permission checks: `hosts.operate`, and
`hosts.update` too for `set-rdns`, `accept`, `acquire-rescue` and
`hold`, `hosts.install` for `install` and `release` (`403` otherwise). It does not
need `hosts.force`, also for a request that had `force`; on a [claimed
host](hosts.md#claimed-hosts) it does, whatever the operation. A request the controller holds `Pending`
ends `Failed` (`cancelled: ...`); one it never took up is gone, and
`lastOperation` shows the operation before it again. An operation of
several steps stops after the step under way and runs its cleanup, then
ends `Failed`. It answers `202` with the operation as it stood; `404`
when the host has no request of that ID; `409` when that operation is
cleaning up (`... its cleanup cannot be cancelled`), or is an operation
of one step that runs (`<action> is running and runs to its end`), or a
`give-back`, which nobody cancels (`the give-back of worker-07 cannot be cancelled, as a
part of its disks may be erased already; to end one that does not get through, set
spec.giveBack.giveUp ...`, and how far it is). With a
database on a PostgreSQL server it is `409` too for a request from before the
database lost its last changes, as with a standby that took over: `<host>: the
database lost its last changes, and the <action> may have begun before that:
meshi finds out how the server is, so wait for that, and try again if there is
still a reason to`. A new request that would take the place of such a one gets
the same answer. It passes by itself, once meshi has looked at the server. The
`api.write` audit event of a cancellation has the `id` and the `action`. Removing the
annotation with kubectl does the same without meshi's permission checks.

Deleting a host, or its account, is `409` while an operation of
several steps is under way on the host, or requested of it, its
cleanup included: `<host> has <action> under way; cancel it (Cancel on
the host page, or remove the meshi.zhurko.de/operation annotation) and
wait for its cleanup, or wait for it to end`. For an account, every
host whose `spec.accountRef` names it counts, archived ones too, as
the cache had them a moment before.

Both are `409` while the host, or one of the account's hosts, is held:
`bob left worker-07 alone on 12 Dec: it is in use. Release it first`; for
an account, `meshiaccount default/robot-main cannot be deleted while one
of its hosts is held: ` comes before it.

#### Checking an install

With `?dryRun=true` an `install` is checked and not started: with the same
rights and the same refusals in the same order, but `confirm` is neither
asked for nor looked at. Nothing is stored, and no `api.write` audit
event is recorded. When nothing is known against it, the answer is `200`
with what the machine configuration says of itself:

```json
{"machineConfig": {"type": "worker", "cluster": "example", "endpoint": "https://203.0.113.10:6443", "volumes": false}}
```

- `machineConfig` is `null` when the request has none.
- `type` is `controlplane` or `worker`. `cluster` and `endpoint` are `""`
  when the file does not name them.
- `volumes` says that the file gives Talos volumes of its own. Talos
  may take space for them on any disk when it starts, also on one that the
  decision about the disks leaves alone.

What an install finds only when it runs, such as a layout that does not
fit the server's disks, the check does not find either. For another action
the answer is `400` (`dryRun: only install can be checked without starting
it`). Leave `confirm` out of a check: an older meshi does not know
`dryRun`, and then refuses the request instead of starting the install.

### `GET /api/v1/events`

Server-sent events (`text/event-stream`) of changes to hosts and
accounts, for live views. OS profiles are not on it. Needs
`inventory.read`; same credentials (the
UI reads it with `fetch`, not `EventSource`, to send its headers).
Events:

```
event: host
data: {"type": "MODIFIED", "object": Host}

event: account
data: {"type": "DELETED", "object": Account}
```

`type` is `ADDED`, `MODIFIED` or `DELETED`. A comment line
(`: keepalive`) every 25 seconds. The answer carries `Cache-Control:
no-store` and `X-Accel-Buffering: no` (nginx passes it on unbuffered). The first event after connecting is
`event: ready` with `data: {}`; clients refetch their lists then, so
nothing between their last fetch and the stream is lost.

An `account` event comes when the account changes, not when one of its
hosts does: `acquisition.notAcquired` and `acquisition.rescue` have the
counts of that moment, so a client that shows them reads the account again
when a host's `acquisition.state` or `rescue.state` changes. In the same
way a host's `rescue.before` is that of the moment, and changes without an
event as other moves start.

A stream carries the events of the namespaces where the caller holds
`inventory.read`. The credentials and the permissions are checked again
before each event and keepalive.

The stream ends, and the client should reconnect, when the client falls
too far behind (256 events), when one write to it takes longer than 30
seconds (a client that stopped reading), when the caller no longer
reads any namespace, and when its token or session no longer holds:
once a token is rotated or its role turned off, or the session ends,
its open streams end within the token check (5 seconds) and the next
keepalive, and the reconnect gets the `401`.

At most 10 streams per session, 50 per shared token, 50 per client
address in auth mode `none`, and 500 in all on one replica are open at
once. Past that the answer is `429 too_many_streams` with
`Retry-After: 30` (the UI polls the lists meanwhile). A server without
an event stream answers `503 unavailable`. `HEAD` answers the headers
only.

## Sign-in

These routes are served while `auth.yaml` sets `publicURL`, on
publicURL's host; elsewhere they are `404 not_found`, and so is a
method that is off. A meshi without Kubernetes and without an `auth.yaml`
serves them too when [people sign in with
accounts](install.md#sign-in-for-people): its `publicURL` is
`http://127.0.0.1` with the port that it listens on. They need no principal. The `POST`s need
`X-Meshi-CSRF: 1`. A wrong credential counts toward the client
address's throttle (`429 too_many_failures`), and a local user's toward
the lockout ([Lockout and
throttles](authentication.md#lockout-and-throttles)).

| Method and path | Body | Answer |
|---|---|---|
| `GET /api/v1/auth/methods` | | AuthMethods: what the sign-in page offers |
| `GET /auth/login/{provider}?return=&test=` | | `302` to the provider; a browser navigation |
| `GET /auth/callback/{provider}?code=&state=&iss=&error=` | | `302` to the return path, or to `/?signin_error=<code>&ref=<request ID>` |
| `POST /api/v1/auth/login/token` | `{"token"}` | Session; sets the session cookie |
| `POST /api/v1/auth/login/password` | `{"username", "password"}` | SignInStep |
| `POST /api/v1/auth/login/mfa` | `{"code"}` or `{"recoveryCode"}` | SignInStep |
| `POST /api/v1/auth/login/mfa-enrollment` | | `{"secret", "otpauthURI"}` |
| `POST /api/v1/auth/login/mfa-enrollment/confirm` | `{"code"}` | SignInStep with 10 `recoveryCodes`, shown once |
| `POST /api/v1/auth/login/password-change` | `{"newPassword"}` | SignInStep |
| `POST /api/v1/auth/logout` | | `{"providerLogoutURL"}` |

AuthMethods:

```json
{"sessions": true, "publicURL": "https://meshi.example.com", "tokens": true,
 "tokenSessions": true, "pageValue": false,
 "local": {"minLength": 12, "maxLength": 128, "composition": "letters-and-digits"},
 "identityProviders": [{"id": "corp", "displayName": "Corp SSO", "icon": "key",
                        "available": true, "loginURL": "/auth/login/corp"}]}
```

Without sign-in sessions on this host it holds the token field only, and
`publicURL` when it is set, for a link to it. `tokens` says that the page
offers the token field: a shared token is set and, at `publicURL`,
`tokens.uiSignIn` allows it. `tokenSessions` says that a token typed there
becomes a session, which it does at `publicURL` only; anywhere else, also at
another name of the same machine, the page sends it as a bearer token.
`pageValue` says that a local user's session needs `X-Meshi-Page`
here. `identityProvidersAt` is there when a sign-in with the providers
starts elsewhere: `publicURL`, at another name of the same machine.
`local` is there when local users are on. `available` is false while a
provider is not ready. `icon` is one of `google`, `github`,
`microsoft`, `gitlab`, `okta`, `keycloak`, `key`.

**Providers.** `/auth/login/{provider}` sets a short-lived login cookie
and redirects to the provider (authorization code flow with PKCE,
`state` and `nonce`). `return` is a path of meshi to come back to, at
most 512 bytes; anything else becomes `/`. A navigation another site
started is redirected to `/`. Starts are limited to 30 a minute per
client address. The callback checks the login cookie, `state`, the
provider's answer and meshi's rules for the provider, then makes or
finds the user, ends the session the browser had, sets the session
cookie and redirects. A user and a session are made only when a role
binding matches the person. A failed sign-in redirects with one of the
[sign-in error codes](reference.md#sign-in-error-codes); the UI shows a
sentence for each. With `test=1` the sign-in is a [test
sign-in](authentication.md#test-sign-in): it needs a session with
`access.manage`, signs nobody in, and keeps the result in the tester's
session.

**Tokens.** `POST /api/v1/auth/login/token` turns a shared token into a
session of its role; the UI then keeps only the cookie. `404` when
`tokens.uiSignIn` is false, and at another name of the same machine than
`publicURL`'s. Bearer tokens work either way.

**Local users.** The answer of each step names the next one:

```json
{"next": "mfa"}
```

`next` is `done` (the session cookie is set), `mfa` (a code),
`mfa-enrollment` (set up TOTP first), or `password-change` (a temporary
or expired password). Until `done`, a step cookie carries the sign-in
from step to step. After a recovery code the answer has
`recoveryCodesLeft`; after a TOTP set-up, `recoveryCodes`, shown once.
With `done` after a recovery code it has a `newAppTicket` too, with which
the new session can set up another app for ten minutes
([Own session](#own-session)). With `done` after a code of the app, or
after a set-up, it has `factor`, `{"ticket", "validUntil"}`: the proof that
[a second factor again](#a-second-factor-again) is about.

- A wrong password, an unknown user name and a locked user give the
  same answers in the same steps: with MFA required, `next: mfa`, then
  `401 invalid_credentials` at the code step; without, `401
  invalid_credentials` at once. The answer never says which factor was
  wrong. A disabled or inactive user gets `401 user_disabled` or `401
  user_inactive` only once every factor was right, and the same answers
  as a wrong password before.
- `401 invalid_credentials` with the `reason` `clock` at
  `mfa-enrollment/confirm`: the code of the new app is right for another time,
  at most 10 minutes away. The message says how far, and what time meshi has.
  The code is not taken. `POST /api/v1/session/mfa/totp/confirm` answers the
  same; no other route does, so that a sign-in tells nobody that a code was
  nearly right.
- `401 invalid_session` when the step cookie is missing, forged or
  expired, or the user's credentials changed since the password step.
- `422 password_policy` at `password-change`, with the
  [rules](reference.md#password-rules) the new password breaks.

**Signing out.** `POST /api/v1/auth/logout` ends the request's session
(reason `signed_out`) and overwrites meshi's cookies with expired ones,
also without a valid session. With `logout: provider` in `auth.yaml`
the answer names the provider's end-session URL for the browser to go
to next. While the keyring cannot be read the answer is `503` and
nothing is cleared.

## Own session

Any principal. The `POST`s need `X-Meshi-CSRF: 1` without a bearer
token.

| Method and path | Body | Answer |
|---|---|---|
| `GET /api/v1/session` | | Session |
| `POST /api/v1/session/activity` | | `204`; counts as activity for the idle limit; `404` for a bearer token |
| `POST /api/v1/session/password` | `{"currentPassword", "newPassword", "code"}` | `204`; the session cookie is set again |
| `POST /api/v1/session/mfa/totp` | `{"password", "code"}` | `{"secret", "otpauthURI"}`; the step cookie is set |
| `POST /api/v1/session/mfa/totp/recovered` | `{"ticket"}` | as `totp`, right after a sign-in with a recovery code |
| `POST /api/v1/session/mfa/totp/confirm` | `{"code"}` | `{"recoveryCodes", "factor"}`, the codes shown once; the session cookie is set again |
| `POST /api/v1/session/mfa/recovery-codes` | `{"password", "code"}` | `{"recoveryCodes"}`, shown once |
| `POST /api/v1/session/factor` | `{"code", "for", "host"}` | `{"ticket", "validUntil"}` ([a second factor again](#a-second-factor-again)); no activity for the idle limit |

Session:

```json
{
  "principal": {"name": "user:alice", "kind": "User", "user": "alice", "displayName": "Alice",
                "method": "oidc", "provider": "corp", "groups": ["platform"], "mfa": true,
                "authTime": "2026-12-12T09:00:00Z"},
  "session": {"name": "s-01jf3k6x2m9q8r7t5v4w3y2z1a", "user": "alice", "method": "oidc", "provider": "corp",
              "createdAt": "2026-12-12T09:00:00Z", "lastActivityAt": "2026-12-12T10:00:00Z",
              "idleExpiresAt": "2026-12-12T10:15:00Z", "expiresAt": "2026-12-12T17:00:00Z",
              "address": "198.51.100.7", "current": true},
  "permissions": {"team-a": ["inventory.read", "hosts.operate", "hosts.update", "accounts.sync",
                             "hosts.install"]},
  "roles": [{"role": "operator", "namespaces": ["team-a"], "bindings": ["team-a-operators"]}]
}
```

- `session` is `null` for a bearer token and in auth mode `none`.
- `permissions` maps namespaces to permissions; `*` holds those of all
  namespaces.
- `roles` lists the roles and their namespaces (`["*"]` for all), with
  the bindings that give them (none for shared tokens and auth mode
  `none`).

The password, TOTP and recovery code routes are for local users signed
in to meshi; anyone else gets `403`. They need the current password,
and a TOTP code or a recovery code when the user has TOTP: `401
invalid_credentials` when either is wrong, `422 password_policy` for a new password that breaks
a rule. A changed password or a new TOTP ends every session of the
user; the caller gets a new session in place of the request's. `409
conflict` at `totp/confirm` when the set-up expired or was used
already; start it again. One set-up takes 10 codes: the next is `409
conflict` with the `reason` `too_many_codes`, whether it is right or not.

`totp/recovered` takes the `newAppTicket` of the sign-in in place of the
password and a code. The ticket works for ten minutes, in the session of
that sign-in only, and until the user's credentials change; after that it
is `409 conflict`, and `totp` is the way. `totp/confirm` ends both.

### A second factor again

Some changes need a second factor that is at most `sessions.codeValidFor`
old ([why, and who is asked](authentication.md#asking-again-for-the-second-factor)):
`POST` and `PUT` of a role binding, `POST /api/v1/users`, a `PATCH` of a
user that sets `disabled` to `false` for a disabled one, `reactivate`,
`password-reset`, `mfa-reset`, and `DELETE` of a user of an identity provider
who is disabled or inactive. The proof is a ticket in the header
`X-Meshi-Factor`:

```json
{"ticket": "<an opaque string>", "validUntil": "2026-12-12T10:15:00Z"}
```

It comes from a sign-in with a code of the app, from the set-up of a new
app, or from `POST /api/v1/session/factor`. It counts in the session it was
given to, until `validUntil`, a change of the user's password or app, or the
end of the session. Keep it as secret as the cookie, and apart from it.

Without a ticket that counts such a change is `403 second_factor_required`,
and nothing was changed. `reason` says how the person gets one:

| `reason` | How |
|---|---|
| `code` | `POST /api/v1/session/factor` with a `code` of the app |
| `sign_in` | a new sign-in at their identity provider, and then `POST /api/v1/session/factor` without a `code`, in the first 60 seconds after it |

Everything else that would refuse the change is checked before: a request
that gets this answer goes through with a ticket, unless something changed
meanwhile. Who has no second factor that meshi can check is not asked, and
the change goes through without. Two are refused, with `403
second_factor_unavailable`:

- who showed a second factor at a provider that is not in `auth.yaml` any more:
  the `reason` is `provider_gone`, and they sign in in another way;
- while meshi gives [terminals](#a-terminal-on-a-host) (`terminal.enabled`),
  everybody whom it cannot ask, with the `reason` below. `unaskedRefused` of
  [`GET /api/v1/auth/settings`](#ways-to-sign-in) is `true` then.

`POST /api/v1/session/factor` takes, all of them optional:

- `code`: the 6 digits of the app. A recovery code does not count here.
- `for`: a word for the audit log, at most 40 lower-case letters, digits and
  `-`, which begins with a letter. The UI sends `role-binding`, `new-user`,
  `enable-user`, `reactivate-user`, `delete-user`, `password-reset` or
  `factor-reset`. For a terminal, send `terminal`.
- `host`: a host as `namespace/name`, for the audit log too.

`for` and `host` change nothing else, a ticket is good for each of the
changes above and for a terminal. The answers beside `200`:

- `401 invalid_credentials`: a wrong code, or a locked user; the answer
  never says which. It counts toward the lockout.
- `409 code_used`: this code was used already, also at the sign-in. It does
  not count toward the lockout; wait for the next one.
- `409 conflict`: the password or the app changed at the same moment.
- `403 second_factor_unavailable`, with a `reason`:

  | `reason` | Why there is no ticket |
  |---|---|
  | `shared_token`, `not_signed_in` | a shared token, or auth mode `none`: no person signed in |
  | `no_app` | a local user without an authenticator app |
  | `provider` | GitHub and Google do not tell of a second factor |
  | `no_max_auth_age` | the provider has no `maxAuthAge` in `auth.yaml` |
  | `long_max_auth_age` | while meshi gives terminals: the provider's `maxAuthAge` is longer than `sessions.codeValidFor`, so it could answer without asking anybody |
  | `not_shown` | the provider showed no second factor at this sign-in |
  | `provider_gone` | the person showed a second factor at a provider that is not in `auth.yaml` any more: sign in in another way |
  | `sign_in` | the sign-in is more than 60 seconds ago: sign in again |
  | `too_many_codes` | this session had as many wrong codes as lock an account (`lockout.attempts`), and gets no ticket for a code any more: sign in again |

- `422 invalid` for a code that is not 6 digits, and a `for` or `host` in
  another form.
- `429 too_many_failures`: more than one attempt a second for this user, or
  the throttle of the address.

A bearer token needs none of this: no shared token may make these changes. A
script that makes them with the cookie of a local user's session sends the
`ticket` of its sign-in along.

## Access

Users, role bindings, sessions, roles and identity providers. Changes
need `X-Meshi-CSRF: 1` without a bearer token. `access.read` and
`access.manage` are held only by `user-admin`, in all namespaces; the
shared tokens hold neither. [Rules for changing
access](authentication.md#rules-for-changing-access) says what is
refused and why.

### Sessions

| Method and path | Permission | Answer |
|---|---|---|
| `GET /api/v1/sessions?user=` | any principal | `{"items": [SessionInfo]}` |
| `DELETE /api/v1/sessions/{name}` | own session, or `access.manage` | `204` |

Without `user`, every session for a caller with `access.read`, the
caller's own sessions for anyone else. With `user`, that user's
sessions (`access.read` for another user's). A token session's own
sessions are the current one only; a bearer token without a session
has none. Each item is as `session` in Session above.

### Users

| Method and path | Permission | Body | Answer |
|---|---|---|---|
| `GET /api/v1/users` | `access.read` | | `{"items": [User]}`, with `onlyManager` |
| `POST /api/v1/users` | `access.manage` | `{"name", "displayName", "email"}` | `201` `{"user", "temporaryPassword", "expiresAt"}` |
| `GET /api/v1/users/{name}` | `access.read` | | User |
| `PATCH /api/v1/users/{name}` | `access.manage` | `{"displayName", "email", "disabled", "reason"}` | User |
| `DELETE /api/v1/users/{name}?reason=` | `access.manage` | | `204` |
| `POST /api/v1/users/{name}/password-reset` | `access.manage` | `{"reason", "resetMFA"}` | `{"temporaryPassword", "expiresAt"}` |
| `POST /api/v1/users/{name}/mfa-reset` | `access.manage` | `{"reason"}` | `{"temporaryPassword", "expiresAt"}` |
| `POST /api/v1/users/{name}/unlock` | `access.manage` | `{"reason"}` | `204` |
| `POST /api/v1/users/{name}/reactivate` | `access.manage` | `{"reason"}` | `204` |
| `POST /api/v1/users/{name}/sign-out` | `access.manage` | `{"reason"}` | `204`; every session of the user ends (`revoked`) |

User:

```json
{
  "name": "alice", "type": "Local", "displayName": "Alice", "email": "alice@example.com",
  "state": "Active", "provider": "", "username": "", "disabled": false,
  "mfa": true, "recoveryCodesLeft": 9, "lastSignIn": "2026-12-12T09:00:00Z",
  "lockedUntil": null, "passwordMustChange": false,
  "roles": [{"role": "admin", "namespaces": ["*"], "bindings": ["platform-admins"]}],
  "createdBy": "user:root-admin", "resourceVersion": "48213"
}
```

- `type` is `Local` or `External` (a user of an identity provider, with
  `provider`, `username` and `subject`).
- `state` is `Active`, `Locked`, `Disabled`, `Inactive`,
  `PendingPasswordChange` or `NoCredentials`
  ([User states](reference.md#user-states)).
- `roles` is what the bindings that name the user give; `Group`
  bindings count only at sign-in.
- `createdBy` is the principal that made the user, `meshi` for the
  first administrator and for one made at sign-in, `""` for one made
  with kubectl.

`"onlyManager": true` beside the items tells a person with `access.manage`
that nobody else can manage access, as far as meshi can tell. It counts as for
[the last person who can manage access](authentication.md#user-states), and
leaves the field out where a binding gives `access.manage` to a group of a
provider that is on, or to an email or a subject that nobody has signed in
with yet: somebody whom meshi does not know may be behind it. Nobody else
gets the field.

The rules:

- `name` is a DNS-1123 label of at most 63 characters. The temporary
  password is shown once; the user chooses a new one at the first
  sign-in.
- `reason` is 3 to 500 characters and goes to the audit log. A `PATCH`
  that sets `disabled` needs it (`422` without one). A disabled user's
  sessions end.
- Resets are not for oneself (`403`). `resetMFA` removes the user's
  TOTP and recovery codes too, and `mfa-reset` is the same as a
  `password-reset` with it: whoever loses the second factor gets a new
  password with it, so that the old one alone sets up no app. Every
  session of the user ends.
- Making, enabling and reactivating a user, both resets, and deleting a
  user of an identity provider who is disabled or inactive need [a second
  factor](#a-second-factor-again) that is not old (`403
  second_factor_required`).
- `403 escalation` when the user holds a permission the caller lacks,
  and when creating a user whom role bindings already name with
  permissions the caller lacks.

### Role bindings

| Method and path | Permission | Body | Answer |
|---|---|---|---|
| `GET /api/v1/rolebindings` | `access.read` | | `{"items": [RoleBinding]}` |
| `POST /api/v1/rolebindings` | `access.manage` | RoleBindingCreate | `201` RoleBinding |
| `GET /api/v1/rolebindings/{name}` | `access.read` | | RoleBinding with `yaml` |
| `PUT /api/v1/rolebindings/{name}` | `access.manage` | RoleBindingUpdate | RoleBinding |
| `DELETE /api/v1/rolebindings/{name}` | `access.manage` | | `204` |
| `GET /api/v1/roles` | any principal | | `{"items": [{"name", "permissions", "allNamespacesOnly"}]}` |

RoleBindingCreate:

```json
{"name": "team-a-operators", "role": "operator", "namespaces": ["team-a"],
 "subjects": [{"kind": "Group", "provider": "corp", "name": "team-a"},
              {"kind": "User", "name": "olivia"}],
 "description": "Team A runs its hosts", "expiresAt": null}
```

RoleBindingUpdate is the same without `name` and with the
`resourceVersion` that was read. RoleBinding adds `source` (`api`,
`configuration` for one of `auth.yaml`, `kubernetes` for one written
with kubectl), `expired`, `warnings` (an unknown provider, an unknown
user), `resourceVersion`, and from `GET` of one binding `yaml`, the
binding as a `MeshiRoleBinding` manifest. Subjects are as in
[MeshiRoleBinding](reference.md#subject).

- The caller must hold every permission of the role in every namespace
  of the binding, before and after a change (`403 escalation`), and the
  binding must not name the caller (`403 self_grant`).
- `user-admin` needs the namespaces `["*"]` (`422`).
- A `User` subject must name a user that exists (`422 unknown_user`).
- `409 conflict` for a name a binding of `auth.yaml` uses, for a change
  or deletion of such a binding (it changes in that file only), and for
  a stale `resourceVersion`.
- `409 last_user_admin` for a change or deletion that leaves no enabled
  user with `access.manage`.
- `POST` and `PUT` need [a second factor](#a-second-factor-again) that is
  not old (`403 second_factor_required`); `DELETE` does not.

### Ways to sign in

`GET /api/v1/auth/settings` needs `access.read`. It says what stands
against a stolen password or an open session, for each way to sign in
that is on:

```json
{"codeValidForMinutes": 15, "unaskedRefused": false,
 "ways": [
   {"kind": "local", "secondFactor": "required", "askedAgain": "code"},
   {"kind": "provider", "provider": "corp", "displayName": "Corp SSO",
    "secondFactor": "optional", "maxAuthAge": "12h", "answersUnasked": true,
    "askedAgain": "sign_in", "notAsked": "not_shown"},
   {"kind": "provider", "provider": "github", "displayName": "GitHub",
    "secondFactor": "unseen", "notAsked": "provider"},
   {"kind": "token", "secondFactor": "none", "notAsked": "shared_token"}],
 "terminal": {"enabled": false, "maxDuration": "1h", "idleTimeout": "15m"}}
```

- `codeValidForMinutes` is `sessions.codeValidFor`.
- `secondFactor` is `required` (nobody signs in without one), `optional`
  (who has one uses it, or the provider tells of it, and nobody has to),
  `unseen` (the provider does not tell meshi) or `none`.
- `turnedOff` says where the second factor of local users is off: `flag` for
  `--sign-in=password`, `file` for `local.mfa.required: false` in
  `auth.yaml`, which the chart writes for `api.auth.signIn: password` too.
- `maxAuthAge` is the provider's, and `answersUnasked` says that it is longer
  than `codeValidFor`. While `terminal.enabled` is true nobody there can prove a
  second factor again: `askedAgain` is absent and `notAsked` is
  `long_max_auth_age`.
- `askedAgain` is how people prove [a second factor
  again](#a-second-factor-again): `code` or `sign_in`. Without it nobody who
  signs in this way can.
- `notAsked` is the `reason` why people are not asked: all of them without
  `askedAgain`, else those of whom it is true. `unaskedRefused` says whether
  the changes that need the proof are refused to them; `false` says that
  they go through, so that an open session of theirs is enough. It is `true`
  while `terminal.enabled` is.
- `terminal` has the three settings of [the
  terminals](authentication.md#terminals-on-hosts), whether they are on or not.

Of several meshis on one PostgreSQL server each has its own flags and its
own `auth.yaml`, so these are the settings of the one that answers.

Where sign-in sessions are off, as with shared tokens alone, it is `404`:
nobody there could read it.

### Identity providers

| Method and path | Permission | Answer |
|---|---|---|
| `GET /api/v1/identity-providers` | `access.read` | `{"items": [ProviderStatus]}` |
| `GET /api/v1/identity-providers/{id}/test` | `access.manage` | the caller's last test sign-in; `404` when there is none |

ProviderStatus:

```json
{"id": "corp", "displayName": "Corp SSO", "type": "oidc", "ready": true, "reason": "",
 "callbackURL": "https://meshi.example.com/auth/callback/corp",
 "restrictions": ["domains: example.com"],
 "clientSecretExpires": "2027-06-30T00:00:00Z", "clientSecretWarning": "",
 "lastSignIn": "2026-12-12T09:00:00Z"}
```

- `type` is the preset: `google`, `github`, `entra`, `gitlab`, `okta`,
  `keycloak` or `oidc`.
- `ready` is true when discovery worked and the client secret is there;
  `reason` says why not.
- `callbackURL` is the redirect URI to register at the provider.
- `clientSecretWarning` is set within 30 days of `clientSecretExpires`:
  `expires in 12 days (2027-06-30)`, `expires tomorrow (...)`, `expires
  today`, `expired on 2027-06-30`.

The test result is a
[ProviderTestResult](reference.md#providertestresult): what the
provider sent (subject, names, email, groups, MFA), each check meshi
made, the bindings that would match and the permissions they would
give. It holds no token or secret.

## Other endpoints (no `/api/v1`, no authentication)

- `GET /healthz`: `200` with the text `ok`, as long as meshi runs.
- `GET /readyz`: `200` with the text `ok` when this replica can serve
  people, else `503` with the text `not ready`. It is for load balancers
  and monitors, and says nothing more, whatever the query is. The answer
  is up to one second old, and comes within 3 seconds
  ([what it asks](reference.md#health-checks)). Paths below `/healthz` and
  `/readyz` are `404`.
- `/auth/login/{provider}` and `/auth/callback/{provider}`
  ([Sign-in](#sign-in)).
- Anything else not under `/api/` serves the UI: a file of the build if
  there is one, else `index.html` (the SPA's routes). `/api/...`
  paths that match nothing are `404` JSON.

Security headers on every answer: `X-Content-Type-Options: nosniff`,
`X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`,
`Content-Security-Policy: default-src 'self'; img-src 'self' data:;
style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors
'none'; base-uri 'self'; form-action 'self'`; `Cache-Control:
no-store` on `/api`, `/auth`, `/healthz` and `/readyz`, long caching on
the UI's hashed assets (`/assets/`), `no-cache` on `index.html`. When
`publicURL` is `https`, answers for its host also carry
`Strict-Transport-Security: max-age=31536000`; the Service's names,
plain HTTP inside the cluster, do not.

The server reads a request's headers within 10 seconds and the whole
request within 30, takes headers of at most 64 KiB, and closes idle
connections after 2 minutes. The event stream has no read limit; each
write to it has its own 30-second limit.
