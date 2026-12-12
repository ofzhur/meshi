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

The API is a view of the custom resources (`MeshiAccount`,
`MeshiHost`): anything it shows is in them, anything it changes is a
change to them. kubectl and GitOps work alongside.

## Authentication and roles

`Authorization: Bearer <token>` on every request under `/api/v1`
except `openapi.yaml`. Two roles:

| Role | Token file | May |
|---|---|---|
| `admin` | `<tokens-dir>/admin` | everything |
| `viewer` | `<tokens-dir>/viewer` | GET only |

Tokens are compared in constant time; an empty or missing file
disables that role. With `--auth-mode none` every request is admin (for
use behind an authenticating proxy only; `GET /api/v1/info` says so).

- no or unknown token: `401` with `WWW-Authenticate: Bearer`
- viewer asks for a change: `403`

## Errors

Every error is

```json
{"error": {"code": "not_found", "message": "meshihost default/robot-main-2345678 not found"}}
```

| HTTP | code |
|---|---|
| 400 | `bad_request` (malformed JSON, unknown field, bad query) |
| 401 | `unauthorized` |
| 403 | `forbidden` |
| 404 | `not_found` |
| 409 | `conflict` (already exists, an operation is running, host claimed) |
| 422 | `invalid` (validation: the message names the field) |
| 500 | `internal` |

Request bodies are at most 1 MiB; unknown JSON fields are `400`.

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
    "source": "catalog",
    "arch": "amd64",
    "cpu": {"model": "AMD Ryzen 5 3600", "cores": 6, "threads": 0, "type": ""},
    "memoryBytes": 68719476736,
    "disks": [{"name": "", "sizeBytes": 512000000000, "type": "nvme", "model": "", "serial": ""},
              {"name": "", "sizeBytes": 512000000000, "type": "nvme", "model": "", "serial": ""}],
    "nics": [],
    "description": ["AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"],
    "collectedAt": "2026-12-12T10:00:00Z"
  },
  "price": {"amount": 39.0, "currency": "EUR", "period": "month"},
  "consumer": null,
  "firstSeen": "2026-12-01T09:00:00Z",
  "lastSeen": "2026-12-12T10:00:00Z",
  "detailsUpdated": "2026-12-12T10:00:00Z",
  "lastOperation": {
    "id": "6f1c0f3e9b2a4d1e",
    "action": "reboot",
    "state": "Succeeded",
    "message": "",
    "requestedBy": "admin",
    "requestedAt": "2026-12-12T10:01:00Z",
    "startedAt": "2026-12-12T10:01:01Z",
    "finishedAt": "2026-12-12T10:01:04Z"
  },
  "conditions": [
    {"type": "Listed", "status": "True", "reason": "Listed", "message": "", "lastTransitionTime": "2026-12-01T09:00:00Z"}
  ],
  "createdAt": "2026-12-01T09:00:00Z"
}
```

- `hardware`, `price`, `consumer`, `lastOperation`, the times other than
  `createdAt` are `null` when unknown; strings are `""`, lists `[]`,
  maps `{}` (never `null`).
- `price.amount` is a number (the CRD keeps a decimal string).
- `consumer` is `{"apiVersion", "kind", "namespace", "name"}`.
- `phase`: `Pending`, `Available`, `Maintenance`, `Claimed`, `Missing`.
- `power`: `on`, `off`, `unknown`.
- `hardware.source`: `catalog`, `api`, `ssh`.
- `hardware.memoryBytes` is 1024-based as RAM is sold (64 GB = 64 × 2^30);
  disk sizes from the provider are 1000-based as drives are sold
  (512 GB = 512 × 10^9), one entry per drive; an inspection reports
  the sizes the kernel sees. `cpu.threads` is `0` when the source does
  not state it (a catalog rarely does).

**HostDetail** (`GET` of one host) is a Host plus

```json
{
  "details": [
    {"name": "Contract", "fields": [{"key": "paid_until", "label": "Paid until", "value": "2027-01-01"}]}
  ],
  "inspection": {"hostKey": "SHA256:...", "lastInspected": "2026-12-12T10:00:00Z", "lastError": ""},
  "accountCapabilities": ["inventory", "describe", "power", "rescue", "rename", "rdns", "hardware"],
  "inspectionConfigured": true
}
```

`inspection` is `null` before the first inspection.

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
  "inspection": {"sshKeySecret": "robot-main-ssh", "user": "root", "port": 22, "auto": false},
  "ready": true,
  "synced": true,
  "message": "",
  "lastSyncTime": "2026-12-12T10:00:00Z",
  "lastSyncAttempt": "2026-12-12T10:00:00Z",
  "lastSyncError": "",
  "hosts": 12,
  "capabilities": ["inventory", "describe", "power", "rescue", "rename", "rdns", "hardware"],
  "conditions": [],
  "createdAt": "2026-12-01T09:00:00Z"
}
```

- `syncInterval` is the effective interval (the account's or the
  manager's default), in Go's duration form.
- `inspection` is `null` when not configured.
- `message` is the message of the first condition that is not True,
  else `""`.
- Credentials are never returned.

## Endpoints

### `GET /api/v1/info`

```json
{"version": "v0.1.0", "role": "admin", "authMode": "token",
 "defaultNamespace": "default", "namespaces": ["default"], "readOnly": false}
```

`namespaces` are those with accounts or hosts, sorted, plus the default
one. `readOnly` is true for viewers. The UI calls it to check a token.

### `GET /api/v1/provider-types`

The supported provider types and the settings each takes, from ump's
registry, for the add-account form. Hidden settings (`url`) are left out.

```json
[{"name": "hetzner-robot", "description": "Hetzner dedicated servers (Robot web service)", "kind": "bare-metal",
  "fields": [{"key": "login", "label": "Web service login", "help": "...", "secret": false, "required": true, "default": "", "choices": []},
             {"key": "password", "label": "Web service password", "help": "", "secret": true, "required": true, "default": "", "choices": []}]},
 {"name": "hetzner-cloud", "...": "..."}]
```

### `GET /api/v1/summary?namespace=`

```json
{
  "hosts": {"total": 20, "byPhase": {"Available": 15, "Pending": 1, "Maintenance": 2, "Claimed": 0, "Missing": 2},
            "byProvider": {"hetzner-robot": 12, "hetzner-cloud": 8},
            "byLocation": {"fsn1-dc14": 5}, "byPower": {"on": 18, "off": 2, "unknown": 0}},
  "capacity": {"cores": 248, "threads": 456, "memoryBytes": 1236950581248, "diskBytes": 30786325577728},
  "monthlyCost": [{"currency": "EUR", "amount": 812.4}],
  "accounts": {"total": 3, "ready": 2, "failing": 1}
}
```

`capacity` counts hosts that are not `Missing`. `monthlyCost` sums
prices per currency; hourly prices count as 730 hours. Every phase and
power key is present (zero when none).

### Accounts

| Method and path | Body | Answer |
|---|---|---|
| `GET /api/v1/accounts?namespace=` | | `{"items": [Account]}` sorted by namespace, name |
| `POST /api/v1/accounts` | AccountCreate | `201` Account |
| `GET /api/v1/accounts/{namespace}/{name}` | | Account |
| `PATCH /api/v1/accounts/{namespace}/{name}` | AccountPatch | Account |
| `DELETE /api/v1/accounts/{namespace}/{name}` | | `204`; its hosts go with it |
| `POST /api/v1/accounts/{namespace}/{name}/sync` | | `202` Account; sets the sync-requested annotation |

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
  "inspection": {"sshPrivateKey": "-----BEGIN OPENSSH PRIVATE KEY-----...", "existingSecret": "", "user": "root", "port": 22, "auto": false}
}
```

- `namespace` defaults to `defaultNamespace`; `name` must be a DNS-1123
  subdomain of at most 40 characters (host names append the server ID).
  When meshi watches some namespaces only (`--watch-namespaces`), a
  namespace it does not watch is `422`, and reads of such a namespace
  find nothing.
- Exactly one of `credentials` and `existingSecret`. `credentials` keys
  must be fields of the type (`422` names an unknown or a missing
  required one); the API creates the Secret `<name>-credentials`
  (labeled `meshi.zhurko.de/managed-by: meshi`, owned by the account),
  then the account.
- `inspection` is optional; with `sshPrivateKey` the API checks it
  parses (`422` if not) and creates `<name>-ssh` (type
  `kubernetes.io/ssh-auth`); or it names an `existingSecret`.
- `syncInterval` is a Go duration of at least `1m`.
- `hostLabels` keys under `meshi.zhurko.de/` are `422`.

AccountPatch: any of `description`, `paused`, `syncInterval` (`""`
clears it), `hostLabels` (replaces the map), `credentials` (rotates: the
managed Secret's data is replaced; for an account on an existing Secret
`409`), `inspection` (as in create, or `null` to remove it; a managed
SSH Secret is deleted with it).

### Hosts

| Method and path | Body | Answer |
|---|---|---|
| `GET /api/v1/hosts?namespace=&account=&phase=&provider=&location=&power=&q=&selector=` | | `{"items": [Host], "total": n}` |
| `GET /api/v1/hosts/{namespace}/{name}` | | HostDetail |
| `PATCH /api/v1/hosts/{namespace}/{name}` | HostPatch | HostDetail |
| `DELETE /api/v1/hosts/{namespace}/{name}` | | `204`; `409` when claimed |
| `POST /api/v1/hosts/{namespace}/{name}/actions` | Action | `202` `{"operation": Operation}` |

Filters are exact matches and combine (AND); `phase`, `provider`,
`location` and `power` take comma-separated lists. `q` matches,
case-insensitively, a substring of the name, server name, server ID,
IPv4, IPv6, product, location, CPU model or description. `selector` is
a Kubernetes label selector (`role=worker,env!=dev`); a bad one is
`400`. Items are sorted by namespace, name; `total` is their number.

HostPatch (all optional):

```json
{"maintenance": true, "description": "disk 2 replaced", "labels": {"role": "worker", "old": null}}
```

`labels` merges: a value sets, `null` removes. Keys under
`meshi.zhurko.de/` and invalid keys or values are `422`.

Deleting a host removes it from the inventory only; if its account
still lists the server, the next sync brings it back (`Pending`).

Action:

```json
{"action": "reboot", "force": false}
```

`action` is one of `refresh`, `inspect`, `power-on`, `power-off`,
`power-off-hard`, `reboot`, `reset`. The API writes an
`OperationRequest` (a new random ID, `requestedBy` the role) into the
host's `meshi.zhurko.de/operation` annotation and answers `202` with
the operation as `Pending`:

- `409` when the host has an operation request that is not done yet
  (the annotation is there),
- `409` for a power action on a claimed host without `force`,
- `422` for `inspect` when the account has no inspection, or an action
  whose capability the account's provider lacks (`power` for the power
  actions, `describe` for `refresh`),
- `409` when the account is paused.

Operation:

```json
{"id": "6f1c0f3e9b2a4d1e", "action": "reboot", "state": "Pending", "message": "",
 "requestedBy": "admin", "requestedAt": "2026-12-12T10:01:00Z", "startedAt": null, "finishedAt": null}
```

Its progress shows in the host's `lastOperation`.

### `GET /api/v1/events`

Server-sent events (`text/event-stream`) of changes to hosts and
accounts, for live views; same authentication (the UI reads it with
`fetch`, not `EventSource`, to send the header). Events:

```
event: host
data: {"type": "MODIFIED", "object": Host}

event: account
data: {"type": "DELETED", "object": Account}
```

`type` is `ADDED`, `MODIFIED` or `DELETED`. A comment line
(`: keepalive`) every 25 seconds. The first event after connecting is
`event: ready` with `data: {}`; clients refetch their lists then, so
nothing between their last fetch and the stream is lost.

## Other endpoints (no `/api/v1`, no authentication)

- `GET /healthz`, `GET /readyz` on the API port too (`ok`).
- Anything else not under `/api/` serves the UI: a file of the build if
  there is one, else `index.html` (the SPA's routes). `/api/...`
  paths that match nothing are `404` JSON.

Security headers on every answer: `X-Content-Type-Options: nosniff`,
`X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`,
`Content-Security-Policy: default-src 'self'; img-src 'self' data:;
style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors
'none'; base-uri 'self'; form-action 'self'`; `Cache-Control:
no-store` on the API, long caching on the UI's hashed assets
(`/assets/`), `no-cache` on `index.html`.
