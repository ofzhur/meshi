<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Troubleshooting

Symptoms, their causes and what to do about them. The examples use the
account `robot-main` (Hetzner Robot) and `cloud-main` (Hetzner Cloud)
in the namespace `default`, and meshi installed as the Helm release
`meshi` in `meshi-system`. Messages are examples: the exact wording
can differ between versions.

## Where to look

Without Kubernetes, look in the UI and in meshi's log, which goes to
standard error; [a meshi with a database](#a-meshi-with-a-database) has
what is particular to it.

meshi writes what it knows into the objects themselves. Start there,
then go to the log.

**The objects.** The table columns show the state; `describe` shows
the conditions with their reasons and messages, and the object's events
at the end:

```console
$ kubectl -n default get macct
$ kubectl -n default get mhost
$ kubectl -n default describe macct robot-main
$ kubectl -n default describe mhost robot-main-2345678
```

The fields that answer most questions:

| Object | Field | Says |
|---|---|---|
| MeshiAccount | `status.conditions` `Ready`, `Synced` | whether the credentials work (`Ready` is also `False` when the ISP refused them), whether the last listing went through, and why not |
| MeshiAccount | `status.lastSyncError`, `lastSyncTime`, `lastSyncAttempt` | the last listing's error, the last success, the last try |
| MeshiHost | `status.phase` | `Pending`, `Available`, `Maintenance`, `Held`, `Claimed`, `Missing`, `Archived` |
| MeshiHost | `spec.hold` | who left the server alone, since when and why |
| MeshiHost | `status.history` | the host's last 100 events: phase changes, missing and listed again, operations, archived and restored |
| MeshiHost | `status.lastOperation` | the last operation: action, state, message, who, when |
| MeshiHost | `status.inspection` | the recorded host key, the one that the server's own login saw, the last inspection, its error |
| MeshiHost | `spec.login` | the [login of the server's own](hosts.md#a-server-with-a-login-of-its-own), where it has one: user, port, kind and host key |
| MeshiHost | `status.conditions` `Listed`, `Described`, `Inspected` | whether the last listing had the server, whether its details and its inspection went through |
| MeshiHost | `status.conditions` `Acquired` and `status.acquisition` | why the host is or is not `Available` on an account with acquisition on, and what its last acquisition checked |
| MeshiHost | `status.disks` | what is on the server's disks, in a sentence, when meshi looked, and why the last look failed (`reason`) |
| MeshiHost | `status.waiting` | whether the server [waits in the ISP's rescue system](hosts.md#a-server-that-waits-in-the-rescue-system), or how it left that |
| MeshiHost | `status.conditions` `InRescue` | the same on an account that [wants its servers there](accounts.md#servers-that-wait-in-the-rescue-system), where a host is not `Available` without it |
| MeshiOSProfile | `status.conditions` `Valid` | whether ump takes the profile, and why not |

```console
$ kubectl -n default get macct robot-main \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
$ kubectl -n default get mhost robot-main-2345678 -o jsonpath='{.status.lastOperation}{"\n"}'
```

**Events** of an object, and of a namespace:

```console
$ kubectl -n default get events --field-selector involvedObject.name=robot-main
$ kubectl -n default get events --sort-by=.lastTimestamp
```

meshi records events on accounts when a sync fails, finds new servers
or no longer finds some, and on hosts when a server is no longer listed
and when an operation starts, waits, succeeds or fails; the [resource
reference](reference.md#events) lists their reasons. Kubernetes keeps
events for about an hour by default.

**meshi's log:**

```console
$ kubectl logs deploy/meshi -n meshi-system
$ kubectl logs deploy/meshi -n meshi-system --previous    # the container before its last restart
```

The chart runs meshi with leader election: the sync worker and the
host operations run in the leader only, the API in every replica. With
more than one replica, read the leader's log; `kubectl -n meshi-system
get lease` shows the holder. Sign-ins and API requests are served by
every replica: read all of them, or the audit log.

The **audit log** is in the same output, one JSON line per event from
the logger `audit`: sign-ins and their failures, changes to users,
bindings and sessions, and every change to accounts, hosts and OS
profiles, with who made it and the `requestID` that error pages show
([security](security.md#the-audit-log)):

```console
$ kubectl logs deploy/meshi -n meshi-system | grep '"logger":"audit"'
```

Raise `--zap-log-level` for more detail, but not to 8 or above outside
a test: client-go then logs the bodies of its requests to the
Kubernetes API, Secrets included ([flags](reference.md#flags)).

**Metrics** (Prometheus format, on `--metrics-bind-address`, `:8082`):

```console
$ kubectl -n meshi-system port-forward deploy/meshi 8082:8082
$ curl -s http://localhost:8082/metrics | grep -E 'controller_runtime_reconcile_errors_total|workqueue_depth'
```

meshi's own metrics (`meshi_*`: sign-ins and failures, sessions,
throttles, the token files, `auth.yaml`, the identity providers, the
keyring, event streams) are listed in the
[reference](reference.md#metrics); `meshi_auth_provider_ready` and
`meshi_auth_config_valid` at `0` are worth an alert. The
controllers are named `meshiaccount` (the sync worker) and
`meshihost` (the host controller). Reconcile errors mean that meshi
could not read or write its objects in the Kubernetes API; failed syncs
and failed operations do not count as reconcile errors, they are in the
objects' status. A deep `meshihost` work queue means operations waiting
their turn.

**The API** gives each account's state in one field, `message`, the
message of its first condition that is not `True`:

```console
$ curl -sS -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/accounts \
    | jq -r '.items[] | "\(.namespace)/\(.name) ready=\(.ready) synced=\(.synced) \(.message)"'
```

## Accounts

### Ready is False

meshi could not read the account's credentials or build its provider
client, or the ISP refused the credentials. Nothing is listed, the
account's hosts are left as they are, and meshi tries again with a
growing delay. The condition's reason and message say what is wrong:

| Reason | Message, for example | Cause | Fix |
|---|---|---|---|
| `SecretNotFound` | `account default/robot-main: the credentials secret default/robot-main-credentials does not exist` | `credentialsRef` names a Secret that is not there, or is in another namespace. | Create the Secret in the account's namespace ([ISP accounts](accounts.md#the-credentials-secret)), or correct `credentialsRef.name`. |
| `InvalidSecret` | `account default/robot-main: the credentials secret default/robot-main-credentials: hetzner-robot needs the keys login and password: missing password` | A required key is missing, empty or only whitespace. | Add the key. Check its spelling (`token`, not `api_token`), and for Robot that the login is quoted in YAML: an unquoted `#ws+...` is a comment, and the login is empty. |
| `InvalidSecret` | `... the credentials secret default/robot-main-credentials: url must be an http or https URL (e.g. https://proxy.example:8443)`, or `url has no host`, `url is no valid URL` | The Secret's `url` is not an absolute `http` or `https` URL with a host (the message leaves the value out). | Correct `url` ([the url key](accounts.md#the-url-key)), or remove it to use Hetzner's API. |
| `AuthenticationFailed` | `the provider refused the credentials of secret robot-main-credentials: hetzner-robot: authentication failed ...` | The ISP answered the last listing with HTTP 401; `Synced` is `False` with the same reason. | See [bad credentials](#bad-credentials-http-401). |
| `SecretUnreadable` | `account default/robot-main: reading the credentials secret default/robot-main-credentials: secrets "robot-main-credentials" is forbidden: ...` | meshi's ServiceAccount may not read Secrets in this namespace. | Grant meshi's rights in the namespace, or move the account into a namespace meshi serves ([security](security.md#restricting-meshi-to-namespaces)). |
| `SecretNotAllowed` | `account default/robot-main: the credentials secret default/meshi-auth-keyring: it is a Secret meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it` | `credentialsRef` names one of meshi's own Secrets (its keyring, sign-in Secrets, ...). meshi does not use it. The same goes for one that meshi made for a host, with its login or the machine configuration of its install: `it is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it`. The host condition `Inspected` says the same of an `inspection.sshKeyRef` or `inspection.passwordRef` that names one, and refuses (`the inspection password secret default/robot-main-credentials holds the ISP credentials of account robot-main; meshi does not send ISP credentials over SSH`) an `inspection.passwordRef` that names a Secret an account of the namespace uses as its credentials. | Point the account at a Secret of its own ([system labels](reference.md#labels-and-annotations-of-meshis-own-secrets)); for the SSH password, a Secret that holds only that password ([SSH password Secret](reference.md#ssh-password-secret)). |
| `UnsupportedType` | `account default/robot-main: provider type "ovh" is not supported (supported: hetzner-robot, hetzner-cloud)` | The account's type is not one this meshi takes. The CRD refuses unknown types when an account is created, so this happens when the installed CRDs are newer than the running meshi (CRDs upgraded, meshi not, or a downgrade). | Run a meshi as new as its CRDs. |
| `BuildFailed` | `account default/robot-main: building the hetzner-robot provider: ...` | ump could not build a client from the Secret's settings. | Correct the value the message names. |

Once you fixed the Secret, the next attempt picks it up; to try at once,
[sync now](accounts.md#syncing-now).

### Synced is False

The credentials were read, but the last listing failed, or the account
is paused. `status.lastSyncError` holds the error; the hosts are left as
they were (nothing becomes `Missing` because of a failed listing). The
condition's reason says which case it is:

| Reason | Meaning | See |
|---|---|---|
| `Paused` | The account is paused. | [below](#the-account-is-paused) |
| `AuthenticationFailed` | The ISP refused the credentials (HTTP 401); `Ready` is `False` too. | [bad credentials](#bad-credentials-http-401) |
| `RateLimited` | The ISP refused the listing for its rate limit. | [rate limits](#rate-limits) |
| `ListFailed` | Any other failure of the listing: the network, the ISP's API. | [network](#network) |
| `ProviderNotReady` | `Ready` is `False`; no listing was tried. | [Ready is False](#ready-is-false) |
| `HostUpdateFailed` | The listing went through, but meshi could not create or update some hosts in Kubernetes. (A host deleted during the sync is not such a failure; the next sync creates it again.) | meshi's log; its RBAC ([security](security.md#kubernetes-rbac)). `meshihost ... still belongs to the account ... that was deleted`: you added an account again right after you deleted it, and Kubernetes has not removed its old hosts yet. Wait: the sync is tried again by itself. With `a cluster has it`, that host stays until its claim ends: [give it back](hosts.md#when-the-host-or-its-account-is-deleted). `the MeshiAccount CRD in the cluster ... is older than meshi and does not know status.acquisition.known`: the account has [`newServers`](accounts.md#new-servers-by-themselves), and meshi cannot keep the list of its servers. [Upgrade the CRDs](install.md#crds-and-new-fields), or turn that setting off. Until then no host of the account changes with a listing |

#### The account is paused

Reason `Paused`. Paused accounts do not sync and start no operations
but `hold` and `release`; an operation of several steps that started
goes on. Set `spec.paused` to `false`, or choose **Resume** on the
account in the UI ([pausing](accounts.md#pausing-an-account)).

#### Bad credentials (HTTP 401)

The account is `Ready=False` and `Synced=False`, both with reason
`AuthenticationFailed`. `status.lastSyncError` starts with one of
these, followed by the ISP's error code, if it sent one, and `HTTP
401`:

```
hetzner-robot: authentication failed (check the web service login and password)
hetzner-cloud: authentication failed (check the API token)
```

meshi tries again with a growing delay, up to the sync interval.

- **Robot:** the login must be the web service user (`#ws+...`), not
  your Robot login or customer number, and the password that web
  service user's. A password changed in Robot (Settings → Web service
  and app settings) must be changed in the Secret too.
- **Cloud:** the token was deleted in the Cloud Console, or is not a
  Cloud API token at all.
- **Both:** whitespace around the value. meshi ignores one trailing
  newline and nothing else; a trailing space or a second newline is
  sent as part of the password or token. To see the value's last two
  characters only:

  ```console
  $ kubectl -n default get secret robot-main-credentials -o jsonpath='{.data.password}' \
      | base64 -d | tail -c 2 | od -An -c
  ```

  A `\n` at the end is fine (meshi drops it, and a `\r` right before
  it); a space, a tab or another `\n` before it is sent as part of the
  password.

Fix the Secret ([rotating credentials](accounts.md#rotating-credentials))
and sync now.

#### Rate limits

```
hetzner-robot: rate limit exceeded (the Robot API allows 200 requests per hour) (RATE_LIMIT_EXCEEDED, HTTP 403)
hetzner-cloud: rate limit exceeded (rate_limit_exceeded, HTTP 429)
```

The ISP refused requests over its limit. meshi waits **5 minutes** and
tries again; until a listing goes through, the hosts stay as they are.
A `refresh`, power or `set-rdns` operation that hits the limit, or an
`acquire` that has to ask the provider for the hardware, does
not fail either: it goes back to `Pending` (`... hit the provider's rate limit
(...): the operation runs again in 5m0s`) and runs again 5 minutes
later. If Hetzner Cloud accepted the action and only waiting for it
hit the limit, the operation ends `Failed` (`... was accepted, but
waiting for it to finish failed ...; meshi does not send it again`):
look at the host's power before you ask again. An `acquire-rescue`
that hits the limit waits 5 minutes at the step it is at.
Where meshi had shut the server down by then, its progress is `it is off: the
ISP takes no requests now; meshi starts it as soon as it does`: meshi asks again
every 5 minutes, for up to 6 hours after the operation failed or was cancelled,
and for 30 minutes at least once it is back after a stop.
You can switch the server on at the ISP before that: meshi sees it and goes on.
Nothing needs fixing for a one-off, but a limit hit again and again
means the account asks for more than its budget:

- **Robot** allows 200 requests per hour per account, shared by every
  program that uses the account's web service (meshi, ump, scripts, a
  second meshi). A sync costs one request plus one per ready server;
  refreshes and power operations about three each. Lengthen the
  account's `syncInterval` ([the arithmetic](accounts.md#rate-limit-and-sync-interval)),
  find the other programs using the same account, and avoid bulk
  refreshes of many hosts at once. The budget recovers within the hour.
- **Hetzner Cloud** limits requests per project, shared by every token
  of the project (Terraform, the hcloud CLI, the cloud controller
  manager). meshi's share is small; look for the other users.

Sync now spends requests too: pressing it repeatedly on a Robot account
makes things worse.

#### Network

```
hetzner-robot: Get "https://robot-ws.your-server.de/server": dial tcp: lookup robot-ws.your-server.de: no such host
hetzner-cloud: Get "https://api.hetzner.cloud/v1/servers?page=1&per_page=50": dial tcp 203.0.113.80:443: i/o timeout
hetzner-cloud: Get "https://api.hetzner.cloud/v1/servers?page=1&per_page=50": context deadline exceeded (Client.Timeout exceeded while awaiting headers)
```

meshi's pod cannot reach the ISP's API: DNS does not resolve, an
egress NetworkPolicy or a firewall blocks HTTPS, or the cluster reaches
the internet only through a proxy. Check from inside the cluster:

```console
$ kubectl -n meshi-system run nettest --rm -it --restart=Never --image=curlimages/curl -- \
    curl -sS -o /dev/null -w '%{http_code}\n' https://api.hetzner.cloud/v1/servers
401
```

`401` means the network is fine (the request had no token). Run the
test with the labels of meshi's pods if your NetworkPolicies select by
them. If the account has a `url` key, the error names that URL: check
that it is right and reachable.

If the cluster reaches the internet only through an HTTP proxy, give
meshi's container the `HTTPS_PROXY` variable, and `NO_PROXY` with the
addresses it must reach directly: the Kubernetes API (its Service
address and `.svc`, `.cluster.local`), which meshi's Kubernetes client
would otherwise send through the proxy too. SSH inspections do not use
the proxy. Or point the accounts' `url` at a gateway of your own
([ISP accounts](accounts.md#the-url-key)).

### Sync now does nothing

Compare the annotation with what the last sync answered:

```console
$ kubectl -n default get macct robot-main \
    -o jsonpath='{.metadata.annotations.meshi\.zhurko\.de/sync-requested}{"\n"}{.status.lastSyncRequest}{"\n"}'
```

- **They differ, for minutes:** no sync ran. The account is paused, or
  meshi's leader is not running: check the pods and the lease in
  `meshi-system`, and the log.
- **They are equal, but nothing changed:** the sync ran. Look at
  `Synced` and `lastSyncError`. A requested sync runs at once even
  during the 5-minute wait after a rate limit, so on an account that
  has just hit its limit it may have failed again for the same reason.
- **The annotation is unchanged:** the request did not arrive. A
  `kubectl annotate` without `--overwrite` fails when the annotation is
  already there; give it `--overwrite` and a new value.

### Nobody knows whether an account was created

Adding an account ended with `nobody knows whether meshiaccount <account> was
created`: the API server or meshi's database failed in the middle of the write,
and did not answer the question for the account either. meshi then deletes
nothing, as the account may be there and need its Secrets.

1. When the UI and the API answer again, look for the account in the list.
2. If it is there, all is well; it syncs by itself. Its Secrets may lack their
   owner: then they stay when you delete the account, and you delete them by
   hand.
3. If it is not there, delete the Secrets that the message names, then add the
   account again. As long as they are there, the answer is `secret ... already
   exists`. Without Kubernetes you cannot delete them: give the account another
   name.

`<secret> of this request could not be deleted` and `there was no answer to the
write of <secret>` mean the same for one Secret: the account was not created,
and that Secret may be left.

### The key is not at the ISP

With `registerKey`, each sync looks for the account's key at the ISP and
registers it when it is not there ([the key at the
ISP](accounts.md#the-key-at-the-isp)). The account's card shows the key's
name there, or why it is not. With kubectl:

```console
$ kubectl -n default get macct cloud-main -o jsonpath='{.status.ssh.atISP}{"\n"}'
```

| `message` | Cause | Fix |
|---|---|---|
| `the account's Hetzner Cloud token has Read permission only, so meshi cannot add the key: ...` | A Read token may look for the key, but not add one. | Add the public key from the card to the project yourself, under **Security → SSH keys** and any name: the next sync finds it. Or give the account a Read & Write token ([rotating credentials](accounts.md#rotating-credentials)). |
| `the ISP did not take the key: ...` | The ISP refused the key; its error follows. | Put right what the error says. An ISP may not take every type of key: **New key…** makes an Ed25519 key. |
| `the ISP's request limit is reached; meshi looks for the key again at the next sync` | The account's [request limit](#rate-limits). | Wait for the next sync. If it comes back, give the account a longer `syncInterval`. |
| `meshi could not ask the ISP for the key: ...; it tries again at the next sync` | The ISP did not answer, or failed. | Wait for the next sync. If it stays, see [network](#network). |

- **A name beside the message** is the last that meshi knows of: an
  earlier sync found the key under it, or meshi registered it so. The key
  is most likely still there.
- **Nothing at all**, neither a name nor a message: `registerKey` is off,
  the account is paused, its syncs fail ([Synced is
  False](#synced-is-false)), or meshi cannot read the key
  ([below](#the-account-shows-no-ssh-key-or-says-why-not)).
- **The key came back** after somebody removed it at the ISP: that is
  what `registerKey` is for. Turn it off first, then remove the key.
- **Several keys have the account's name**: each key the account ever had
  is there. The present one is the one on the card; the digits at the end
  of its name are the first of its MD5 fingerprint.

## Hosts

### Hosts stay Pending

`Pending` means one of four things: the host was listed but its
details were never read; its account's
[acquisition](accounts.md#acquisition) is on and the host is not
acquired; it was acquired, and there is something on its disks that
nobody decided about ([below](#a-host-stays-pending-there-is-something-on-its-disks));
or its account wants its servers in the rescue system, and this one does
not wait there ([below](#a-host-stays-pending-not-in-the-rescue-system)).
Its conditions say which:

```console
$ kubectl -n default get mhost robot-main-2345680 \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

**The details were never read** (no `Described` condition, or
`Described=False`): the first `refresh` has not gone through. Look at
the host's `status.lastOperation`.

| What you see | Cause | Fix |
|---|---|---|
| `lastOperation` is a `refresh` in state `Pending` whose message says it hit the provider's rate limit and runs again in 5m0s | A Robot account's first sync: it refreshes every new host, about three requests each, and a large account runs over the 200 an hour. | Wait: the refresh runs again every 5 minutes until it gets through, and a large account settles within an hour or two. A long `syncInterval` at first leaves the budget to the refreshes ([accounts](accounts.md#rate-limit-and-sync-interval)). |
| `lastOperation` is a `refresh` in state `Failed`, with another message | The provider refused the refresh: see [an operation failed](#an-operation-failed). | Fix the cause, then request a refresh (UI, API or annotation) or wait for the next sync. |
| `lastOperation` is a `refresh` in state `Pending`, saying the account is paused | A paused account starts no operations. | Resume the account. |
| The host's `meshi.zhurko.de/operation` annotation holds a `refresh`, and `lastOperation` does not show it yet or shows it `Running` for long | The host controller is busy with other operation steps (`--max-concurrent-operations`, 4 by default, steps at once, and at most 2 ISP calls per account at once), or it is not running. | Wait for the queue; check that meshi's leader runs ([an operation stays Pending](#an-operation-stays-pending)). |
| No `lastOperation` and no operation annotation | No sync has requested a refresh yet. | Check that the account is `Synced`; check meshi's log. |

**The host is not acquired** (`Acquired=False`): the reason and the
message say what it waits for, or what went wrong
([what to do](hosts.md#what-to-do-with-a-host-that-is-not-acquired)).

| `Acquired` says | Cause | Fix |
|---|---|---|
| `Waiting`, `meshi logs in to it by itself, at most 2 hosts of the account at a time` | Nothing is in the way: the host is in the queue. Every sync asks for the next ones, and so does the end of each acquisition. | Wait. Ask for `acquire` to have the host at once. If no host of the account is `InProgress` for longer than a `syncInterval`: the account is paused, meshi's leader is not running, or the hosts of many accounts wait (the accounts take turns, and one fewer than `--max-concurrent-operations` run over all of them). |
| `Waiting`, `this server was there before: look at it, then take it or leave it alone` | The server was there when the account's acquisition was turned on, which is when the account was added unless somebody turned it off. meshi logs in to such a server only when somebody asks for it ([servers that were there before](concepts.md#servers-that-were-there-before)). What stands behind a semicolon keeps the login from working. | Ask for `inspect`, look at what it found, then ask for `acquire`, or leave the server alone (`hold`). |
| `Waiting`, `this server was there before, and has been looked at: take it or leave it alone` | Somebody has looked at it, and nobody has decided yet. | Ask for `acquire`, or leave the server alone (`hold`). |
| `Waiting`, `a new server that meshi leaves to a person: ...; look at it, then take it or leave it alone` | The account has meshi take its [new servers](accounts.md#new-servers-by-themselves), this one came since, and it did not prove that it is new, or somebody has it. | See [below](#meshi-leaves-a-new-server-to-a-person). |
| `Waiting`, `the server is off: meshi looks whether it is a new one once it is switched on at the ISP` | Such an account, and a server that came since and is off. meshi switches no new server on by itself. | Switch it on at the ISP. Switched on with meshi, it is yours, and meshi leaves it to you. |
| `Waiting`, `no sync has said yet whether it is a new server` | Such an account, and a host that no sync has marked yet. | Wait for the next sync. |
| `Waiting`, `no sync has gone through since the account's acquisition was turned on` | meshi does not know yet which servers were there before. | Wait for the sync. If it does not come: the account is paused, or its condition `Synced` says what failed. |
| `Waiting`, `the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host` | meshi has nothing to log in with. | [Set up SSH inspection](accounts.md#ssh-inspection); or give the server [a login of its own](hosts.md#a-server-with-a-login-of-its-own); or [accept](hosts.md#accepting-a-host) the hosts, or turn the account's acquisition off. |
| `Waiting`, `the host's login uses the account's key, and the account has none` | The server has a login of its own that takes the account's key, and somebody removed that key. | Give the account a key, or [set the login](hosts.md#a-server-with-a-login-of-its-own) again with a password or a private key. |
| `Waiting`, `the server's details are not read yet` | The first refresh is under way. | See the table above. |
| `Waiting`, `the server is off: meshi acquires it once it is on` | The provider says the server is off. meshi switches nothing on by itself. | Switch it on; the sync that sees it on asks for the acquisition. |
| `Waiting`, `the power is unknown: ask for acquire` | The provider does not say whether the server is on, and it is not a Robot server that is `ready` and that meshi has a key or a login of its own for: Robot is still setting it up, it is cancelled, a Cloud server is on its way from one state to the next, or the account has a password only. Or the account has a password beside its key, `passwordToNewHostKey` is on and no host key is recorded for the server, so that whoever answers there could get the password. So meshi does not try by itself. | Ask for `acquire`: it logs in whatever the power says. With a password beside the key you can turn `passwordToNewHostKey` off instead: meshi then tries with the key alone. |
| `Waiting`, `no IPv4 address: accept the host` | meshi logs in at the IPv4 address only. | [Accept the host](hosts.md#accepting-a-host). |
| `Waiting`, `a password goes only to a recorded host key: ...` | The account has a password only, and no login has recorded the server's host key yet. | Give the account a key; or enter the password as [a login of the server's own](hosts.md#a-server-with-a-login-of-its-own), where you confirm the host key; or set `inspection.passwordToNewHostKey: true`, knowing the risk ([host keys and passwords](security.md#ssh-inspection)). |
| `Waiting`, `the server is left alone, as it is in use: it waits until it is released` | Somebody [left the server alone](hosts.md#held-hosts-and-release) (`spec.hold`), so meshi does not log in to it by itself. Its phase is `Held`, not `Pending`. | Nothing, as long as it is in use. Ask for `acquire` if you want its checks all the same: it only reads. |
| `Waiting`, the host is claimed, in maintenance, archived, or the account does not list it | Such a host is not `Pending`; it keeps its place and is acquired once the cluster gives it back, or once it is out of maintenance, restored or listed again. | Nothing. |
| `InProgress` | An acquisition runs. | Wait: it takes a little over 4 minutes at most, one through the rescue system some minutes, and at most half an hour before it cleans up; when it has to ask the provider for the hardware and hits the rate limit, it waits 5 minutes first (the host's `lastOperation` says so). |
| `Failed`, `the server does not hold the account's key SHA256:...: add the account's public key ...` | The server refused the key: it is not in the `authorized_keys` of the user the message names. A server that was ordered without the account's key, or with one that the account had before, does not have it. | Add the public key (the account's card, `status.ssh.publicKey`) to the server, then ask for `acquire`; or, where you have a user and a password for the server, give it [a login of its own](hosts.md#a-server-with-a-login-of-its-own); or acquire the host [through the rescue system](hosts.md#acquiring-through-the-rescue-system), which restarts the server. |
| `Failed`, `the server does not take the private key of this host's login for root: set the login again` | The server refused the private key of its own login. | [The login of one server does not work](#the-login-of-one-server-does-not-work). |
| `Failed`, another message | The login or the script failed, as an [inspection](#the-inspection-fails) can. | Fix the cause, then ask for `acquire`; meshi tries again by itself after an hour, but not on a server that was there before. A server without a system, or with one nobody can log in to: [acquire it through the rescue system](hosts.md#acquiring-through-the-rescue-system). |
| `Failed`, `reading the hardware of server ... from the provider failed: ...` | The login went through, and the provider did not answer what hardware the server has. | Ask for `refresh`, then for `acquire`. |
| `RuledOut` | A check failed: a disk that fails its health check, fewer disks or less memory than the provider names. | Have the server put right, then ask for `acquire`; or accept the host with the reason why it is fine. A hardware RAID controller that shows its drives as one disk is such a reason. |
| `NotRequired`, and the host is still `Pending` | Not the acquisition: the details were never read. | See the table above. |

After the account's SSH settings change, the hosts that wait are asked
for with the sync the change starts; those that failed within the hour
wait for the hour to pass, or for your `acquire`. After you gave a server
a login of its own, the UI asks for the acquisition at once. With the API
or kubectl, ask for `acquire` yourself, or wait for the account's next
sync. A server that was there before waits for you in each of these cases.

### A host stays Pending: there is something on its disks

`Acquired=True`, and the host is `Pending` all the same: its acquisition
set the gate (`status.disks.gate`), and condition `DisksFree` is not
`True`; or somebody decided to [keep its
data](hosts.md#keeping-the-data), with the gate or without it. An install
that kept the data sets the gate too, on any host, so the host still
waits for a person after its release. The phase says why when you hover
over it, and the host's page has the panel **What happens to its disks**
([hosts](hosts.md#what-happens-to-a-servers-disks)).

```console
$ kubectl -n default get mhost robot-main-2345678 \
    -o jsonpath='{.status.disks.gate} {range .status.conditions[?(@.type=="DisksFree")]}{.reason}: {.message}{end}{"\n"}'
true Undecided: there is something on its disks: decide what happens to it
```

| `DisksFree` says | Cause | Fix |
|---|---|---|
| `Undecided`, `there is something on its disks: decide what happens to it` | Nobody decided. | Decide on the host's page, or with the API. A decision for an installation of your own keeps the host `Pending`, unless its server waits in the rescue system of an [account that wants that](accounts.md#servers-that-wait-in-the-rescue-system); *Others may use this server without asking again* makes it `Available`. |
| `Undecided`, with a reason the decision cannot be read | A decision written with kubectl, or by a later meshi, that this one cannot read. | Decide again; *Take back* removes it. |
| `Decided`, `decided by anna: ready to install` | A person decided for their own installation, not for others. | Nothing, if that is what they meant. Otherwise decide again with *Others may use this server without asking again*. |
| `KeepsData`, `its data is to be kept: it can be installed, not claimed`, or `...: it can be installed from the rescue system that it waits in, not claimed` | A person decided that the server's data stays, and only its system is replaced. | Nothing, if that is what they meant: install it. No cluster claims it until the decision is taken back (**Take back**); after an install, until its disks are freed. |
| `KeepsData`, `its data is to be kept, and an install cannot start in the rescue system: its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: ...`, or `...: nobody knows whether its old system was shut down cleanly: ...` | The server waits in the rescue system, and its old system may not have written out all its data before that: it was reset for the move, or it was off before, or it went off since, or it may have run since. | [Start it from its disks, and install once its system runs](hosts.md#keep-on-waiting): the old system repairs its file systems as it starts, and the install shuts it down first. Move the server back before the install only where the account's key does not get in to that system, and do not allow the reset then. |
| `KeepsData`, `its data is to be kept, and an install cannot start in the rescue system: the rescue system that it is in is not ready for an install: ...` | An operation failed, and left the server in a rescue system that nobody made ready. Its old system did shut down before. | **Make ready again…** (`acquire-rescue` with `then=wait`), then install. Or start it from its disks, and install then. |
| `KeepsData`, `...: an earlier install may have left its disks half-written, and what the installer saved of its old system is not in the rescue system that it is in: switch it off, then install again` | An install that keeps the data failed while it wrote, and the server left ump's rescue system since. | As it says. Do not start the server from its disks. [What comes then](hosts.md#when-it-fails-while-writing). |
| `Changed`, `the disks changed since anna decided: ...` | A look since the decision found something it does not cover. Someone or something wrote to the server. | Look at what changed, then decide again (**Look at it and decide again**). When a later look shows no difference, the decision holds again by itself. |
| `Changed`, `ax41-05 was installed with this decision already: look at it and decide again` | The decision to keep the data did its install, and nobody could look at the disks afterwards. Or a cluster's machine installed with it, and that install did not end as it should. | Look at the server, then decide again (**Look at it and decide again**). After a cluster's, the cluster's system is on it. |
| `RunOut`, `the decision is older than 30 days` | A decision that loses something known holds 30 days, longer only where meshi saw the server [ready in the rescue system](hosts.md#when-a-decision-holds) since. | Look at the server again (**Look again**), then save the decision again. |
| `NotLooked`, `meshi has not read its disks` | The look of the acquisition did not go through, or the `MeshiHostDisks` was deleted or restored without its status. | Ask for `inspect`, or [look through the rescue system](hosts.md#looking-again-and-through-the-rescue-system). |
| `NotLooked`, `an install wrote to its disks since meshi last looked at them` | The disks looked empty, and then an install failed or was cancelled while it wrote, or went through and nobody could look at its disks afterwards. The old look counts no more, and a decision that was made from it frees nothing. | The same: look at the server. Or [decide without a look](hosts.md#deciding-without-a-look). |
| `409` when saving: `... decided about ... Look at it again`, or `... was looked at again since you opened this` | Somebody decided or looked meanwhile. | Read what holds now, then decide again. |
| `409` when saving: `an install wrote to the disks of ... after this look: look at the server first` | The look is older than the last install. A decision to keep the data would be about a system that is gone. | Look at the server, then decide. Where that install failed while it wrote, the message offers to `install again as it was decided then`, which is the better way ([when it fails while writing](hosts.md#when-it-fails-while-writing)). |
| `409` `bob left ... alone on 17 Dec: it is in use. Release it first` | The server is held. | Release it first, if it is not in use any more. |

Hosts that were acquired before meshi had decisions, hosts of accounts
without acquisition, hosts that were only inspected and hosts acquired
again after they were acquired or accepted have no gate:
they keep their phase, and the UI says `decide about its disks` beside it
when nobody decided. In an account that wants its servers in the rescue
system every host needs a decision, unless its disks look empty.

### A host stays Pending: not in the rescue system

The account says that a host is `Available` only while its server [waits in
the ISP's rescue system](accounts.md#servers-that-wait-in-the-rescue-system)
(`acquisition.rescue.required`), and condition `InRescue` is not `True`:

```console
$ kubectl -n default get mhost robot-main-2345678 \
    -o jsonpath='{range .status.conditions[?(@.type=="InRescue")]}{.status} {.reason}: {.message}{end}{"\n"}'
False NotThere: it restarted: its own system runs again
```

| `InRescue` says | Cause | Fix |
|---|---|---|
| `NotThere`, `the last move to the rescue system did not go through: the host's history says why` | The last `acquire-rescue` failed, or somebody cancelled it: the server's old system did not shut down, for one. meshi did not leave the server in the rescue system. | Read the operation's message in `status.history`, or under **History** on the host's page. Put it right, as with a server that [does not shut down](hosts.md#when-the-server-does-not-shut-down), and make it ready again. On the hosts page the filter **Rescue system: the move there failed** finds all such hosts. |
| `NotThere`, `nobody moved it to the rescue system yet` | The account got the setting after the host, or the server came later. meshi moves no server there by itself that nobody moved there before, but [new ones](accounts.md#new-servers-by-themselves) where the account says so. | **Make ready for an install…** on the host's page, or for [many servers at once](hosts.md#many-servers-at-once). It restarts the server: what runs on it stops ([making servers ready](accounts.md#servers-that-wait-in-the-rescue-system)). |
| `Moving`, `it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn`; later `... ran again: meshi moves it back to the rescue system` | A power cut, a reset at the ISP, or somebody restarted it. The rescue system is gone with that, and meshi [moves the server back](hosts.md#when-a-server-that-waits-restarts). | Nothing. If its old system is to run, **Leave alone…** while the move waits, or **Cancel…**. |
| `NotThere`, `a new server: meshi moves it there by itself`; later `Moving`, `a new server: ...` | The account has meshi take its [new servers](accounts.md#new-servers-by-themselves), and this may be one. meshi logs in to it first. | Nothing. If you want the server yourself, **Leave alone…**, or **Cancel…** once the move is asked for. |
| `NotThere`, `a new server that meshi left to a person: ...` | It did not prove that it is new, has more on its disks than a fresh system, or somebody has it: the message says which. | See [below](#meshi-leaves-a-new-server-to-a-person). |
| `NotThere`, `it restarted: its own system runs again; meshi does not move it back: ...` | The same, and one of the [conditions](hosts.md#when-a-server-that-waits-restarts) does not hold: the message says which. | See [below](#meshi-does-not-move-a-server-back). |
| `NotThere`, `it restarted: its own system runs again; meshi did not get it back into the rescue system: ...` | meshi tried once, and the move failed: the old system did not shut down, for one. It runs, and meshi does not try again. | Read the operation's message under **History**, put it right, and make the server ready again. |
| `NotThere`, `it restarted: its own system runs again; somebody cancelled the move back that meshi had asked for` | Its old system runs, as somebody wanted. | **Make ready for an install…** once it is free again. |
| `NotThere`, `it restarted: its own system runs again` | An `inspect` or an install found that. meshi looks at the server within a minute or two, and moves it back, or says why it does not. It looks at none of a paused account, and gives up after 2 hours where the server answers nothing any more. | Wait. **Leave alone…** if its old system is to run. After the 2 hours **Make ready for an install…**, once you know that nobody wants the old system. |
| `NotThere`, `it has no IPv4 address, so it cannot wait in the rescue system: ...` | meshi reaches the rescue system at the IPv4 address only. | [Leave the server alone](hosts.md#held-hosts-and-release), or give it an IPv4 address, or turn the setting off for the account. |
| `NotThere`, another message | How the server left the rescue system, or why nobody can tell. | [Its table](#a-host-left-in-the-rescue-system). |
| `Moving`, `it is on its way to the rescue system` | A move runs. | Wait: some minutes. |
| `Moving`, `a move to the rescue system is asked for, and waits for its turn` | At most three servers of an account are moved at a time, and on Hetzner Robot only [some an hour](accounts.md#how-many-moves-an-hour). | Wait, or see [an operation stays Pending](#an-operation-stays-pending). |
| `NoAnswer`, `nothing answers there: ...` | The server is off, or something is between it and meshi. | See at the ISP whether it is on. The host is `Available` again within 10 minutes once the rescue system answers; `inspect` looks at once. |
| `NoAnswer`, `meshi has not looked at it since ...` | The host was archived, or `Missing`, and meshi did not look at its server meanwhile. | Nothing: meshi looks within a minute or two. `inspect` looks at once. |

To install on a server you need not wait for this: `install` works on a host
that is `Pending` for this reason alone. That holds as well where the server's
[data is to be kept](hosts.md#keeping-the-data). Such a server can also be moved,
and is `Available` there if its old system shut down for the move. Where it was reset
for that, or was off before, no install that keeps the data [can start
there](hosts.md#keep-on-waiting): start the server from its disks, and install
without moving it.
Turned off for the account, the setting keeps no host `Pending` for this
reason, and restarts no server.

**All hosts of the account are `Pending`, and none can be moved.** The
account's card says what is missing (`acquisition.rescue.problem` in the
API): the SSH key, or on Hetzner Cloud the [trust in the first host
key](accounts.md#a-rescue-systems-first-host-key). That happens to an account
that was written with kubectl, a chart or a GitOps tool; the UI and the API
refuse it.

**A host is `Available`, and its server is not ready for an install.** Its
account does not want its servers in the rescue system: `Available` says
nothing there of what runs. Where it does, meshi looks about every 10
minutes: a server that restarted since the last look is still `Available`
until the next. An install finds that out, and restarts the server into a
fresh rescue system first. Where it finds a system that meshi does not know,
it ends, writes nothing, restarts nothing and says so: that may be the
server's own old system, if meshi never logged in to it there. Look at it, then
install again ([what an install finds
there](hosts.md#an-install-on-a-server-that-waits)).

<a id="meshi-does-not-move-a-server-back"></a>
**meshi does not move a server back.** A server that waited has restarted, and its host
stays `Pending` with `it restarted: its own system runs again; meshi does not move it
back:` and one of these:

| The reason | What to do |
|---|---|
| `its host was held by anna`, `anna had left it alone`, `its host was claimed by ...`, `its host was in maintenance`, `its host was archived`, `the account was paused`, or another word for a server that somebody has | Nothing, while that holds. meshi does not come back to it afterwards: **Make ready for an install…** when the server is free. |
| `meshi has not seen it wait there since it started, and it may be in use again`, or `since` something else | meshi was started again, or somebody had the server since. meshi has not seen in between what became of it. Make it ready, if nobody uses it. |
| `meshi last saw it wait there 3 hours ago, and it may be in use again` | Nothing was seen of the server for more than 2 hours: meshi was stopped, or had no network, or the move waited that long for its turn. The same. |
| `it did so 3 times within 24 hours, and the server goes on restarting` | Something restarts the server time and again. Look at its console and its hardware at the ISP. A move that you ask for begins the count anew. |
| `it did not see this system's host keys as it shut the server down for the rescue system` | The system that runs did not show its keys on SSH before the move. It cannot be told from another system, so a person looks. The same. |
| `the account did not have its servers wait in the rescue system` | The setting was turned off meanwhile. Nothing. |
| `its data was to be kept` | Somebody decided to [keep the data](hosts.md#keeping-the-data). The system with that data runs again, and somebody may be at work there. [Install as it is](hosts.md#keep-on-waiting): the install shuts that system down itself. Or make the server ready once more, and install there. |
| that the account has no SSH key, or the server no IPv4 address | What the rescue system needs. Give the account its key again. |

To have meshi move no server back at all, [turn the setting
off](accounts.md#servers-that-wait-in-the-rescue-system) for the account.

<a id="meshi-leaves-a-new-server-to-a-person"></a>
**meshi leaves a new server to a person.** The account has meshi [take its new servers by
itself](accounts.md#new-servers-by-themselves), and this one waits for you all the same. meshi
restarts a server by itself only where it is certain that nobody uses it, and does not come
back to this one, also when the reason is over. Look at it, then take it with **Make ready
for an install…** or leave it alone. The host's page, its history and the event
`NewServerLeft` have the reason:

| The reason | What it means |
|---|---|
| `it came before meshi had seen the same list of the account's servers for 10 minutes` | The setting was turned on, or the credentials changed, a short time before, or the account had no server until then. The card says from when on a server is a new one. |
| `meshi had not listed the account since it started, or since the account was changed or paused, as it came`, or `meshi started anew, or the account was changed, since it came` | meshi was started again, or the account was paused or got other credentials, between the listing without the server and its move. What meshi saw itself is gone then. |
| `the ISP's list of the servers was not complete as it came`, `30 servers came at once that meshi did not know, more than 25`, `meshi had not listed the account for more than 7 days as it came`, `the clock was set back since ...` | The listing does not say for certain that the server is new. Many servers at once may be another account's. |
| `the account had more than 2000 servers, ...` | meshi keeps no longer list. No server of this account is a new one any more. |
| `another account of this meshi has the same server` | It may be in use in the other one. It says so too where somebody wrote a second host for a server of this account. |
| `it had a host already as it came` | Somebody wrote its host before the sync, or the server was gone from the listing for a while. |
| `it does not take the account's key`, `it did not let meshi in with the account's key alone`, `the account's key does not let meshi in as root`, `it has a login of its own` | It was not ordered with this key, or not for `root`. |
| `its system was there before meshi listed the account without the server` | The files that a system makes at its first start are older than the server is in this account, or the server has run for longer: it was moved from another project, was rebuilt, or its image has the host keys baked in. At Hetzner Robot also a server that was installed before Robot listed it. |
| `its clock is more than 10 minutes off`, `a file that its system made at its first start is from the future, by its own clock`, `its system has no SSH host keys in /etc/ssh`, `its system has no /etc/machine-id of its own`, `its system did not say how old it is`, and the like | meshi reads the age of the system from its files and its clock, and could not. An image of your own may be made otherwise. |
| `its log has a login that meshi does not know as one of its own` | Somebody, or a program such as Ansible, has logged in over SSH. It may have been meshi itself: a login that broke off, one of another meshi, or one before you moved the server yourself. The system's journal has it: `journalctl -t sshd -t sshd-session | grep Accepted`. |
| `its log does not say who has logged in to it since it was made`, `its log does not say who has logged in to it since it started` | The system keeps no journal, keeps it in memory and restarted since, or the journal does not have the logins over SSH. So it is with a system that keeps its journal in memory and that [an installer made](hosts.md#a-system-that-an-installer-made), as at Hetzner Robot, also at its first start. meshi cannot know then whether somebody uses the server. |
| `a service answers on its TCP port 9090` | Cockpit, for one, which some images have: one can log in there, and meshi looks for logins over SSH and at the console only. Any other port but 22, 111 and 5355 counts as well, also a second one of the SSH service. Only in the rescue system that a server is handed over in does that one not count. |
| `somebody has logged in to it`, `somebody has worked on it`, `it was ordered with a script of its own (cloud-init user data)`, `a service answers on its TCP port 443`, `ump installed its system` | Somebody uses the server, or is about to. |
| `there is more on its disks than a fresh system`, `meshi cannot tell what is on its disks`, `a look found what a fresh system does not have: ...`, `its disks look empty although a system runs on it`, `it waits in the ISP's rescue system, and its disks are not empty` | Look at **Disks** on the host's page, and [decide](hosts.md#what-happens-to-a-servers-disks). |
| `its hardware is not what the ISP names, or a disk fails` | See **Acquisition** on the host's page. |
| `anna had left it alone`, `anna asked for reboot`, `anna decided about its disks`, `its host was in maintenance`, `somebody cancelled the move that meshi had asked for`, or another word for a person's doing | The server is that person's from then on. |
| `its old system may have run again before anna moved it` | The server waited in the rescue system, restarted or went off, and a person moved it back before meshi did. meshi has not seen whether anybody used its old system meanwhile: decide about its disks. |
| `the account did not have meshi take its new servers any more` | The setting was turned off meanwhile. |
| `its move to the rescue system did not go through` | The fresh system did not shut down, or the ISP refused something: see the operation under **History**, and [an operation failed](#an-operation-failed). The account's next new server waits an hour. |
| `it answered nothing for 2 hours after it had proved that it is new`, `meshi did not get it into the rescue system within a day` | The server is off or out of reach, many moves were before it, or its acquisition fails each time: **Acquisition** on the host's page has the server's own words. With `Your password has expired` it was ordered without a key: the ISP sent a password then that somebody has to change at the first login. |

If every new server is left to you, look at the account's card: it says since when a server
is a new one, or that the list of its servers is not closed yet. `status.acquisition.known`
of the account [has that list](reference.md#knownservers).

### A host left in the rescue system

A server may be in the rescue system because somebody wants it there: an
`acquire-rescue` with `then=wait` [leaves it
there](hosts.md#a-server-that-waits-in-the-rescue-system). The host says
so in `status.waiting`, with who asked for it, and its `state` is `Ready`:

```console
$ kubectl -n default get mhost robot-main-2345678 -o jsonpath='{.status.waiting.state} {.status.waiting.by}: {.status.waiting.message}{"\n"}'
Ready user:anna: ready in the rescue system
```

Nothing is wrong then. To start it from its disks, ask for an
`acquire-rescue` with `then=back`, or for a `reset`.

| `status.waiting` says | Cause | Fix |
|---|---|---|
| `NoAnswer`, `nothing answers there: it may be off, or out of meshi's reach` | Three looks within 5 minutes found nothing: the server is off, or something is between it and meshi. | See at the ISP whether it is on. The host says `Ready` again within 10 minutes once the rescue system answers; `inspect` looks at once. |
| `NoAnswer`, `meshi has not looked at it since its host was archived`, or `since the ISP's account did not list it` | The host was `Ready`, and meshi does not look at the server of an archived or `Missing` host: its own system may run by now. | Nothing: once the host is restored, or listed again, meshi looks within a minute or two. `inspect` looks at once. |
| `NotThere`, `it restarted: its own system runs again` | Somebody or something restarted the server; the rescue system is gone with that. meshi knows the system by its host key, which it read before it shut that system down, or at a login. Where the account wants its servers in the rescue system, meshi [moves it back](hosts.md#when-a-server-that-waits-restarts), or the message says why not. Elsewhere it does nothing. | Ask for the `acquire-rescue` with `then=wait` again, if it is to wait there. |
| `NotThere`, `anna installed debian-13 on it` | An install went through, and the server runs its new system. | Nothing. Where its account wants it in the rescue system, its host is `Pending` once it is released: ask for the `acquire-rescue` with `then=wait` when the server is free for another install. |
| `NotThere`, `it runs a system that meshi did not see before` | Another host key answers: a rescue system that somebody else started, or a system of the server's own that meshi never logged in to. | Look at its console at the ISP. |
| `NotThere`, `the account has another key now: ...` | The account's key changed, and the rescue system knows the old one. | The old key still opens it ([another key while servers wait](accounts.md#another-key-while-servers-wait)). Move the server there again, or start it from its disks with a `reset`. If the account was to keep its old key, give it that one again: the host says `Ready` again within 10 minutes; `inspect` looks at once. |
| `NotThere`, `it still runs that rescue system, which refuses the account's key now` | Somebody changed the keys in the rescue system. | Move the server there again, or start it from its disks with a `reset`. |
| `NotThere`, `meshi cannot log in to that rescue system any more: ...` | The account's key Secret is gone, or holds no key. | Put the Secret right: the host says `Ready` again within 10 minutes; `inspect` looks at once. |
| `NotThere`, `... asked to reset it, and nothing says that this went through: check again whether it still waits` | The ISP refused a power action, or its answer was lost. | `inspect`: it reads the server where it is, and says so. |
| `NotThere`, `... asked to reset it, and the rescue system still answers there: check again in 5 minutes` | A check came less than 5 minutes after somebody asked for a restart, and the rescue system had not gone down yet. | `inspect` again 5 minutes after the request: the host says `Ready` when the server is still there. |
| `NotThere`, `... asked to reset it, and a system that meshi does not know answers there: check again in 5 minutes` | The same, where the system that answers refuses the account's key: it may be the rescue system, or the server's own. | The same. After the 5 minutes it counts as the server's own. |
| `NotThere`, `... asked to reset it, and nothing answers in the rescue system any more` | A check found nothing 5 minutes or more after somebody asked for a restart. The rescue system would answer by then, so the server's own system starts, and does not answer meshi. | See at the ISP whether its system runs. |
| `NotThere`, `... asked to reboot it, and the ISP took that: check again whether it still waits`; the same with `switch it off` | The system that runs is only asked to restart or to go down, and the rescue system may pay no heed to it; that of Hetzner Cloud goes down within half a minute. | `inspect`. When it still waits, `reset` starts it from its disks, and `power-off-hard` switches it off. |
| `NotThere`, `a restart into the rescue system that anna asked for failed, and left it in the rescue system that it had started: ...`, or `..., and left it in a rescue system: ...` where nobody saw whether it is that one | Moving a server that waited failed. meshi does not start it from its disks: nobody asked for that. | Ask for the `acquire-rescue` again, with `then=wait` or `then=back`. |
| `NotThere`, `an install that anna asked for failed, and left it in ump's rescue system: ...`; the same with `was cancelled` | An [install that started there](hosts.md#an-install-on-a-server-that-waits) had loaded ump's rescue system and then ended before it wrote. Nothing was written; the operation's message says why it ended. meshi does not start the server from its disks: nobody asked for that. | Ask for an `acquire-rescue`, with `then=wait` to have it wait again or `then=back` to start it from its disks, or for the install again. |
| `NotThere`, `it is in the rescue system that an operation left it in: ...` | A check found the server in such a rescue system. It lets meshi in, and may take a password too. | The same. |
| `NotThere`, `..., and nothing answers there: look at it at its provider, and check again` | An operation moved or restarted a server that waited, and nothing answered afterwards. | See at the ISP what its console shows, then `inspect`. |
| `NotThere`, `anna asked to start it from its disks, and it runs a system that meshi does not know: look at it, and check again` | The rescue system took connections and showed no host key when meshi was to start the server from its disks, or its own system did. meshi sent no reset, to cut nothing off. | See at the ISP what its console shows. If it is the rescue system, `reset` starts the server from its disks. |
| `NotThere`, `it runs a system that meshi does not know and that does not let meshi in: look at it, and check again`; or that after `a restart into the rescue system that anna asked for failed, and` | Moving the server failed, and what answers now refuses the account's key. It may be a rescue system, or the server's own. With `runs` `Unknown` a failure of the next operation does not start the server from its disks; with `Leaving` it does. | See at the ISP what its console shows. `reset` starts it from its disks. If its own system runs, put the account's key there, or give the host [its own login](hosts.md#a-server-with-a-login-of-its-own), then `inspect`. |
| `NotThere`, `a system runs there that takes no SSH connection, and nobody knows which: look at it, and check again` | An [install](hosts.md#an-install-on-a-server-that-waits) ended for that and restarted nothing: for 2 minutes the server refused the connections to its SSH port, or showed no host key. The rescue system does neither. | See at the ISP what its console shows. If nobody uses that system, ask for the install again: it resets the server. |
| `NotThere`, `..., and nobody has seen since which system it runs: check again` | An operation failed, and its cleanup did not come to its end: the ISP did not take the restart, or the account is gone. The operation's message says more. | `inspect`. If the rescue system runs, `reset` starts the server from its disks. |
| `NotThere`, `..., and it is off: switch it on, or have it wait there again` | A server that had waited ran its own system again, or a system that nobody knew. Moving it shut that system down, and then failed or was cancelled. Or somebody switched it off while it was moved, and the ISP refused to start it. Or the server went off after [an install](hosts.md#an-install-on-a-server-that-waits) had left the rescue system for ump's. | As it says. |
| `NotThere`, `it was switched on since: it starts from its disks` | An operation had left the server off, and the ISP says that it is on: somebody switched it on. | Nothing. A check says whether its own system answers. |
| `NotThere`, `it was off: the rescue system went with its power` | The ISP said that the server was off, as somebody checked it or asked for something else. | Ask for the `acquire-rescue` with `then=wait` again, if it is to wait there. |

A `then=wait` that fails with `the MeshiHost CRD in the cluster ... is
older than meshi and does not know status.waiting` needs [meshi's
CRDs](install.md#crds-and-new-fields) of the same release. The server went
back to its disks. One that fails with `the rescue system still takes
passwords over SSH after they were turned off there` found a rescue system
that meshi could not close; so does `password logins could not be turned
off in the rescue system: ...`, which says why.

Every other `acquire-rescue` takes the server back. One that fails or is
cancelled disarms the rescue system and starts the server from its disks
again, or switches it off again, unless the server waited there before. A
message that ends in `; cleanup did not finish at <step> (...): ...; see
troubleshooting` says that this did not go through, and what may be
left: meshi tried for 30 minutes, or for 6 hours where it had shut the server
down and could not start it, or the account was deleted meanwhile. Where meshi had
asked the server to shut down and does not know how it is, the message ends in
`meshi asked the server to shut down, and it may be off: look at it at its
provider, and switch it on there if it is`.
A meshi that was [rolled back](install.md#crds-and-new-fields) while an
`acquire-rescue` ran leaves the same, and so does an `install` whose
cleanup did not finish before its installer began. An install that ends
with `the disks may be half-written` leaves the server in ump's rescue
system on purpose: [an install failed](#an-install-failed).

| The message says | What may be left |
|---|---|
| `did not finish at leave-rescue`: `the rescue system may still be armed, and the server may still run it` | The next restart of the server starts the rescue system, and the server may be in it now. Where the message names that, the server may be off as well. |
| `did not finish at boot-back`: `the server may still run the rescue system, be off, or be on although it was off` | The rescue system is disarmed; the server was not seen to leave it, the ISP did not take the start of a server that meshi had shut down (the message ends in `the server is off: switch it on, or try again` then), or the ISP did not say whether it took the reset and the server answers nothing. Or meshi had more than about 20 hosts to wait for at once and looked at this one too seldom: ask for fewer at a time, or raise `--max-concurrent-operations`. |
| `did not finish at restore-hold`: `the host may still be held for the install, and its decision about the disks marked as used by it` | An install's cleanup could not give back the hold and the decision: the host may be `Held` with the reason `Install`, and the decision's `usedBy` names the install, so that the decision cannot be changed and another install is refused. | [Release the host](hosts.md#releasing-a-host) where it is held for that install; then look at the decision (`spec.decision.usedBy` of the `MeshiHostDisks`) and decide again if it is still marked. |

Put it right by hand, in this order:

1. **See whether the rescue system is armed.** Hetzner Robot: the
   server's **Rescue** tab. Hetzner Cloud: the server's **Rescue** tab in
   the Cloud Console. Make sure that it was meshi's and not somebody
   else's.
2. **Disarm it there.** Armed, it takes the server's next restart.
3. **Reset the server**, on its page in meshi (**⋮ → Reset…**) or at the
   ISP: it starts from its disks. Where the server was off before,
   switch it off instead (**⋮ → Power off (hard)…**). The rescue system
   runs in memory, and meshi wrote nothing on the disks.
4. **See that it is back.** The server answers with its own SSH host key,
   the one in the host's `status.inspection` (`hostKey`, or `loginHostKey`
   for a login of the server's own) where meshi recorded one; the rescue
   system has another. A server without a system answers
   nothing any more.

Then ask for the acquisition again if it is still needed. The account's
key stays at the ISP, as after every `acquire-rescue`
([accounts](accounts.md#the-key-at-the-isp)).

### Hosts are Missing

`Missing` means the account's last successful listing did not have the
server (condition `Listed=False`, reason `NotListed`). meshi never
deletes a host by itself; `status.lastSeen` says when a listing last
had it.

| Cause | What to do |
|---|---|
| The server was cancelled and has ended, or was deleted (Cloud). Robot keeps listing a cancelled server, with the status `cancelled`, until the cancellation takes effect. | [Archive the host](hosts.md#archiving-a-host): it keeps its record and leaves the counts. Delete it only if you want no record. |
| The server now belongs to another account. If that account is in meshi too, the server appears there as a new host under a new name (`<account>-<server ID>`); the old host stays `Missing`. | Archive or delete the old host; labels and descriptions do not move with it, set them on the new one. |
| The Secret holds the credentials of another account or project (a Cloud token of the wrong project after a rotation): every host is `Missing`, and the other project's servers appear. | Put the right credentials back and sync now: the hosts return to their phase. Delete the hosts the wrong listing created. |
| A listing left the server out once. | Nothing: the next listing that has the server sets `Listed=True` again. |

Archive a host with **Archive…** on its page, or `POST
/api/v1/hosts/default/robot-main-2345679/archive`. Delete one with
`kubectl -n default delete mhost robot-main-2345679`, **Delete** on its
page in the UI, or `DELETE /api/v1/hosts/default/robot-main-2345679`.
A claimed or a held host cannot be archived, nor deleted through the API
(`409`).

### A host stays Held

`Held` means that somebody left the server alone, as it is in use:
nothing is installed on it and no cluster claims it until somebody
releases it. An [install](hosts.md#installing-an-operating-system) holds
its host too, with the reason `Install`, and the host stays `Held`
after it. A host that a cluster [gave back](hosts.md#giving-a-claimed-host-back) is held
with the reason `GivenBack` where its disks were not all erased. A hold has no end of its own, and meshi never releases a
host by itself. The host page says who holds the host, since when and
why, and so does `spec.hold`:

```console
$ kubectl -n default get mhost robot-main-2345678 -o jsonpath='{.spec.hold}{"\n"}'
```

| What you see | Why | What to do |
|---|---|---|
| The host is `Held`, and the server is not in use any more | Nobody released it. | Ask whoever left it alone, then press **Release…** on its page, or ask for `release` ([releasing a host](hosts.md#releasing-a-host)). What is on its disks stays. |
| No **Release…** on the page | Releasing needs `hosts.install` and `hosts.operate` in the host's namespace, as the page says. Those who may leave a server alone (`hosts.update`) need not be able to release it. | Ask an `operator` or `admin` of the namespace. |
| **Release…** is off, or `409` `an operation is under way on ...: cancel it or wait for it` | Another operation of the host is asked for, waits or runs. On a paused account it waits until the account is resumed. | Wait for it, or cancel it, then release the host. |
| The host is held with the reason `GivenBack` | A cluster gave the server back, and not all of its disks were erased, or whoever ordered that wanted it held. The note says which: `there is something else on it than clusters/first-abc left: nothing was erased` (with the name of another system where meshi knows it), `its disks were kept: the old node of clusters/first-abc runs again when the server starts from them`, `not in the server any more, and not erased: V1G0AAAA: may hold the secrets of clusters/first-abc`. | Look at the disks ([looking again](hosts.md#looking-again-and-through-the-rescue-system)), see to the ones that the note names, then release the host. An [install](hosts.md#installing-an-operating-system) that erases writes over a part of a disk only: wipe one yourself where nobody may read the cluster's secrets. |
| The host is released, and not `Available` | It has the phase it would have had without the hold: `Maintenance`, `Missing`, or `Pending` where it is not acquired yet, or waits for a decision about its disks. | [Hosts stay Pending](#hosts-stay-pending), [there is something on its disks](#a-host-stays-pending-there-is-something-on-its-disks), [Hosts are Missing](#hosts-are-missing), or switch maintenance off. Releasing with *They may be erased, by others too* frees the disks. |
| The host is held with the reason `Install` | An install held it: it runs, ran, or failed while writing. A [claimed host](hosts.md#installing-a-claimed-host) is held so only while its cluster's install runs, and after one that failed while writing. | When the system is no longer needed as it is, release it; the disks stay as they are. After a half-written install, [install again](hosts.md#installing-again) or release. |
| The host is held with a reason other than `InUse` and `Install` | Somebody wrote `spec.hold` with kubectl, or a later meshi did. Every reason holds the host. | Find out who and why, then release it as any other. |
| The host was `Held` and is not, and its history has no `release` | `spec.hold` was removed with kubectl; the host was deleted, with kubectl, and came back; or a rollback to a meshi that does not know holds dropped it ([upgrade](install.md#crds-and-new-fields)). | Leave the server alone again. |
| `409` `Release it first` when archiving or deleting the host, or deleting its account | The host is held. | Release it, if the server is not in use any more. |

### An archived host

| What you see | Why | What to do |
|---|---|---|
| A host is gone from the hosts page | It was archived. | The summary's `N archived` leads to the archive; its page says who archived it and why. **Restore** brings it back. |
| `409` `conflict`, `... is archived: meshi runs no operations on archived hosts; restore it first` | An action on an archived host. | Restore it first, if you mean it. |
| An operation by annotation ends `Failed` with `the host is archived` | The same, asked with kubectl. | Restore it first. |
| `409` `conflict` when archiving | The host is claimed, has an operation request that is not done yet, cleans up after an operation of several steps that was cancelled (`is cleaning up after <action>; wait for it`), is held, or is archived already. | Wait for the operation or its cleanup; a held host must be [released](hosts.md#releasing-a-host) first, and a [claimed one](hosts.md#claimed-hosts) given back. |
| `500`, `... does not know spec.archive; upgrade meshi's CRDs` | The cluster's MeshiHost CRD is older than meshi. | Apply the CRDs of meshi's version ([upgrade](install.md#crds-and-new-fields)). |
| `Not counted: N archived hosts the ISP still lists` | Archived servers the ISP still lists: a cancelled Robot server until its term ends, or one nobody cancelled. | Check them at the ISP; the ISP may still bill them. |
| The account of an archived host shows `deleted` | Its account was deleted; the archived host stayed. | Nothing; delete the host when you no longer need its record. |
| An archived host is live again, and owned by its account | A rollback to a meshi without the archive, which drops `spec.archive` ([upgrade](install.md#crds-and-new-fields)). | Archive it again after the upgrade. |

### A deleted host comes back

Deleting a host removes it from the inventory only. While its account
lists the server, the next sync creates the host again (`Pending`, then
`Available`, once it is acquired where the account's acquisition is on).
To keep a server that is in use away from provisioning, leave it alone
instead ([held hosts](hosts.md#held-hosts-and-release)). That goes for a
server that [was there
before](concepts.md#servers-that-were-there-before) too: the new host has
no mark, and meshi logs in to it by itself. Only in an account that has meshi take its [new
servers](accounts.md#new-servers-by-themselves) the new host says again that the server was
there before.

### A price or date is not kept

Changing a host's price or date in the UI or the API answers

```json
{"error": {"code": "internal", "message": "the MeshiHost CRD in the cluster (meshihosts.infrastructure.cluster.x-k8s.io) is older than meshi and does not know spec.price; upgrade meshi's CRDs (docs/install.md), then try again"}}
```

The cluster's CRDs are older than meshi: installed with
`crds.install: false` and not applied again, or put back by a `helm
rollback`. Apply the CRDs of meshi's version
([upgrade](install.md#crds-and-new-fields)). Against older CRDs,
`kubectl patch` is refused with `unknown field` or, depending on the
kubectl version and its `--validate`, succeeds and drops the fields.
Check with `kubectl get mhost <name> -o jsonpath='{.spec.price}'`.

Adding an account with a key answers the same of the MeshiAccount CRD and
`spec.inspection.registerKey`, and so does turning [the registration of
its key](accounts.md#the-key-at-the-isp) on.

A price or date that was there and is gone was most likely dropped by
a rollback to CRDs without the fields; set it again after the upgrade.
A host that was deleted and came back has lost them too
([removing a host](hosts.md#removing-a-host)).

### Two hosts have the same name in the UI

The UI titles a host with its server's name at the ISP, and server
names repeat: two accounts, or two Robot servers of one account, can
each have a `web-1`. The object's name under the title
(`cloud-main-100001`, `robot-main-2345678`) tells them apart, and so do
the account and the server ID. A Robot host titled with its object's
name, such as `robot-main-2345680`, has a server without a name in
Robot, or one named after its number. Give it another name there, and
the next sync shows it
([host names and server names](hosts.md#host-names-and-server-names)).

### Robot hosts show power unknown

A Robot listing asks for each ready server's power state separately,
and stops asking at Robot's first refusal: a sync that ran into the
rate limit leaves the rest of the servers with Robot's contract status
(`ready`) and power `unknown`. Servers Robot is still setting up
(`in process`) and cancelled ones are not asked at all. Lengthen the
`syncInterval` so that a whole listing fits in the budget
([accounts](accounts.md#rate-limit-and-sync-interval)); the next sync
that gets through fills the power in. From about 190 ready servers on,
no interval makes a whole listing fit, and some hosts keep showing
`unknown`. A `ready` server that waits for its acquisition does not wait
for its power: meshi logs in to it by itself where it has a key, and no
password that could go to an unknown host key
([acquisition](accounts.md#acquisition)). `auto` inspects only hosts that
are on.

### A host has no hardware facts

- **Robot:** meshi reads a server's hardware from Robot's product
  catalog by its product. Servers bought at the server auction and
  products Hetzner no longer sells are not in the catalog, so their
  refresh succeeds without hardware; drives added after the order are
  not in it either. [Inspect](accounts.md#ssh-inspection) such hosts
  over SSH.
- **Robot, every host at once:** Robot refused the catalog to the web
  service user (HTTP 401, 403 other than the rate limit, 404): the
  refreshes succeed without hardware for 6 hours before meshi asks
  again; refresh the hosts after that, or inspect them. A rate limit or
  another failure of the first fetch is kept for a minute (a refresh
  that hit the rate limit waits 5 minutes and runs again). Once meshi
  has the catalog, a failure for the moment keeps the catalog it has.
- **Robot, one product:** the catalog lists the product, but its
  description names no CPU, memory or disk. The refresh succeeds and
  says that the provider does not say what hardware it has.
- **Cloud:** facts come from the server type with every refresh; a host
  without them has not been refreshed yet (it is `Pending`).

### A reverse DNS entry does not show

- **Set in Robot's web interface.** meshi keeps a Robot account's
  entries for 10 minutes after it read them. Refresh the host once they
  have passed: the entry shows.
- **Set with `set-rdns` on Hetzner Cloud, and the message ends with
  `the provider does not show it yet`, or for a removal with `the
  provider still shows <name> for it: a refresh reads the entries
  again`.** Hetzner applies the change in an action, and it took
  longer than meshi waits (20 seconds), or it failed at Hetzner.
  Refresh the host a minute later; if the entry is still the old one,
  look at the server's actions in the Cloud Console.
- **Set with `set-rdns` on Robot, and the message ends with `the
  provider does not show it yet` (or `the provider still shows <name>
  for it` for a removal).** Robot accepted the change, and its
  list did not have it when meshi read it right after. meshi then drops
  the list it keeps: refresh the host to read it again, and check the
  entry in Robot if it is still the old one.
- **The refresh's message says `reading the reverse DNS failed`.** The
  entries shown are those read before; the message has the ISP's
  error. Refresh the host again: for a Robot account meshi asks Robot
  again at the first refresh a minute after the failure.
- **`PTR not read yet: refresh the host`.** The host was not refreshed
  since meshi reads reverse DNS (hosts that existed at the upgrade):
  refresh it. An archived host cannot be refreshed and shows no such
  line: restore it first.
- **No `PTR` line at all.** The account's provider lacks the `rdns`
  capability.

## Operations

### The API refuses an operation

| Answer | Cause | Fix |
|---|---|---|
| `409` `conflict`, `has an acquire-rescue request (...) that waits for its turn and has not started: withdraw it, then ask again` | A [move waits for its turn](hosts.md#one-move-after-another), and the host takes no other request meanwhile. | [Withdraw it](hosts.md#cancelling-an-operation), which leaves the server as it is, and ask again. |
| `409` `conflict`, `... restarted while it waited in the rescue system, and meshi moves it back there: cancel that, or wait for it` | meshi asked for a [move back](hosts.md#when-a-server-that-waits-restarts), and the request is one that does not take its place, as an `inspect`. | Wait some minutes, or [cancel the move](hosts.md#cancelling-an-operation): the server runs its old system then. |
| `409` `conflict`, `... is a new server, and meshi moves it to the rescue system by itself: cancel that, or wait for it` | The same with the move of a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself). | The same. Once you cancel it, the server is yours to decide about. |
| `409` `conflict`, an operation is not done yet | The host has an operation request that is not done (its `meshi.zhurko.de/operation` annotation is there), running or waiting. | Wait until the annotation is gone; `status.lastOperation` then shows the outcome. |
| `409` `conflict`, the host is claimed | A power operation on a host a cluster machine holds. | Make sure you mean it, then send `"force": true`. |
| `409` `conflict` for `hold` or `release`, `an operation is under way on ...: cancel it or wait for it` | Another operation of the host is asked for, waits or runs; the message names it and who asked for it. | Wait for it, or cancel it. |
| `409` `conflict` for `hold`, `... left ... alone on ...: it is in use` | The server is left alone already. | Nothing: whoever was first holds it. |
| `409` `conflict` for `hold`, `release` or a decision about the disks, `is claimed by ...: what is on it is the cluster's` | A cluster machine holds the host. `force` does not change that. | Nothing: a claimed host is the cluster's. One that somebody claimed with kubectl is [given back with kubectl](hosts.md#claimed-hosts). |
| `409` `conflict`, `... is being given back, and ...` | A claimed host is [to be given back](hosts.md#giving-a-claimed-host-back): nobody starts its server, and while meshi works on it, it takes no other operation. The message says how far it is. | Wait. Where it does not get through: [a claimed host is not given back](#a-claimed-host-is-not-given-back). |
| `409` `conflict` for a cancel, `the give-back of ... cannot be cancelled` | A part of the disks may be erased already. | Wait, or [give up](hosts.md#when-a-give-back-does-not-get-through). |
| `403` `forbidden` for a cancel, `hosts.force` | The host is claimed: what runs on it is the cluster's, and cancelling it needs `hosts.force` too, whatever the operation. | Ask an `admin` of the namespace. |
| `409` `conflict` for `release`, `is not held` | Nobody holds the host, or somebody released it a moment before; the message says who and when. | Nothing. |
| `409` `conflict`, `acquire-rescue never runs on a claimed host` | An `acquire-rescue` on a host a cluster machine holds: it would stop the machine. `force` does not change that. | None while the host is claimed. |
| `409` `conflict` for `acquire-rescue` or `install`, `... left ... alone on ...: it is in use. Release it first` | Somebody left the server alone, and an `acquire-rescue` restarts it, an `install` writes to its disks. `force` does not change that. | Ask whoever the message names. [Release the host](hosts.md#releasing-a-host) if the server may be restarted or installed. |
| `409` `conflict` on a change of an account's SSH key, `has acquire-rescue under way on <host>; wait for it or cancel it`, or `has install under way` | The rescue system of that host is armed with the key, or an install is to do that; an install also gives its public half to the new system. A move that waits for its turn does not cause this. | Wait for the operation, or cancel it and wait for its cleanup; then change the key. |
| `409` `conflict` on a change of an account's SSH key, `... wait in the rescue system (...), and they go on letting the old key in as root until they restart: send force: true to change the key all the same` | Servers of the account are in a rescue system that was started with the key that is to go. | Change it all the same (the UI sends `force` when you confirm), then restart or move the servers that the account's card names: only that ends the old key's way in ([another key while servers wait](accounts.md#another-key-while-servers-wait)). |
| `422` `invalid`, `acquisition.rescue.required: ...` | An account is to want its servers in the rescue system, or does, and lacks what that needs, or would after the change: acquisition, the SSH key, on Hetzner Cloud the trust in the first host key. The message says what. | Send what is missing in the same request, or turn the setting off first ([what it needs](accounts.md#servers-that-wait-in-the-rescue-system)). |
| `403` `forbidden` on a change of an account, with `hosts.install` | `acquisition.rescue.newServers` is to be turned on, and that says of disks that nobody has seen that they may be erased. | Ask somebody who may install in the namespace, or leave it out. |
| `422` `invalid`, `acquisition.rescue.newServers: needs acquisition.rescue.required: ...` | [New servers](accounts.md#new-servers-by-themselves) are moved to wait in the rescue system, and the account does not want its servers there. | Send `required: true` too. |
| `500` `internal`, `the MeshiAccount CRD in the cluster (...) is older than meshi and does not know spec.acquisition.rescue; ...`, or `... spec.acquisition.rescue.newServers; ...` | Helm does not upgrade CRDs. The cluster would drop the setting without a word, so meshi refuses it. | [Upgrade meshi's CRDs](install.md#crds-and-new-fields), then try again; or leave `acquisition.rescue` out. |
| `409` `conflict`, the account is paused | Paused accounts start no operations but `hold` and `release`. | Resume the account. |
| `409` `conflict`, the host is archived | Archived hosts start no operations. | Restore the host first. |
| `409` `conflict`, `is cleaning up after <action>; wait for it` | The host runs the cleanup of an operation of several steps that was cancelled (its request is gone). It takes no other request, and is not archived, until the cleanup ended. While one that failed or ran out of time cleans up, its request is still there, and the refusal is the one for a request that is not done yet. | Wait; `lastOperation` shows the cleanup's step and progress. |
| `409` `conflict` on a delete, `has <action> under way; cancel it ...` | An operation of several steps is under way on the host, or on a host of the account (archived ones too), or requested; its cleanup needs the host and the account's credentials. | Cancel it (Cancel on the host page) and wait for its cleanup, or wait for it to end; then delete. |
| `409` `conflict` on a cancel, `its cleanup cannot be cancelled` | The operation is cleaning up already. | Wait for the cleanup to end. |
| `409` `conflict` on a cancel, `is running and runs to its end` | An operation of one step that runs cannot be stopped. | Wait for it; `lastOperation` shows how it went. |
| `404` `not_found` on a cancel, `has no operation request <id>` | The operation ended meanwhile, or the ID is not the one in the host's annotation. | Read the host again; cancel the request it shows. |
| `409` `conflict`, the account `is not there; nothing can run its operations` | The host's account does not exist (a host created by hand, or one whose account is being deleted). | Delete the host. |
| `422` `invalid` for `inspect` or `acquire`, `... needs something to log in with: ...` | The account has no inspection settings, and the host has no login of its own; or the host's login uses the account's key, and the account has none. | [Set up SSH inspection](accounts.md#ssh-inspection), or give the server [a login of its own](hosts.md#a-server-with-a-login-of-its-own). |
| `422` `invalid`, `confirm: type the host's name to confirm (...)` | An `acquire-rescue` or an `install` without the host's name, or with another one. | Send the host's object name as `confirm` ([acquiring through the rescue system](hosts.md#acquiring-through-the-rescue-system)). |
| `422` `invalid`, `acquire-rescue needs the account's SSH key: ...`, or `install needs the account's SSH key: ...` | The account has no SSH key, or a password only. The rescue system is armed with a key. | Give the account a key; meshi can [make one](accounts.md#1-generate-a-key). It need not be on the server. |
| `422` `invalid`, `Hetzner Cloud reports no host key for its rescue system: turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)` | meshi cannot check that it talks to the rescue system of that server, and the account does not say that the first key counts. | Turn the box on, knowing the risk ([a rescue system's first host key](accounts.md#a-rescue-systems-first-host-key)): the host's **⋮** menu leads to it, for those who may write the account ([the UI](ui.md#editing-an-account)). Without the UI, set `acquisition.rescue.trustFirstHostKey: true`. It sends no password anywhere. |
| `422` `invalid`, `acquire-rescue needs an IPv4 address ...` | meshi reaches the rescue system at the IPv4 address only. | [Accept the host](hosts.md#accepting-a-host). |
| `409` `conflict` for `acquire-rescue` or `install`, `does not list the server of ...` | The host is `Missing`. | [Hosts are Missing](#hosts-are-missing). |
| `409` `conflict` for `acquire-rescue`, `the disks of ... may be half-written by an install, and acquire-rescue would start the server from them: install again, or release it first` | The host is held for an install that failed once its installer may have written. `acquire-rescue` ends by starting the server from its disks. `force` does not change that. | [Install again](hosts.md#installing-again), or [release the host](hosts.md#releasing-a-host) once the server may start from what is on its disks. |
| `409` `conflict` for `install`, `... is Pending: acquire or accept it first`, or `... is Pending: its details are not read yet: refresh it first` | meshi does not know enough of the server yet. | Acquire or [accept](hosts.md#accepting-a-host) the host; refresh it. |
| `409` `conflict` for `install`, `has data, and nobody decided what happens to it` | Something is on the server's disks, and the request names no decision. In the UI: the disks looked empty when the dialog opened, and a look since found something. | [Decide about the disks](hosts.md#what-happens-to-a-servers-disks), then send the decision's hash as `decision`; the UI does. |
| `409` `conflict` for `install`, `an install wrote to the disks of ... since meshi last looked at them: look again, or decide without a look`; or for `release` with `disks=free`, `...: look at it first, or release it with disks=ask` | The disks looked empty before an install wrote to them, and nobody has looked at them since. Nobody knows what is there now. | Ask for `inspect`, or [look through the rescue system](hosts.md#looking-again-and-through-the-rescue-system). For an install you may also [decide without a look](hosts.md#deciding-without-a-look). |
| `409` `conflict` for `install`, `... decided about ...: install with that decision`, or `decided something else about ...` | The request names no decision, or another one than the one stored now: somebody decided again, in the UI while the dialog was open. | Read the decision (`GET .../disks`) and send its hash. In the UI, **Look again** shows the decision that holds now. |
| `409` `conflict` for `install`, `the decision about the disks of ... was taken back: decide again`, `the decision is older than 30 days`, or `the disks changed since ... decided` | The decision is gone, ran out, or a later look found what it does not cover ([when a decision holds](hosts.md#when-a-decision-holds)). | Look at the disks, decide again, and ask with the new hash. |
| `409` `conflict`, `an installation is under way on ...: cancel it first` | An install of the host runs, or took the decision; neither the decision nor another install changes now. | Wait for the install, or cancel it and wait for its cleanup. |
| `422` `invalid` for `install`, `params.profile: ...` | The profile is not there, or meshi cannot install it on this server: its system, its architecture (`the profile published/debian-13 is for amd64, and ax41-05 is arm64`), or what ump's installer takes ([whether a profile can be installed](profiles.md#whether-a-profile-can-be-installed)). | Choose another profile, or fix your own. The UI's dialog greys out what meshi cannot install, with the reason. |
| `422` `invalid` for `install`, `params.profile: ... cannot be put into existing partitions yet: choose disk by disk` | The decision keeps the data and replaces the system alone, and that system cannot do it. | Choose an [Ubuntu or Debian](hosts.md#which-systems-can), or decide disk by disk. |
| `422` `invalid`, `... a server whose data is kept is not for others` | A decision that keeps the server's data was to free it (`free`), or a release was to (`disks=free`) while there is one. | Leave `free` off, or release with `disks=ask`. To give the server away, take the decision back first, once nobody needs the data any more. |
| `409` `conflict` for `accept`, `needs no accept: ...` | The host does not wait for an acquisition, and none failed or ruled it out; the message says why (the account's acquisition is off, it is acquired, somebody accepted it). | Nothing: the acquisition does not keep the host from being `Available`. |
| `422` `invalid` for another action | The account's provider lacks the capability (`power` for the power actions, `describe` for `refresh`, `rescue` and `power` for `acquire-rescue`, `rdns` for `set-rdns`); `status.capabilities` of the account lists what it has. | None within meshi; the provider cannot do it. |
| `422` `invalid` with `params...` | Parameters the action does not take or refuses, or a `set-rdns` `ip` that is not one of the host's public addresses; an `accept` without a `note`, or with one longer than 256 bytes; a `hold` with such a `note`. | Send the parameters the action takes ([setting an entry](hosts.md#setting-an-entry), [accepting a host](hosts.md#accepting-a-host), [held hosts](hosts.md#held-hosts-and-release)). |
| `403` `forbidden` | The request was made with the viewer token. | Use the admin token. |

### An operation stays Pending

The API answers a request with the operation as `Pending`. The request
itself is the host's `meshi.zhurko.de/operation` annotation, until the
host controller has run it; `status.lastOperation` shows it once the
controller has taken it up (until then it may still show the previous
operation):

```console
$ kubectl -n default get mhost robot-main-2345678 \
    -o jsonpath='{.metadata.annotations.meshi\.zhurko\.de/operation}{"\n"}{.status.lastOperation.state}: {.status.lastOperation.message}{"\n"}'
```

- **The account is paused:** `lastOperation` is `Pending` with the
  message `account robot-main is paused: the operation waits until it
  is resumed`; the request runs when the account is resumed.
- **A rate limit:** `lastOperation` is `Pending` with a message such as
  `refresh hit the provider's rate limit (...): the operation runs
  again in 5m0s`; it runs again by itself ([rate limits](#rate-limits)).
- **Others are ahead of it:** at most `--max-concurrent-operations`
  (4) operation steps run at once, and at most two ISP calls per
  account. A bulk action on many hosts takes its time. An operation of
  several steps holds a worker only while one of its steps runs.
- **It is a move that waits for its turn:** `lastOperation` is an
  `acquire-rescue` with a message such as `2 moves of the account are
  before it: meshi moves at most 3 servers of an account at a time, now
  ax41-01, ax41-02 and ax41-07`, or `it is the next move of the account: 1
  move an hour, as Robot allows 200 requests an hour and listing 40 servers
  takes 164 of them; the next starts at 14:05 UTC at the earliest`. Moves start
  one after another ([hosts](hosts.md#one-move-after-another)). When the
  account's syncs leave room for few moves, set a longer `syncInterval`
  ([how many](accounts.md#how-many-moves-an-hour)): the moves that wait
  go by it within a minute. Where they leave room for none, no move starts
  before that: `no move starts, as Robot allows 200 requests an hour and
  listing 48 servers takes 196 of them; set a longer syncInterval`. A move of a [new
  server](hosts.md#a-new-server-that-meshi-moves-there-by-itself) that meshi asked for waits
  behind all others, and for an hour after one that failed: `the last move of a new server
  did not go through, and meshi moves the next one at 14:05 UTC at the earliest`.
- **A cleanup runs:** after an operation of several steps that was
  cancelled or failed, a request written with kubectl waits in the
  annotation until the cleanup ended; `lastOperation` shows the cleanup
  meanwhile.
- **No host controller runs:** meshi is down or has no leader. Check
  `kubectl -n meshi-system get pods,lease` and the log. Requests wait in
  their annotations and run when meshi is back.

To withdraw a request that has not run yet, see
[hosts](hosts.md#cancelling-an-operation). For moves that wait for their turn,
select the hosts on the hosts page and press **Withdraw moves…**. A server that
meshi was to [move back after a restart](hosts.md#when-a-server-that-waits-restarts)
runs its old system then, and a new one its fresh system.

### An operation failed

`status.lastOperation.message` holds the error. Common ones:

| Message contains | Cause | Fix |
|---|---|---|
| `the operation request cannot be run: operation request: unknown action "restart" (known: refresh, inspect, acquire, acquire-rescue, accept, power-on, power-off, power-off-hard, reboot, reset, set-rdns, install, hold, release)` | An annotation written by hand with a wrong action, a missing `id` (`id is empty`) or JSON that does not parse. The annotation is removed. | Write the request again ([hosts](hosts.md#with-kubectl-annotate)). |
| `the operation request cannot be run: operation request: params.name: ...` | A request by annotation with `params` the action does not take, without one it requires, or with a value it refuses (a name that is no host name). | Write the request again with the parameters [the action takes](hosts.md#setting-an-entry). |
| `192.0.2.99 is not one of the host's public addresses (...)` | A `set-rdns` by annotation for an address of another server. | Use one of the addresses the message lists, or one of the host's IPv6 prefix. |
| `setting the reverse DNS of ... failed: hetzner-cloud: insufficient permissions ...` | The Hetzner Cloud project token has Read permission only. | Use a Read & Write token ([accounts](accounts.md#create-an-api-token)), or set the entry in the Cloud Console. |
| `the host is claimed by MeshiMachine default/...: a power action on it needs force` | A power action requested by annotation on a claimed host, without `"force": true`. | Make sure you mean it, then request it again with `force`. |
| `cancelled: the request was removed before the operation ran` | Someone cancelled the request, or removed its annotation, while it waited (a paused account, a rate limit). | Ask again if it is still needed. |
| `cancelled: the request was removed while <action> ran`, `cancelled: the request was replaced by request <id> while <action> ran` | An operation of several steps was cancelled, or another request was written over it. It stopped after its step and cleaned up. | Ask again if it is still needed; a request written over it runs after the cleanup. |
| `archived: the host was archived while <action> ran` | The host was archived with kubectl while an operation of several steps ran; it only cleaned up. | Restore the host and ask again if it is still needed. |
| `interrupted: meshi stopped during <step> of <action>, after it may have reached the ISP` | meshi stopped during a step of an operation of several steps that is neither safe to repeat nor can check whether it went through, or whose check could not tell (`..., and its check cannot tell whether it went through`). It cleaned up. | Look at the server; ask again if needed. |
| `<step> of <action> did not finish within <limit>`, `<action> did not finish within <deadline>` | A step of an operation of several steps, or the whole operation, ran over its limit. It cleaned up. `...: the ISP takes no more requests for now, for its rate limit` stands behind it where the operation waited for that in the end. | Check the server at the ISP, then retry. After the rate limit, look at [what uses it up](#rate-limits) first. |
| `<step> of <action> failed: ...` | A step of an operation of several steps failed; the rest of the message is the error. It cleaned up. | Fix the cause, then retry. |
| ends in `; cleanup: done` | An operation of several steps ended without success, and its cleanup undid what its steps had started. | Act on the first part of the message. |
| ends in `; cleanup did not finish at <step> (<why>): <what it leaves>; see troubleshooting` | The cleanup could not finish: a step failed until the cleanup's 30 minutes ran out, the account was deleted (`meshiaccount ... does not exist`), or its check could not tell. The message says what it leaves behind on the server or at the ISP. | Undo what it names by hand, at the ISP or on the server, then ask again if needed. For an `acquire-rescue`: [a host left in the rescue system](#a-host-left-in-the-rescue-system). |
| `the host is archived: meshi runs no operations on archived hosts; restore it first` | A request by annotation on an archived host. | Restore the host first ([archiving a host](hosts.md#archiving-a-host)). |
| `interrupted: meshi stopped or lost its connection to the API server while the reboot ran, after it may have reached the provider; ...` | meshi stopped (an upgrade, a new leader, a crash) or could not record the outcome while a `reboot` or `reset` ran. meshi does not send these twice. | Look at the server; ask again if it did not reboot. |
| `interrupted: the request was removed while the operation ran and meshi was stopped; how it went is unknown` | The annotation was removed while meshi was down during an operation. | Look at the server; ask again if needed. |
| `authentication failed` | The account's credentials stopped working. | The account's `Ready` and `Synced` turn `False` at its next sync; see [bad credentials](#bad-credentials-http-401). |
| `power-off of server 100001 failed: hetzner-cloud: ...` with Hetzner's permission error | The Hetzner Cloud project token has Read permission only. | Use a Read & Write token ([accounts](accounts.md#create-an-api-token)), or accept that this account is inventory only. |
| `the server is locked by another action; try again later` | Hetzner Cloud is running another action on the server (a backup, an action from the Console). | Retry when it is done. |
| `a manual reset is already in progress` | Robot: a reset that a technician carries out is pending for the server. | Wait for it; see the server in Robot. |
| `the reset failed at Hetzner; try again or contact support` | Robot could not reset the server. | Retry; if it fails again, Hetzner's support. |
| `the hetzner-robot provider cannot switch the power of servers`, `the ... provider does not manage reverse DNS (capability rdns)` | The account's provider lacks the capability (requested by annotation; the API refuses such a request). | None within meshi. |
| `the provider of account robot-main cannot be built: ...` | The account is not `Ready`. | See [Ready is False](#ready-is-false). |
| `meshiaccount default/robot-main does not exist` | The host names an account that is not there: a host created by hand, or one whose account is being deleted. | Delete the host. |
| `the operation did not finish within 10m0s` | An operation of one step took longer than 10 minutes (an ISP that did not answer, an action that never completed). | Check the server at the ISP, then retry. |
| An inspection error | See [inspections](#inspections). | |
| `the server does not hold the account's key SHA256:...` | An `acquire` or an `inspect` with a key the server refused. | [Hosts stay Pending](#hosts-stay-pending). |
| `the server does not take the private key of this host's login ...`, `the Secret ...-login ...` | A login of the server's own that does not work. | [The login of one server does not work](#the-login-of-one-server-does-not-work). |
| `the host needs no accept: ...` | An `accept` by annotation on a host that does not wait for an acquisition. | Nothing. |
| `... of acquire-rescue failed: ...` | An acquisition through the rescue system failed. | The table below. |
| `... of install failed: ...` | An install failed. | [An install failed](#an-install-failed). |
| `the MeshiHost CRD in the cluster (...) is older than meshi and does not know spec.hold; upgrade meshi's CRDs ...` | A `hold`, and the cluster's CRDs are older than meshi. The host is not held. | Apply the CRDs of meshi's version ([upgrade](install.md#crds-and-new-fields)), then leave the server alone again. |
| `... left ... alone on ...: it is in use` | A `hold` by annotation on a host that is held already. | Nothing. |
| `... is claimed by ..., and machine:... asked for the install: ...`, or `... is not claimed: an install that machine:... asks for runs only on the host that it claimed` | An `install` by annotation in the name of a machine that does not have the host. | Compare `requestedBy` with `spec.consumerRef`: [installing a claimed host](hosts.md#installing-a-claimed-host). |
| `meshi installs nothing but Talos for a cluster` | The same with a profile of another system. | Name a profile of Talos. |
| `... is claimed by ...: what is on it is the cluster's` | A `hold` or a `release` by annotation on a claimed host. Neither the host nor the decision about its disks changed, unless the claim came while a `release` was under way: what that had written by then stays, which is the decision about the disks, or that nobody holds the host any more. The host's condition `DisksFree` says what holds for its disks. | Nothing: a claimed host is the cluster's. One that you claimed with kubectl you [give back with kubectl](hosts.md#claimed-hosts). Nobody holds it then, so it needs no `release`: decide about its disks, if you had asked for one to free them. |
| `skipped: ...` (the operation `Succeeded`) | meshi asked for an `acquire` by itself, and the host was claimed, left alone, put into maintenance or otherwise no longer due before it ran; or it asked for an `inspect` by itself, and the host was left alone before it ran, or a sync found that its server was there before the account's acquisition. meshi did not log in. | Nothing; ask for the `acquire` or the `inspect` if you want it all the same. |

An `acquire-rescue` names the step that failed, why, and how its cleanup
went, such as `arm-rescue of acquire-rescue failed: a rescue system is
armed already; ...; cleanup: done`. A `check` that fails has changed
nothing, and until `shut-down` the server runs on untouched. What the messages
mean:

| Message contains | Cause | Fix |
|---|---|---|
| `a rescue system is armed already; meshi leaves it: ...` | Somebody armed the server's rescue system, at the ISP or with a tool, and has not restarted the server yet. meshi did not touch it, nor the server. | Ask whoever armed it; or disarm it at the ISP, then ask again. |
| `... was asked to shut down, and still ran 15 minutes later. ...` | meshi pressed the ISP's power button for the server, and 15 minutes later it is still on. Its system does not listen to the button, or something there takes longer to stop. A Linux needs `systemd-logind` or `acpid` for the button, with `HandlePowerKey=poweroff`, which is the default; a desktop, a script or a hypervisor may have changed that. The server was not reset. While meshi still watches it, until 30 minutes after the press, the message has `It may still go down: meshi watches it until 14:32 UTC and starts it again if it does`. | [A server that does not shut down](#a-server-that-does-not-shut-down). |
| `... was asked to shut down, but the provider did not say that it took the request to shut down (...): it still ran 15 minutes later. ...`, or `...: it answered nothing 15 minutes later, and ...` | The ISP answered the button with an error of its own, which stands in the brackets, twice where the server was still on. Most likely the server never got the request. It was not reset. | Ask again once the ISP works. Or shut the server down yourself, and ask again: a server that is off is started. |
| `whether the rescue system is armed still could not be read: ...` | meshi asks the ISP that right before it shuts the server down, or starts it, and got no answer. A server that was shut down by then starts from its disks again. | Ask again. |
| `... was asked to shut down, and answered nothing 15 minutes later, and the provider did not say whether it was off. ...`, or `..., and whether it was off is not known (...)` | The server went silent, and the ISP did not tell its power. It may be off, or still write. | See at the ISP whether it is on. When it is off, ask again: it is started then. |
| `the provider does not say whether ... is on, so meshi cannot see whether its system shuts down: nothing was armed, and the server runs on. ...` | Some Robot servers do not tell their power. | [A server that does not shut down](#a-server-that-does-not-shut-down). |
| `asking the server to shut down failed: ...` | The ISP refused to press the button; the error says why. The server runs on. | Fix what it names, then ask again. |
| `the server is off, and starting it into the rescue system failed: ...` | The ISP refused to switch the server on. The cleanup starts it from its disks, and asks again until the ISP takes it. | Nothing when the message ends in `its own system runs again`; else look at the server at the ISP. |
| `the account's Hetzner Cloud token has Read permission only: ...` | The token may not arm a rescue system. | Use a Read & Write token ([accounts](accounts.md#create-an-api-token)). |
| `the rescue system did not let meshi in within 15m0s of the server's start: ...`, or `... of the server's reset: ...` | The server did not come up in the rescue system, or meshi cannot reach it. The end of the message says what meshi met last. `connection refused` or `i/o timeout`: the server hangs before it boots (a RAID controller or the firmware waits for a key), does not boot from the network first, or a firewall keeps meshi out (Robot's firewall and a Cloud Firewall hold in the rescue system too). Something about the host key, or `the server refused the login`: whoever answers is not the rescue system the ISP armed, and meshi could not tell what it is. It most likely is a system on the server's disks, so meshi [does not reset it](#a-server-that-started-its-own-system). `the server was shut down for that reset, which may not have gone out`: an install that keeps the data shut the server down, and nothing has answered there since. | Look at the server's console (a KVM console at Hetzner Robot, the Console at Hetzner Cloud). Check the order in which the firmware boots, and let meshi's addresses reach port 22. |
| `... started from its own disks again, not into the rescue system: ... Nothing was written or changed there, and it runs on. ...` | The ISP armed the rescue system and started or reset the server, and the server's own system answers: its firmware starts from the disks before the network, or somebody disarmed the rescue system before the restart. meshi knows that system by its host key, or it says itself that it runs from a disk. meshi waits a minute and a half after the reset, looks twice, and sends the server nothing more: no reset, no shutdown. The rescue system is disarmed. A server that was off before is on now, and [the message says so](#a-server-that-started-its-own-system). | Look at the server's console. Put booting from the network first in the server's firmware, and see that nobody else works on the server; then ask again. |
| the same with `, or the reset did not restart it` | The server was on before the reset, and its own system answers after it: it started from its disks, or it did not restart at all. | See on the server how long it has been up (`uptime`). Where it did not restart, reset it at the ISP by hand; at Hetzner Robot, ask for a manual reset when the hardware reset does nothing. Where it did, do as above. |
| `after its start the server runs another system than the provider's rescue system`, or `after its reset ...` | The server showed the host key of its own system as well, and answered nothing any more when meshi looked again. | As above. |
| `the server started from its own disks again, not into the rescue system, and nothing was changed there` at the end of a message | The same, and the operation ended for another reason, such as a cancel. | As above, before you ask again. |
| `reading the power of server ... failed: ...` | The ISP did not say whether the server is on. In `check`, nothing was changed. A Robot server without a reset option fails like this every time (`RESET_NOT_AVAILABLE`). | Ask again. For a server without a reset option: order or enable the reset at the ISP; or put meshi's key on the server's own system and ask for `acquire`; or [accept the host](hosts.md#accepting-a-host). |
| `the provider took the reset of server ... back to its disks, and the rescue system still answers after 5m0s` | The ISP took the reset, and the server did not restart. The cleanup resets it again. | Nothing when the message ends in `; cleanup: done`. When the cleanup did not finish: [a host left in the rescue system](#a-host-left-in-the-rescue-system). |
| `the provider took the switch-off of server ..., and its power still reads ... after 5m0s` | The same for a server that was off before: it is still on. The cleanup switches it off again. | As above. |
| `the provider did not say whether it took the reset of server ... back to its disks, and the server does not show which system it runs: ...` | The ISP did not answer the reset, or meshi stopped at that moment, and the server answers nothing since, or with a host key meshi does not know. meshi does not reset it a second time, as it may run its own system by now. The cleanup looks at it until its 30 minutes ran out. | Nothing when the message ends in `; cleanup: done`. When the cleanup did not finish: [a host left in the rescue system](#a-host-left-in-the-rescue-system). |
| `the account's key changed during the operation` | Somebody changed the key in the account's Secret with kubectl, or gave the account another one. The rescue system lets only the key in that it was armed with. | Ask again: the next one uses the new key. |
| `meshi stopped while it armed the rescue system, and does not arm it a second time: ask for the operation again` | meshi restarted at that moment and cannot tell whether the ISP took the request. The cleanup disarmed the rescue system; the server was not restarted. | Ask again. |
| `logging in to the rescue system: ...`, or an error of the acquisition script | The rescue system let meshi in before, and no longer did, or the commands failed there. | Ask again; if it repeats, log in to the rescue system yourself and see what it says. |
| `whether the server runs the rescue system or its own cannot be told, so meshi read nothing there` | meshi was updated while the operation ran, and the version before did not ask the system that let it in what it runs from. The new one asked, and got no answer. | Ask again. Where the message ends in `it runs a system that meshi does not know, ...`, [look at the server](#a-server-that-started-its-own-system) first. |
| `the server's answer describes more hardware than meshi keeps while an operation runs (...)` | What the server says it has does not fit into the operation's record (64 KiB). | Put meshi's key on the server's own system and ask for `acquire`, which takes 256 KiB; or [accept the host](hosts.md#accepting-a-host). |
| `account robot-main does not list server 2345678` | A request by annotation on a host that is `Missing`. | [Hosts are Missing](#hosts-are-missing). |

A refused request changes nothing at the server. A request meshi ran
until a timeout, or an interrupted one, may have reached the ISP: look
at the server before you repeat a power operation. A rate limit does
not fail an operation; it waits ([an operation stays
Pending](#an-operation-stays-pending)).

#### A server that does not shut down

An `acquire-rescue` [shuts the old system down
first](hosts.md#the-old-system-shuts-down-first), and does not cut off one that
runs on. The end of the message says how the server was left:

| The message says | What holds |
|---|---|
| `the server did not go off, and runs on: meshi does not watch it any more, ...` | meshi watched it until 30 minutes after it pressed the button. Its system runs as before, or hangs as it stops: look whether it still does its work. Nobody starts it again when it goes off now: whoever shuts it down starts it as well, or asks for the `acquire-rescue` again. |
| `the server went off, and its own system runs again` | It went off late, and meshi started it from its disks. |
| `the server was started from its disks, and does not answer yet` | meshi started it, the ISP says that it is on, and nothing answered for 5 minutes. It may have no system of its own, or check its disks first. |
| `the server is off: switch it on, or try again` | The ISP says that it is off: it did not take the start, or the server went off again. |
| `the server may be off: look at it at its provider, and switch it on there if it is` | It answers nothing, and the ISP does not say whether it is on. meshi may have shut it down, and does not start it then: the start is a press of the same button, and would shut down a system that still runs. Look at the ISP's console. Where it is off, switch it on: at Hetzner Robot a reset does nothing to a server that is off, also where the ISP took it. |
| `the server is on and answers nothing, and its own system may run there, so meshi does not reset it: look at it at its provider, and reset it there if nothing runs` | The ISP says that it is on, and nothing answered after its start; where meshi pressed the power button after that, it took no notice either. Look at the ISP's console. Its own system may run behind a firewall: its firmware started the disks in place of the rescue system, or somebody restarted the server since. |

To move it all the same:

1. Log in to the server and shut it down there (`systemctl poweroff`). See at the
   ISP that it is off.
2. Ask for the `acquire-rescue` again. A server that is off is started, and
   nothing is pressed. It is switched off again at the end where it does not
   stay in the rescue system.
3. Where nobody can log in, allow the reset: tick the box about it in the
   dialog, or send `"hard": "true"`. What the system has not written yet is
   lost, as after a power cut.

#### A server that started its own system

Where the server started its own system in place of the rescue system,
the cleanup leaves it as it runs: somebody may work with that system
again, and its disks are in use. A server that was off before is on then.
The end of the message says so, after `; cleanup: done`, for an
`acquire-rescue` as for an `install`:

| The message says | What to do |
|---|---|
| `the server was off before, and its system still runs: meshi does not cut its power; log in there and shut it down` | As it says, or leave it on. |
| `the server was off before, and is still on: its system may run, so meshi does not cut its power; look at it, and switch it off at its provider unless its system runs` | meshi could not tell which system runs: it knows no host key of the server, and the system does not let the account's key in, which the rescue system does; or the server took no connection as far as a host key. Look at the provider's console. Where the server's own system runs, log in there and shut it down. Else switch it off (`power-off-hard`). |
| `it runs a system that meshi does not know, which may be the provider's rescue system: look at it, and reset it if it is` | For 5 minutes the server showed no system that meshi knows, and did not let the account's key in, which the rescue system does. Or it refused the connections, or took them and showed no host key, also where the rescue system had let meshi in before: the server may have restarted since; or meshi had no way there. Or somebody restarted it at the provider after meshi had asked its system to shut down, while the rescue system was armed, and what runs since does not let the account's key in. Or meshi took what answers for the rescue system, and it runs on 5 minutes after the reset. meshi sends it nothing more. Look at the provider's console. Where the rescue system runs, a `reset` starts the server from its disks again. Where a system of the server's own runs, it is another one than meshi knows: somebody installed it since, or a second one is on the disks. |
| `the server is on and answers nothing, and its own system may run there, so meshi does not reset it: ...` | The server's own system answered after the reset, and nothing did for 5 minutes since. The provider says that the server is on. Look at its console. |
| `the server is off: switch it on, or try again` | The same, and the provider says that it is off. |
| `the server may be shut down: look at it at its provider, and reset it there if nothing runs` | The same, and the provider does not say whether it is on. Look at its console. |

### An install failed

An `install` names the step that failed, why, and how its cleanup went,
as `acquire-rescue` does, or says in a sentence how it ended. On the
host's page the strip says the same, and offers the next step
([installing a system from the UI](hosts.md#installing-a-system-from-the-ui)).
What matters first is whether writing had begun ([how it
ends](hosts.md#how-it-ends)): before `take-decision` nothing was
written and the server runs its old system again, or [stays in the rescue
system](hosts.md#an-install-on-a-server-that-waits) where it waited; after
the installer
began, the server waits in ump's rescue system and the host stays held.
The strip draws that line before *installing*.

**Refused before it starts.** The API answers `409` or `422`, and
nothing happens to the server; [the API refuses an
operation](#the-api-refuses-an-operation) has the answers and what to
do. In the UI the dialog stays open with the API's sentence, such as
`anna decided something else about ax41-05 2 minutes ago` or `bob left
ax41-05 alone on 17 Dec: it is in use. Release it first`, and **Look
again** goes back to the disks, where the decision that holds now
shows. A profile meshi cannot install is greyed out in the dialog, with
the reason. Changing the decision, or taking it back, while an install
that took it runs is refused too: `an installation is under way on
ax41-05: cancel it first`. Wait for the install, or cancel it.

**Before writing: nothing was lost.** These end the install with
nothing written. Its cleanup undoes what the install began: it disarms
the rescue system, starts the old system again (or switches the server
off again, if it was off), and puts the hold back as it was. The
decision stays. A server that waited in the rescue system stays in it, or in
ump's rescue system, and the end of the message says which: `the server still
waits in the rescue system`, or `the server was left in ump's rescue system,
and not started from its disks`. What starts the old system in this table
starts none there.

| The message says | Cause | Fix |
|---|---|---|
| `Nothing was written and ax41-05 was not restarted. Since anna decided: ...` | The look before the restart found something the decision does not cover. | Look at the server, [decide again](hosts.md#what-happens-to-a-servers-disks) (**Look at it and decide again** in the UI), and ask again. |
| `Nothing was written. ax41-05 starts its old system again. Since anna decided: ...` | The look in ump's rescue system found something the decision does not cover: something new, a disk replaced, another machine, or a disk layout of the profile that does not fit the disks. Of a server that was off the message says that it is switched off again; where the data is to stay, `... was off before, and is switched off again unless its system runs by then`, and its end says so [where it stays on](#the-server-did-not-shut-down). | As above. A layout that does not fit needs another profile. |
| `the claim of machine:... on ... ended during the install` | The install was for a cluster, and `spec.consumerRef` was removed or names another machine now. The message says whether something was written. | Where nothing was, nothing. Else the host is held: release it once nobody claims it, and decide about its disks. |
| `Nothing was written. ... The install leaves a disk alone that does not look empty: ...` | An install for a cluster, whose decision leaves a disk alone. Something is there, or nobody can tell. | Look what it is. Once the claim is gone, decide about that disk as well, or take it out. |
| `Nothing was written. ... The decision erases ..., which is not the server's own disk: a cluster takes no volume of the provider` | An install for a cluster, whose decision chose a volume of the provider. | Once the claim is gone, decide again without the volume; then the machine can ask again. |
| `the MeshiHostDisks CRD in the cluster (...) is older than meshi and does not know status.claimed; ...`, or `recording which disks the cluster takes failed: ...` | meshi could not write down what the cluster takes, so the install wrote nothing. | Apply the CRDs of meshi's version ([upgrade](install.md#crds-and-new-fields)), or mend what the message says; then ask again with a new ID. |
| `only the account's rule for new servers decided about ..., and that holds for an install only while the server waits in the rescue system: decide about its disks`, on a claimed host `... once the claim is gone` | The server is not in the rescue system yet, or not any more: somebody may use its own system. The rule says nothing of that, also where a cluster's machine asked for the install before. On a claimed host it may also be that nothing answers on the server at the moment. | Look at the disks and [decide](hosts.md#what-happens-to-a-servers-disks) yourself, then ask again; or wait until meshi has moved it there. On a claimed host the machine can ask again once the rescue system answers; once the server's own system runs, somebody decides after the claim. |
| `Nothing was written and ax41-05 was not restarted. It is not in the rescue system any more: it runs a system that meshi did not see before. Look at it, then install again` | The server waited in the rescue system, and answers with a host key that meshi does not know: somebody started another system, or another machine has the address. meshi restarts nothing that somebody may use. | Look at its console at the ISP. When you ask again, the install restarts the server into the rescue system, as on any other server. |
| `Nothing was written and ax41-05 was not restarted. The rescue system does not answer: a system runs there that takes no SSH connection, and nobody knows which. Look at it, then install again` | For 2 minutes the server refused the connections to its SSH port, or took them and showed no host key. So it is on, and what runs there is very likely not the rescue system: somebody may have started another one, whose SSH is off or on another port. | The same. |
| `meshi could not look at the server in the rescue system that it waits in: ...; the server was not restarted` | For 2 minutes meshi had no network, or could not read the account's key. The server waits on. | Mend what the message says, then ask again. |
| `the rescue system that the server waits in answers one time and not the next (...); nothing was written` | The rescue system let meshi in for one step and not for the next, three times over. The server waits on. | Look at the network between meshi and the server. Or ask for an `acquire-rescue` with `then=wait`, which gives it a fresh rescue system, and install then. |
| `an install wrote to the disks of ... since meshi last looked at them: look again, or decide without a look` | The same as [the refusal of the API](#the-api-refuses-an-operation). An install that was asked for with an annotation ends so. | Look at the server, or decide without a look, and ask again. |
| `... has data, and nobody decided what happens to it`, `... decided something else about ...`, `the decision about the disks of ... was taken back: nothing was written` | The decision changed, was taken back or ran out between the request and the first write, or a server that looked empty does not any more. | Look at the server, decide, and ask again with the new decision's hash. |
| `the installer in ump's storage is too old for this: ...` | The storage (`--ump-storage`) has an installer that cannot do what this install needs, or no `install/capabilities.json`. The end of the message says what is missing: `keep-plan` for an install that [keeps the data](hosts.md#keeping-the-data), `talos` for [Talos](hosts.md#talos). Nothing was changed. | Publish [an installer that is new enough](profiles.md#the-storage) in your storage, or use ump's own. |
| `... in the rescue system, and an install that keeps its data cannot start there: ...`, or `... is in a rescue system, and nobody knows whether its old system was shut down cleanly: ...` | The old system may not have written out all its data before the server was moved there, or somebody started a rescue system at the ISP, or the rescue system is not ready. The message says which. | [Start it from its disks, and install once its system runs](hosts.md#keep-on-waiting). |
| `Nothing was written and ... was not restarted. Its disks are in use in the rescue system that it waits in: ...` | The install was to keep the data, and something there may write to the server's disks: somebody mounted a volume, or runs a repair or a copy, or an array rebuilds. The message says what and where. The server waits on. | Unmount or stop it there, or let it finish, then install again. A file system that `is still in use, although it is mounted nowhere` was unmounted while a program used it, or is mounted in a container: stop that program, or start the server from its disks. |
| `Nothing was written and ... was not restarted. Meshi could not tell whether its disks are in use in the rescue system that it waits in: ...` | The rescue system did not answer that question in full. | Look at the rest of the message, and at the server; then ask again. |
| `Nothing was written and ... was not restarted. Its old system did not unmount ... cleanly before it was moved to the rescue system: ...`, or `Nothing was written. ... stays in ump's rescue system. Its old system did not shut down cleanly before it was moved to the rescue system (...): ...`, or the same at the end of another message | The ISP said that the server was off, but the old system had not written out all of its data: the power may have been cut while it shut down. | Start the server from its disks, so that the old system repairs its file systems, then install again. |
| `Nothing was written and ... was not restarted. Nothing has answered for 2 minutes in the rescue system that it was in. ...` | The install was to keep the data. meshi resets no server that it does not see, as its own system may run by now. | Look at the server at its ISP. Install again once the rescue system answers, or start the server from its disks and install then. If the message says that the server is not to start from its disks, an earlier install left them half-written: switch it off, then install again. |
| `Nothing was written and ... was not restarted. It is off: the rescue system went with its power, and nobody knows what ran there before. ...` | The server waited in the rescue system, and somebody or something switched it off. | If its old system did not run since the move, install again: a server that is off needs no shutdown. Else switch it on, and install once its system runs. |
| `Nothing was written and ... was not restarted. It does not wait ready any more: ...` | The rescue system does not let meshi in any more, for example as the account has another key by now. | [Make it ready again](hosts.md#when-a-server-that-waits-is-moved-again), then install; or start it from its disks, and install then. |
| `... Warning: ... was not unmounted cleanly ...` | A file system had not been unmounted cleanly when the install came to it: the old root, or one that stays. The install went on, as nothing else spoke against it. A file system that stays is repaired from its journal when it is mounted next. | Look whether the data on it is all right. |
| `... did not shut down. Nothing was written, and it was not reset. ...`, `... lets nobody in, so it cannot be shut down cleanly: ...`, `... could not be shut down: ...` | The install was to keep the data, and the server could not be shut down first. | [The server did not shut down](#the-server-did-not-shut-down). |
| `Nothing was written and ... was not restarted. Its disks could not be looked at before the shutdown: ...` | The install was to keep the data, and the look at the running system failed. With `... could not be read, so meshi could not tell whether the server's answer holds it`, meshi did not log in: the Secret with the account's password, or with that of the [server's own login](hosts.md#a-server-with-a-login-of-its-own), is gone or cannot be used. | Mend what the message says ([not looked at](#not-looked-at); for a Secret, correct the account's, or set the server's login again), then ask again. |
| `ump's storage could not be read 3 times: ...` | meshi could not reach the storage. Nothing was changed. | Check meshi's way to the storage ([the published profiles do not show](#the-published-profiles-do-not-show)), then ask again. |
| `the storage has no Talos 1.15 for amd64: ...` | ump's storage lacks this version of [Talos](profiles.md#talos) for the server's architecture. A newer installer is no help. Nothing was changed. | Publish the file that the message names in your storage, with ump's image of that version, or use ump's own storage. |
| `the machine configuration of this install is not there: ask for the install again, with the file`, or `... is not there any more: ...` | An install of [Talos](hosts.md#talos) reads the file in each step until its installer is done. Somebody deleted its Secret, meshi stopped between the request and the file, or the request was made with kubectl without a Secret for its ID. The message says whether the server was restarted. | Ask again, with the file. |
| `the machine configuration could not be read 3 times: ...` | The Kubernetes API, or meshi's database, did not answer. Nothing was changed. | Mend what the message says, then ask again, with the file. |
| `the storage's entry script does not prove its rescue system: publish ump's scripts of v0.11 or newer` | The storage's script that starts ump's rescue system is older than this meshi needs. Nothing was written; the server starts its old system again. | Publish ump's scripts of v0.11 or newer in your storage. |
| `... has no runner for the installer (ump-install-run) ...; meshi loads the rescue image of --ump-rescue-version (...)` | The rescue image that `--ump-rescue-version` names cannot run the installer detached. Nothing was written. | Set `ump.rescueVersion` (`--ump-rescue-version`) to an image whose manifest lists `install-run`, or leave it empty for the one this meshi was built with. |
| `the installer stopped before anything was written to the disks` | The installer refused: an old installer, a profile it does not take, or its own check found that a disk is another one now. Nothing was written, although the host has the install's entry under **Installs**. | Act on the rest of the message, then install again. |
| `the server could not fetch from the storage`, perhaps with `; the provider said before: ...` | The server could not fetch ump's rescue system, the installer or the image from the storage: its network, or a Robot firewall, does not let it reach the storage or the answers in. On Robot, the message adds what Robot said of the server's firewall before the restart. | Let the server reach the storage ([the storage](profiles.md#the-storage)), at Hetzner Robot through the server's firewall too; then ask again. |
| `... did not say what it runs from; nothing was changed: ...` | Before an install loads ump's rescue system, it asks the ISP's once more what it runs from, so that it never does so in the server's own system. It got no answer, although it asked again. Nothing was written; the server starts its old system again. | Ask again. |
| `a person must look at the server ...; look at the server, then install again` | ump could not tell what the server did, and does nothing more by itself: the server may still run its old system, or a rescue system may be armed. | Look at the server at the ISP and on its console, where it answers nothing; then install again or release the host. |
| `... (--ump-rescue-version 2026.12.16)` at `wait-image` | ump's rescue system of that version could not be loaded, did not start, or answered otherwise than ump expects: the version is not in the storage, or does not fit this meshi. | Publish that version in your storage, or leave `ump.rescueVersion` empty for the one this meshi was built with. |
| `the account's Hetzner Cloud token has Read permission only: a rescue boot needs a Read & Write token` | The token may not arm a rescue system. | Use a Read & Write token ([accounts](accounts.md#create-an-api-token)). |
| `the profile ... changed during the installation; install again` | The profile of your own was edited, or the storage's copy changed, while the install ran. | Ask again. |
| `the account's key changed during the operation` | As for `acquire-rescue`: the rescue systems let only the key in they were armed with. | Ask again. |
| `the hold on ... was removed during the install` | Somebody removed `spec.hold` with kubectl while the install ran. | Ask again. |

The rest of the table of [an operation failed](#an-operation-failed)
holds for an install too, as it goes through the ISP's rescue system as
an `acquire-rescue` does. A cleanup that did not finish leaves what [a
host left in the rescue system](#a-host-left-in-the-rescue-system)
says. A request by annotation skips the API's checks: the controller
ends it in `check` with the API's words for what it refuses.

**While writing: the old system is gone.** The installer had begun to
write, and failed. meshi starts no server from half-written disks: the
server stays in ump's rescue system, and the host stays held.

| The message says | Cause | Fix |
|---|---|---|
| `Writing had begun: ... It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release` | The installer failed while it wrote: the image could not be fetched to its end (`Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system`), the connection broke for good, or meshi gave up. The old system is gone. The server runs ump's rescue system from memory and starts nothing from its disks. | [Install again](hosts.md#installing-again) with the same decision (**Install again…** fills in the same decision and system), or release the host (**Release…** leaves the server as it is). A restart of the server, by you or the ISP, starts whatever the disks hold now. |
| `Writing had begun: ... The old root is gone. ... were not touched; cleanup: done; the new system may be half-written: install again, or release; the server stays in the rescue system` | The same for an install that [keeps the data](hosts.md#keeping-the-data). The volumes that were to stay were not written to. | [Install again](hosts.md#when-it-fails-while-writing) with the same decision, and **do not restart the server before that**: what the installer saved of the old system may be in the rescue system's memory alone. The decision holds until then: looking at the server in between does it no harm. |
| the same with `Writing may have begun: ... The old root may be gone.` | meshi asked for the installer, and did not see it write: it may never have run. | Look at the end of the message, which says where the server is, and do as the rows here say. |
| `... may be half-written: install again, or release; the server was started from its disks meanwhile, and its system runs` | The same install, but somebody started the server while it ran, or it restarted by itself. It came up from its disks, so its old system may be as it was. | Log in and look. Then install again, which shuts that system down first, or release the host. |
| `... may be half-written: install again, or release; the server runs a system that meshi does not know: look at it`, or `...; the server does not answer: look at it at its provider` | The same install, and at its end the rescue system did not answer any more. | Look at the provider's console. Where the rescue system still runs, only its network failed: install again, and do not restart the server. Else act as in the row above, or switch the server off and install again. |
| `... The installer finds no old system on ... any more: what it saved of it went with the rescue system it was in. ... No install with this decision gets further: ...` | The server was restarted after an install that keeps the data failed while it wrote. The volumes that were to stay were not touched. | [Decide again, disk by disk](hosts.md#when-it-fails-while-writing), and leave the disks with the data as they are; or `ump server reinstall NAME --keep-data --root DEVICE`. The message says what the first would erase. An install that says that the server `could not be shut down` meets what is half-written there: switch the server off at its provider, and ask again. |
| `... the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release` | An install that [keeps the data](hosts.md#keeping-the-data) went through its installer, and then the new system did not answer, or the install was cancelled. The new system is on the disks, in the old one's place, and the data is as it was. | Look at the server's console. Where the new system runs, release the host. Where it does not start, act on what the console says, or look at the server and [decide again](hosts.md#when-it-fails-while-writing): the next install replaces the new system. |
| the same, with `; the server stays in the rescue system: a reset starts the new system` | The install ended before the server was restarted, or a later one ended before it wrote. The console shows a rescue system, not the new one. | `reset` the server: it starts the new system, and nothing is lost. Then as above. |
| `... The system that the last install wrote runs there, in place of the one that anna decided about: ...`, or `... is on md1, in place of ...` | An install again with the decision of the one above. Its old system is replaced already, so nothing was written. | As the message says: decide about the disks again to replace the new system too; to keep it, release the host, and `reset` the server where it still runs the rescue system. |
| `Writing had begun: the machine configuration of this install is not there any more. ...` | Somebody deleted the Secret of an install of [Talos](hosts.md#talos) while its installer ran. | Install again, with the same decision and the file. |
| `ax41-05 was installed with this decision already: look at it and decide again` | The decision to keep the data, or one that a cluster's machine installed with, was used by an install that went through, and is about the system before it. | Look at the server, then decide again. |
| `Nothing was written. ... stays in ump's rescue system. Since anna decided: ...`, or another failure with `the disks may be half-written` | An install again after one that may have half-written the disks ended before its own installer wrote. It does not start the server from those disks: the server stays in a rescue system, and the host held for the first install. | Act on the rest of the message, then [install again](hosts.md#installing-again), or release the host. |

Until an install goes through, the next one cannot bring an old system
back either: its strip says `This install has written nothing yet, but
an earlier one wrote to the disks.`, and a cancel leaves the server in
the rescue system, or [shut down](#the-server-did-not-shut-down) where an
install that keeps the data had not restarted it yet.

**After writing.** The new system is on the disks:

| The message says | Cause | Fix |
|---|---|---|
| `The new system is installed, but ax41-05 started the old one from V1G0CCCC. Nothing is lost` | The installer wrote, and the server's firmware started another disk first, one that kept the old system. | [The old system started again](#the-old-system-started-again): choose the boot disk in the server's firmware, or decide to erase that disk too, and install again. |
| `Installed, but not mounted or not there: data/vm1 was to stay, and it is not there` | The install went through; the look at the new system did not find what the decision kept. | Log in to the new system and look: it may only not be mounted. The data that was to stay is where the decision kept it, or gone. |
| `Installed, but /srv/vm1 is not mounted: data/vm1 is there and unchanged` | The install went through and kept the data; the new system does not have this volume mounted where the old one had it. | [Something is not mounted afterwards](#something-is-not-mounted-afterwards). |
| `... is installed as web-01, but nobody could look at its disks afterwards (...). Held until someone releases it` | The install went through; the parentheses say why nobody could look: the new system did not let meshi in, ump's checkpoint has no host key of the new system, the look failed, the hold was removed, or the decision about the disks was removed meanwhile. An install cancelled during the look afterwards, or that reached its deadline there, fails, and its entry in `status.installs` says the same. | Log in yourself and check what was to stay. |

### Talos does not answer

meshi sees an installed [Talos](hosts.md#talos) on port 50000 of the server.
These are the messages of an install that wrote it completely:

| The message says | What it means |
|---|---|
| `Talos (v1.15.0) is installed as web-01, and nobody has seen it run: a worker answers once it reaches its control plane at ...` | A worker did not show itself for 15 minutes. That is no failure: without its control plane it cannot. Once the control plane is there, `talosctl` sees the worker. |
| `Talos does not answer on port 50000 of ... within 15 minutes: ...` | A control plane did not show itself, or something that is no Talos answers there. |
| `another cluster's Talos answers at ...` | The Talos there has a certificate of another cluster than the file: a Talos from before runs, from another disk, or another machine has the address. |
| `... runs Talos without a configuration and can be taken over by anyone who reaches port 50000: switch it off or install it again` | Talos did not take its configuration, and waits for one from whoever sends it first. Switch the server off at once (`power-off-hard`), then install again. |
| `the new system is installed, but ... runs another one: SSH answers on port 22, and Talos has none; an old system on a disk that stays may start first` | The server started from another disk, or into another system. Talos is on its disk and waits to be started: change the start order, or erase the other disk too and install again ([the old system started again](#the-old-system-started-again)). |
| `... UMP's rescue system still answers there: the reboot did not take ...` | The server did not restart, also when meshi asked for it again. It stays in the rescue system, and the message ends with `a reset starts the new system`: ask for `reset`, then look with `talosctl`. |

All but the first end with `the new system is written completely, but meshi
did not see it run: look at it with talosctl, install again, or release`. The
server stays as it is, and the host held. Where Talos does not answer, or
another cluster's does, look in this order:

1. **The server's screen**, in the ISP's console. If it stands still in the
   first lines of the kernel, restart the server once (`reset`). Talos's
   kernel stopped there in one of 54 starts of a Hetzner Cloud server, and one
   restart helped.
2. **The network.** Talos's screen shows its address. If it has none, or a
   wrong one, the network in the machine configuration is wrong. Correct the
   file and install again.
3. **Port 50000**, from meshi to the server: a firewall at the ISP, or one
   before meshi. With the chart, `networkPolicy.egress` lets it out
   ([network policy](helm.md#network-policy)); an older one does not.

If `talosctl` sees the server then, release the host. The entry under
**Installs** stays `Failed`. ump's [page on
Talos](https://ump.zhurko.de/docs/talos/) has more.

**A message that ends with `the machine configuration may still be in the
memory of the rescue system of ax41-05: restart it`**: ump could not take the
file out of the rescue system after the install ended. It holds the cluster's
secrets, and `root` there can read it. A restart of the server removes it.

### The server did not shut down

An install that [keeps the data](hosts.md#keeping-the-data) shuts the
server down before the provider resets it, so that the volumes that stay
are unmounted. A server that does not go down is not reset: the reset
would cut off what still writes to them. The install ends with nothing
written, and the hold goes.

| The message says | What to do |
|---|---|
| `ax41-05 did not shut down. Nothing was written, and it was not reset. Stop what hangs there, or look through the rescue system` | The system took longer than 5 minutes to go down. Log in and see what hangs: `systemctl list-jobs`, or a database that writes its memory out. Stop it, then install again. |
| the same, with `its system took the shutdown and may still go down: once nothing has answered there for 2 minutes, reset it` | The system still shuts down and lets nobody in any more. Wait for it, or look at the provider's console. Once nothing has answered for 2 minutes, [start it again](#start-a-halted-server). |
| `... may be half-written: install again, or release; its system took the shutdown and may still go down: switch it off at its provider only once nothing has answered there for 2 minutes, then install again` | The same for an install after one that failed while it wrote, and where such an install was cancelled during the shutdown. The volumes that stay are mounted until the system is down. Wait for the 2 minutes, or until the provider's console shows that the system is halted; then switch the server off (`power-off-hard`), and do not `reset` it: that would start what may be half-written. |
| `ax41-05 lets nobody in, so it cannot be shut down cleanly: meshi shuts it down with the account's key only. Put that key on the server, have it wait in the rescue system first, without a reset, and install there, or choose another way`, or `ax41-05 could not be shut down: its system does not let ... in to do it ...` | meshi has to log in as `root`, or as a user whose `sudo` asks for no password, with the account's key. Let it in ([SSH inspection](accounts.md#ssh-inspection)). The password or private key of a [login of the server's own](hosts.md#a-server-with-a-login-of-its-own) does not do here: meshi takes only the user and the port from it. Or [move the server to the rescue system](hosts.md#keep-on-waiting) and do not allow the reset: the ISP's button shuts it down without a login, and the install starts there. Or shut the server down yourself, then switch it off (`power-off-hard`), and ask again: a server that is off needs no shutdown. |
| `ax41-05 could not be shut down: what answers there is not known as its system (host key ...: the server's is another one). ...` | Another host key answers at the server's address than meshi recorded, or than an earlier install left there: another machine, the provider's rescue system, or a system somebody installed since. Look at what runs there. Where it is the server's own system, `inspect` it ([the host key changed](#the-host-key-changed)), then install again. Where it is a rescue system, `reset` the server, or switch it off. |
| the same with `meshi knows no host key of the server` | The server was off when the install looked at it, somebody switched it on since, and meshi never logged in to it. `inspect` it while it runs, or switch it off, then install again. |
| `ax41-05 does not answer any more, and nothing says that its system took the command to shut down. ...; the server may be shut down: look at it at its provider, and reset it there if nothing runs` | meshi was restarted while the server shut down, or lost the connection, and came back once nothing answered. The server is most likely down, but it may also be out of reach with its volumes in use. Look at the provider's console. Where nothing runs, [start it again](#start-a-halted-server), then install again. |
| another message with `the server may be shut down: look at it at its provider, and reset it there if nothing runs` | meshi could not find out whether the server runs. Do the same. |
| `it runs the rescue system: a reset starts it from its disks again` | Somebody started the server while the install shut it down, and it came up in the rescue system that was armed. Nothing was written. `reset` the server: it starts its old system. |
| `the server was off before, and its system still runs: meshi does not cut its power; log in there and shut it down` | The server was off when the install began. It started from its disks and not into the rescue system, and meshi [sends its system nothing](#a-server-that-started-its-own-system). Or somebody started it from its disks while the install was in the rescue system, and it did not shut down when it was asked to. The data that was to stay is mounted there. Log in and shut it down, or leave it on. |
| `the server was off before, and is still on: its system may run, so meshi does not cut its power; look at it, and switch it off at its provider unless its system runs` | The same, but the server does not show what it runs. Look at the provider's console. Where its own system runs, log in there and shut it down. Else switch it off (`power-off-hard`). A rescue system that meshi had not got into yet reads the same on Hetzner Cloud, which reports no host key of it. |
| `... may be half-written: install again, or release; the server may be shut down: switch it off at its provider before you install again` | An install after one that failed while it wrote shut the server down, and ended before the restart, or the provider did not answer the request for it. meshi starts nothing from half-written disks. Do as it says once nothing has answered there for 2 minutes, or the provider's console shows that nothing runs, and do not `reset` the server: that would start what is half-written. |
| `... may be half-written: install again, or release; the server runs a system that meshi does not know: look at it before you install again` | The same, and somebody started the server since. Look at the provider's console. Where its own system runs, shut it down there; then switch the server off, and install again. |
| `the server stays in the rescue system: install again, or release the host and reset it` | An install after one whose [new system was written, but not seen](hosts.md#when-it-fails-while-writing) ended in the rescue system, before it wrote. That new system is on the disks as before. Act on the rest of the message, then install again; or release the host and `reset` the server, which starts it. |
| `it runs a system that meshi does not know, which may be the provider's rescue system: look at it, and reset it if it is` | Somebody started the server since its shutdown, and what answers there is not its old system, or the old one started and refuses connections, as its SSH server is off. meshi does not reset what it does not know. After a shutdown it knows the provider's rescue system on Hetzner Robot only, which reports its host keys: on Hetzner Cloud a server that somebody started into the rescue system meshi had armed ends here. A rescue system that somebody started for themselves ends here too. Look at the provider's console. Where it is the rescue system, a `reset` starts the server from its disks again; nothing was written to them. |

#### Start a halted server

The shutdown halts the system and leaves the power on, so the provider
still shows the server as on. `power-on` does nothing there. `reset`
starts the old system. Do it only once nothing has answered for 2
minutes, or the provider's console shows that the system is halted, for
it cuts off whatever still runs: a system may take its network down
before it is done. To ask for the install again instead, switch the
server off first (`power-off-hard`), no sooner either: an install of a
server that is off shuts nothing down.

If the data is not needed after all, decide again to erase everything:
that install needs no shutdown.

### Something is not mounted afterwards

`Installed, but /srv/vm1 is not mounted: data/vm1 is there and
unchanged` means that the new system runs and the volume is as it was,
but nothing is mounted at its place. Log in to the new system:

- `findmnt --verify` and `/etc/fstab` say how it is to be mounted, and
  `systemctl status srv-vm1.mount` why it is not. `mount /srv/vm1` tries
  it again.
- The new system's kernel may lack the file system, or a program for it.
- An encrypted volume is mounted once it is open (`systemctl start
  systemd-cryptsetup@NAME`); one that waits for its passphrase is not
  reported.

A volume of the old system at `/var`, `/var/lib` or `/var/cache` is at
`/var.old`, `/var/lib.old` or `/var/cache.old`: the new system has its
own there. Files on a volume that stayed keep their numeric owners: a
service that may not read its files needs its old user ID, or `chown -R`
([keeping the data](hosts.md#what-goes-and-what-stays)).

### The old system started again

`The new system is installed, but ax41-05 started the old one from
V1G0CCCC. Nothing is lost` means that the server's firmware started the
old system from a disk the decision kept. Both systems are on their
disks; the new one waits to be started.

There are two ways out:

- **Change the start order** so that the firmware starts the disk with
  the new system first. At Hetzner Robot the server starts from the
  network first, so that a rescue system can take it, and then from its
  disks in the order the firmware has. Robot has no setting and no API
  for that order. Ask Hetzner for a KVM console with a support request
  for the server in Robot: a technician connects one, and you change
  the order in the firmware's setup as the server starts. On a server
  that starts by UEFI (the host's **Hardware** panel says `UEFI` after
  an inspection), `efibootmgr` in Hetzner's rescue system can put the
  new system's entry first instead. Keep starting from the network
  first, or meshi cannot reach the server's rescue system any more.
- **Install again, and erase the old system too.** Where the old system
  is not needed, decide again with *Erase it too* at the old system's
  disk, and install again.

meshi does not change the start order itself. Robot offers no way to do
it, and the firmware's setup needs a person at the console. Which of two
systems on a server starts is a choice that the decision left open, and
meshi does not take it for you.

### power-off succeeded, but the host is still on

`power-off` and `reboot` ask the operating system to shut down or to
reboot (ACPI); [hosts](hosts.md#what-each-action-does) has what each
action is at Hetzner. The operation succeeds when the ISP took the
request; the system shuts down when it is ready, or not at all if it
ignores ACPI. meshi reads the power right after the request, so the
message is often `power-off accepted by the provider; the power is on`,
and reads it again with each sync. If the server stays on, use
`power-off-hard`, which cuts the power.

### A reboot switched a Robot server on

A Robot reset does nothing to a server that is off, so a `reboot` or
`reset` of such a server switches it on instead (ump's behavior for
Robot). Check `status.power` before you reboot a server you expect to be
off.

## Clusters

A machine of a [cluster on your servers](cluster-api.md#7-clusters-on-your-servers)
says in its conditions what it waits for. `Ready` has the reason of whatever is
missing:

```console
$ kubectl -n clusters get mmachine \
    -o custom-columns='NAME:.metadata.name,HOST:.status.hostRef.name,READY:.status.conditions[?(@.type=="Ready")].reason,WHY:.status.conditions[?(@.type=="Ready")].message'
```

What went wrong on a server stands on its host, in the UI and in `status` of the
`MeshiHost`. The machine says only that it does, as who reads the machine may not
be allowed to see the inventory.

### A MeshiCluster or MeshiMachine has no conditions

| Cause | How you see it | Fix |
|---|---|---|
| Its namespace is not listed. meshi looks at nothing in there. | `kubectl -n meshi-system get deploy meshi -o yaml` has no `--cluster-namespaces`, or not with this one | [List it](cluster-api.md#list-a-namespace) |
| Cluster API is not installed, or one of its kinds is gone. | The log of the leader has `the controllers for clusters wait for kinds that are not there: meshi looks for them`, with the kinds in `missing` | Install it (`clusterctl init`). meshi begins within a minute, without a restart |
| meshi's own CRDs are older than meshi. | The same line names `MeshiCluster` or `MeshiMachine` | [Upgrade the CRDs](install.md#crds-and-new-fields) |
| meshi may not read there: `rbac.create: false`, Roles of your own, or a namespace that somebody deleted and made again, without its Role. | The log has `meshi does not look after the clusters of a listed namespace`, once, with the namespace and what is refused. The other namespaces go on | Give it [the rights](helm.md#rights), with the chart by `helm upgrade`. meshi begins within a minute, without a restart |
| The namespace was on the list, and somebody took it off. | The conditions are there and do not change any more | [A namespace was taken off the list](#a-namespace-was-taken-off-the-list) |

meshi does not start, with a line about `--cluster-namespaces`, when the list
has something that is no namespace name, or a namespace of the inventory
(`--default-namespace`, `--watch-namespaces`): clusters need one of their own.
With `--database` it takes no list at all: `clusters need a meshi that runs in
Kubernetes`.

### A machine of a cluster waits

| `HostClaimed` says | Fix |
|---|---|
| `WaitingForCluster`, `the Cluster's infrastructure is not provisioned yet: its MeshiCluster says why` | `kubectl describe mcluster`. With `NoEndpoint`, give its `spec.controlPlaneEndpoint` a host and a port |
| `WaitingForCluster`, `no Machine of Cluster API owns it yet` | Wait a moment. If it stays, somebody made the `MeshiMachine` by hand: Cluster API makes them, from a `MeshiMachineTemplate` |
| `WaitingForBootstrapData` | Look at the `TalosConfig` of the machine: its conditions say what is wrong with it. With `meshi may not read the Secret`, meshi lacks the right to get Secrets there: [the rights](helm.md#rights) |
| `WaitingForControlPlane` | Look at the machines of the control plane, which get their servers first. Where they are `Ready`, the control plane is not: `kubectl -n clusters describe taloscontrolplane`. The endpoint has to lead to the server, and the management cluster has to reach its port 50000 ([ports](cluster-api.md#addresses-and-ports)) |
| `WrongConfig` | The message says what Talos or meshi would not take, with the line in the machine configuration. Correct the `TalosControlPlane` or the `TalosConfigTemplate`, in `strategicPatches` where you change Talos's configuration. A file with a host name that has a dot is refused as well: Cluster API would not find the node |
| `WrongProfile` | The name in `osProfile` is not one of the [published profiles](profiles.md), or with `source: own` not a `MeshiOSProfile` in the inventory's namespace; or it is not Talos, ump does not take it, or ump's storage does not have its version of Talos. Of a `MeshiOSProfile` the message does not say what is wrong, as it is the inventory's: `kubectl describe mosp` there does. The profile of a template cannot be changed: make a new template, or correct the `MeshiOSProfile` |
| `WaitingForStorage` | [The published profiles do not show](#the-published-profiles-do-not-show) |
| `ForeignProviderID` | Somebody wrote `spec.providerID` of the `MeshiMachine`. [Delete its `Machine`](#a-machine-has-a-provider-id-that-meshi-did-not-write) |
| `EarlierMachine` | [A host is claimed for an earlier machine](#a-host-is-claimed-for-an-earlier-machine) of this name |

### A machine has a provider ID that meshi did not write

`ForeignProviderID` before a host is claimed: nobody but meshi writes `spec.providerID`, and it
cannot be changed. Such a machine takes no server. Delete its `Machine`; what made that, a
`MachineDeployment` for example, makes a new one.

**The `MeshiMachine` stays then, and the `Machine` with it.** It looks the same as one that [came
back from a backup](#after-a-restore) without its status, whose server still runs, and meshi
cannot tell them apart. The provider ID says which server that would be:
`meshi://hetzner-robot/2345678`. Once you are sure that this server is not the machine's, or
does not run any more, remove the finalizer:

```sh
kubectl -n clusters patch meshimachine first-abc --type merge -p '{"metadata":{"finalizers":null}}'
```

### A host is claimed for an earlier machine

`EarlierMachine`: a host names a machine of this name, and the claim was made for another object.
That was an earlier machine, or it was this one before a restore.

| The message | What to do |
|---|---|
| `... is being given back: this one takes a free host after that` | Wait. Where it does not get through: [a claimed host is not given back](#a-claimed-host-is-not-given-back) |
| `... and its install still runs` | Wait. If the install goes through, the next line holds; if it fails, the machine goes on with this host |
| `... and was installed for it: a cluster may run there` | Only you can know. Look at the server, or at the nodes of the cluster. **It is this machine**, which came back from a backup without its provider ID: run the first command of the message, which writes that. meshi reports the machine then, and installs nothing. **It is another machine**: run the second command, which gives the server back and erases its disks. This one takes a free host after that |
| `... its account has not said yet which server it is` | Everything came back from a backup, and the account was not synced since. Resume the account, or look at [why it is not synced](#accounts) |

Where such a machine is deleted, it waits in the same way, and the message says when you may
remove its finalizer.

### A machine of a cluster waits for a host

`NoHost` counts the hosts that have the labels, and why each of them does not
fit: `5 hosts have these labels: 3 claimed, 2 pending`. Only the first reason
of a host counts. `no host has these labels` means that the selector finds
nothing in the inventory's namespace (`kubectl -n default get mhost -l
role=worker`).

| The word | Why | Fix |
|---|---|---|
| `claimed` | Another machine or person has it (`spec.consumerRef`) | Nothing |
| `pending` | It is not acquired, or waits for something | [Hosts stay Pending](#hosts-stay-pending) |
| `held` | Somebody left it alone | [A host stays Held](#a-host-stays-held) |
| `in maintenance` | Somebody flagged it | Switch maintenance off |
| `busy` | An operation is asked for or runs | Wait |
| `missing at the provider`, `archived`, `being deleted` | The server is gone, or on its way out | [Hosts are Missing](#hosts-are-missing), [an archived host](#an-archived-host) |
| `in another location` | Cluster API chose a failure domain for the machine, which the message names | Label hosts there, or change `failureDomains` of the `MeshiCluster` |
| `of a paused account`, `of an account that is gone or going` | meshi runs nothing on hosts of such an account | Resume it |
| `of an account that cannot install` | The account's type has no rescue system or power, it has no SSH key, or the server has no host key that somebody trusts | [ISP accounts](accounts.md) |
| `without an IPv4 address` | An install needs one | Give the server one |
| `of another architecture` | The profile is for `amd64` or `arm64`, and the server is the other | Take another profile, or select by `meshi.zhurko.de/arch` |
| `whose address is not in the network of the machine configuration` | The file sets up the network and does not name the server's address, so the server might not come back | Leave the network out, or say with `networkFromConfig` that it is right |
| `that the OS profile does not fit` | ump does not install this profile at this provider, or its storage has no Talos of this version for the server's architecture | Take another profile |
| `that cannot be checked without ump's storage` | The storage does not answer, so nobody knows whether it has the system for this server | [The published profiles do not show](#the-published-profiles-do-not-show) |
| `whose disks nobody looked at` | There is no look at the disks, or something was written to them since | Ask for `inspect` or [look through the rescue system](hosts.md#looking-again-and-through-the-rescue-system) |
| `whose disks are not free` | Something is on them, and nobody said that others may erase it (`DisksFree`) | [There is something on its disks](#a-host-stays-pending-there-is-something-on-its-disks) |
| `not in the rescue system` | The disks may be erased only while the server waits in the rescue system, and it does not | [Not in the rescue system](#a-host-stays-pending-not-in-the-rescue-system) |
| `with something on a disk that is not erased` | The decision leaves a disk alone that has something on it. A cluster gets the whole server, and Talos may use its other disks as well | Decide again, with every disk |
| `whose decision gives Talos several disks` | Talos goes on one disk | Decide again, with one disk for the system |
| `whose decision erases a volume, a USB disk or a read-only disk` | A cluster takes the server's own disks and no others | Decide again, without that disk. It has to look empty |
| `in the inventory twice` | Another host stands for the same server, from another account or namespace. meshi cannot know which of them is right | Archive or delete one; an archived host does not count |

### A machine of a cluster is not installed

The machine has a host, and `Installed` is `False`:

| `Installed` says | What to do |
|---|---|
| `Installing`, `... waits for its turn` or `... is at the step ...` | Wait. meshi starts ump's rescue system on one server at a time |
| `Installing`, `install 1 of 3 on the host ... failed, and the host says why; the next one is at ...` | Look at the host: its last operation has the error, and [an install failed](#an-install-failed) the answer. What you mend before the next attempt helps it |
| `HostRefuses`, `no install on the host ... now: it is one ...` | The words are those [of the table above](#a-machine-of-a-cluster-waits-for-a-host). Switch the maintenance off, resume the account, and so on; meshi goes on within a minute, and has counted no attempt |
| `HostRefuses`, `no decision about its disks holds any more` | Somebody took the decision back, it ran out, or the disks changed since. After an install that failed while writing, the decision holds again once the change is undone, such as a partition that is mounted in the rescue system: [undo it and `inspect` the host](hosts.md#installing-again), and the machine goes on. Else nobody decides about the disks of a claimed host. Delete the `Machine`: the host is given back, you decide, and the next machine takes a host |
| `HostRefuses`, `the Secret ... was not made by meshi` | The name is where the machine configuration goes for the install. Delete that Secret |
| `GaveUp` | Three installs failed. Look at the host for the reason, then delete the `Machine`. The host ends `Held` with the last error in its note, and the new machine takes another one. Talos's control plane provider replaces no server by itself while the control plane has only one, or none that answered yet: delete that `Machine` yourself |
| `GivingBack` | A person ordered the host back before the install went through. Delete the `Machine` |
| `HostDeleted` | Somebody deletes the host in the inventory. Delete the `Machine` |
| `WrongConfig`, `WrongProfile`, `WaitingForStorage` | As [before the claim](#a-machine-of-a-cluster-waits). It has to be right at the next attempt too |

### A machine that ran is not Ready any more

meshi changes nothing on a server that runs, and deletes no `Machine`:

| `Ready` says | Why | What to do |
|---|---|---|
| `ServerMissing` | The ISP does not list the server any more, or the account's rights do not reach it | Where it comes back, so does `Ready`. Where the server is cancelled, delete the `Machine`. It goes, as nothing runs there any more, and the give-back of its host waits for the server until you [give up](hosts.md#when-a-give-back-does-not-get-through) |
| `HostDeleted`, `... is being deleted in the inventory` | Somebody deleted the host. It stays until its server is given back | Delete the `Machine` if the server is to go |
| `HostDeleted`, `... is not in the inventory any more` | The host was deleted and its finalizer removed, or the restore of a backup lacks it | Sync the account: meshi makes the host anew and [claims it again](#after-a-restore) |
| `HostDeleted`, `... was made anew, as ..., and ...` | That happened, and something is in the way: the host is held, an operation runs on it, somebody decided about its disks, its account is gone, or another host stands for the same server | End what the message names. meshi claims the host within a minute after that. For one that is held, better [write the claim](#after-a-restore) in the same command that ends the hold |
| `NotClaimed` | Somebody took the claim away or gave the server back, installed something else there, or somebody else has the host | Find out who. meshi claims neither this server again for the machine nor another one. Delete the `Machine`. Only if you know that the server still runs it, and nobody has the host, [write the claim](#after-a-restore) yourself |
| `GivingBack` | A person ordered the host back while the machine ran, or a backup from before the give-back brought the machine back | Delete the `Machine` |
| `GivingBack`, `... when it went from the inventory, and nobody can see any more whether that ended` | The host was deleted and its finalizer removed while it was given back | Look at the server. Then delete the `Machine`, and remove the finalizer as the message says |
| `ForeignProviderID` | Somebody wrote another `spec.providerID` while the server was being installed. Cluster API finds no node by it | Delete the `Machine` |

### A machine of a cluster does not go

Its `MeshiMachine` waits for the server, and Cluster API waits for the
`MeshiMachine`:

| `Ready` or `HostClaimed` says | What to do |
|---|---|
| `GivingBack` | Wait: the server is stopped first. Where the message says that it did not get through, look at `status.giveBack` of the host: [a claimed host is not given back](#a-claimed-host-is-not-given-back) |
| `MachineNotDeleted`, `delete the Machine instead` | Somebody deleted the `MeshiMachine` itself. Drain the node by hand, and delete the `Machine` |
| `MachineNotDeleted`, `Cluster API does not wait for the infrastructure yet` | Cluster API drains the node, or waits for its volumes. The conditions of the `Machine` say for what |
| `MachineGone`, `its Machine is gone` or `its Cluster is gone` | meshi erases nothing for an object that is missing. If the server is to go back, run the command in the message. The `MeshiMachine` goes once the server is stopped |
| `MachineGone`, `what owned it is gone` | Nothing that the `Machine`'s `ownerReferences` name is there, or nothing that owns the `MachineSet` or the control plane which goes with it: the message names them. Then Kubernetes deletes it by itself, as [after a restore](#after-a-restore), and perhaps nobody wanted that: the server may run a cluster that lives. If it is to go back, run the command in the message |
| `MachineGone`, `but not the Cluster` | The `TalosControlPlane` is being deleted and its `Cluster` is not. Kubernetes does that after a restore too. If you want the whole cluster to go, delete the `Cluster`, and meshi goes on within a minute. Else run the command in the message for each server that is to go back |
| `MachineGone`, `but the Cluster ... only since its namespace is` | The same, and the whole namespace was deleted after that. The `Cluster` cannot be deleted any other way now, so meshi does not go on by itself: [decide about the server](#a-namespace-with-clusters-stays-terminating) |
| `MachineGone`, `meshi may not read what owns it` | meshi reads `MachineSet`s, `MachineDeployment`s, `TalosControlPlane`s and the `Cluster`. Give it `get` on the kind that the message names ([the rights](helm.md#rights)), and it goes on within a minute; or run the command |
| `MachineGone`, `meshi may not read the namespace` | Somebody may be deleting the whole namespace, and meshi cannot tell. Give it `get` on `namespaces` ([the rights](helm.md#rights)), and it goes on within a minute; or run the command |
| `NamespaceDeleted` | Somebody deleted the whole namespace and not the `Cluster` before it: [decide about the server](#a-namespace-with-clusters-stays-terminating). Where the message names something that meshi may not read, the machine's group may have been deleted before: give it that right ([the rights](helm.md#rights)), and meshi looks again within a minute |
| `CRDDeleted` | Somebody deleted a CRD of Cluster API, and with it every object of its kind: [decide about the server](#the-crds-of-cluster-api-were-deleted) |
| `EarlierMachine` | Its host is [claimed for an earlier machine](#a-host-is-claimed-for-an-earlier-machine) of this name |
| `ForeignProviderID` | It [had no host](#a-machine-has-a-provider-id-that-meshi-did-not-write), and its `spec.providerID` names a server |
| `HostDeleted` or `NotClaimed`, `... and may still run: nothing is stopped or erased` | meshi cannot reach the server for this machine any more. Look at it at the ISP. Once it may be forgotten, remove the finalizer `meshi.zhurko.de/machine` from the `MeshiMachine` |
| nothing, and the conditions do not change | The cluster is [paused](cluster-api.md#pause-move-and-restore), or the [namespace is not listed](#a-namespace-was-taken-off-the-list) |

### A claimed host says that its machine is gone

The condition `ConsumerFound` of a host is `False`, and its page says so below
**Claimed by**: `its machine clusters/first-abc is gone, and nothing was erased: the
server may still run it`. The `MeshiMachine` or its `Machine` was removed past its
finalizer, or a backup was restored that did not have it. meshi looks once a minute
and does nothing to the server.

- **The machine is to come back**, as after a restore that is not finished: wait. The
  condition goes as soon as the machine is there.
- **The server may go back to the inventory**: make sure that nobody needs what
  runs there, and run the command in the message. It [erases the
  disks](hosts.md#giving-a-claimed-host-back).
- `its machine ... is gone, and another one has its name`: a machine with this name is there,
  and the claim was made for another object. That machine says [what to
  do](#a-host-is-claimed-for-an-earlier-machine).
- `its machine ... has another host` means that two hosts name one machine. The one
  that the machine's `status.hostRef` names is right, or the one with the server of its
  provider ID. Look at the other server before you give that back.

### A namespace with clusters stays Terminating

Kubernetes deletes everything in a namespace at once, the `Cluster` too. meshi takes that for no
order: [nobody said that the servers may go](cluster-api.md#when-a-machine-goes). They run on,
and the `MeshiMachine`s wait for a person, and the namespace for them:

```
the namespace clusters is being deleted, and nobody had deleted the Cluster first or this machine before: nothing was stopped or erased on the host robot-main-2345678. To give the server back: kubectl ...
```

(A machine of the control plane says `MachineGone` where somebody had deleted the
`TalosControlPlane` before. The same holds for it.)

The deletion of a namespace cannot be taken back, and the Secrets of the cluster are gone already.
So decide for each server. This lists them, with their machines:

```sh
kubectl get meshihosts -A -o json | jq -r '.items[] | select(.spec.consumerRef.namespace == "clusters")
  | "\(.metadata.namespace)/\(.metadata.name) has \(.spec.consumerRef.name), \(if .spec.giveBack then "and is being given back" else "and runs on" end)"'
```

- **It is to go back to the inventory**: run the command in the message of its `MeshiMachine`. It
  [erases the disks](hosts.md#giving-a-claimed-host-back). The `MeshiMachine` goes once the
  server is stopped.

  ```sh
  kubectl -n default patch meshihost robot-main-2345678 --type merge -p '{"spec":{"giveBack":{"disks":"Erase","by":"anna","provisioned":true}}}'
  ```

- **It is to run on**: remove the finalizer of its `MeshiMachine`. The host stays claimed, and its
  page says that [its machine is gone](#a-claimed-host-says-that-its-machine-is-gone). You get
  into the cluster only with a kubeconfig or a talosconfig that you have somewhere else.

  ```sh
  kubectl -n clusters patch meshimachine first-workers-rhgnw-llcrv --type merge -p '{"metadata":{"finalizers":null}}'
  ```

The namespace goes after the last of them.

**Is the `Cluster` paused?** Then the `MeshiMachine`s say nothing of this, and stay also where
their server went back. [Set the cluster going again](#a-cluster-stays-paused-after-clusterctl-move).
Its servers run on then too, and the `MeshiMachine`s say what is above.

**With `watchNamespaces` in the chart's values the namespace never goes by itself**, unless
`rbac.scope` is `cluster`. meshi's rights are a Role in the namespace then, and Kubernetes deletes
that too, within seconds. From then on meshi can read and write nothing there: the `MeshiMachine`s
go on saying what they said last, what is above or only that they are ready, and they stay also
where their server went back. The log says once `meshi does not look after the clusters of a listed
namespace`. `helm upgrade` cannot bring the Role back: `unable to create new content in namespace
clusters because it is being terminated`. But it can give meshi a ClusterRole, which goes with no
namespace:

```sh
helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system --reuse-values --set rbac.scope=cluster
```

Within a minute the `MeshiMachine`s say what is above, and all of that holds. If the namespace was
taken off the list before, add `--set 'clusters.namespaces={clusters}'` with all that are to be on
it. With the next upgrade, `--set rbac.scope=auto` takes the ClusterRole back. Every namespace on
the list must be there by then.

Whoever may not make a ClusterRole goes through it by hand. The hosts are in another namespace, and
there everything goes on, also a give-back that was ordered before:

1. Order each server back that is not to run on, with the command for the host above.
2. Wait until the list above has only those that are to run on.
3. Remove the finalizers of all `MeshiMachine`s there are. Nothing else of meshi's holds the namespace.

   ```sh
   kubectl -n clusters get meshimachines -o name | xargs -I{} kubectl -n clusters patch {} --type merge -p '{"metadata":{"finalizers":null}}'
   ```

A server that runs on stays claimed here too. But meshi does not say that its machine is gone, as
it may not look.

**Do not force the namespace away**, as with `kubectl replace --raw
/api/v1/namespaces/clusters/finalize`. Only the namespace goes then. The `MeshiMachine`s and
everything else with a finalizer stay, and nobody can write to them, you neither: `namespaces
"clusters" not found`. If it happened, make the namespace again. With Roles, run `helm upgrade`
after that, which puts meshi's Role there again:

```sh
kubectl create namespace clusters
```

Everything that was left is in it, and is still being deleted. Nobody ordered anything by that
either, and the servers run on. The `MeshiMachine`s say so, `was deleted before the namespace
clusters was made`, within twenty minutes. Decide for each as above.

To delete a cluster with its namespace the next time, [delete the `Cluster`
first](cluster-api.md#list-a-namespace).

### The CRDs of Cluster API were deleted

With a CRD Kubernetes deletes every object of its kind, in all namespaces: with that of the
`Cluster`s every `Cluster`. meshi takes that for no order: [nobody said that the servers may
go](cluster-api.md#when-a-machine-goes). They run on, and their `MeshiMachine`s say so, with the
reason `CRDDeleted`:

```
CRDs are being deleted, or are gone, and every object of their kinds with them: clusters.cluster.x-k8s.io. meshi cannot tell whether somebody had deleted the Cluster first or this machine before: nothing was stopped or erased on the host robot-main-2345678. To give the server back: kubectl ...
```

The deletion of a CRD cannot be taken back, and the CRD stays until the last object of its kind is
gone. So decide for each server. This lists them:

```sh
kubectl get meshimachines -A -o json | jq -r '.items[] | select(any(.status.conditions[]?; .reason == "CRDDeleted"))
  | "\(.metadata.namespace)/\(.metadata.name) has \(.status.hostRef.name)"'
```

- **It is to go back to the inventory**: run the command in the message. It [erases the
  disks](hosts.md#giving-a-claimed-host-back).
- **It is to run on**: remove the finalizer of its `MeshiMachine`, once Cluster API has deleted that. The host
  stays claimed, and its page says that [its machine is
  gone](#a-claimed-host-says-that-its-machine-is-gone).

  ```sh
  kubectl -n clusters patch meshimachine first-workers-rhgnw-llcrv --type merge -p '{"metadata":{"finalizers":null}}'
  ```

Cluster API comes to the workers first, and to the control plane after the last of them. The CRD
goes with the last object.

**Was it only the CRD of the `MachineSet`s or the `MachineDeployment`s?** Then the cluster stays, and
Cluster API takes the workers out of it, as it does with every machine that goes: it drains the
nodes first, and deletes a `Node` once its `MeshiMachine` is gone. The servers run on here too.

**Were the controllers of Cluster API deleted as well**, as with `kubectl delete -f` on its
components? Then nobody else removes the finalizers. Order each server back that is not to run on,
and wait until it is free. Then remove them all, in each namespace on the list, but not those of
hosts and accounts that you may have there:

```sh
kubectl -n clusters get cluster-api -o name | grep -vE '^meshi(account|host|osprofile)' | xargs -I{} kubectl -n clusters patch {} --type merge -p '{"metadata":{"finalizers":null}}'
```

It says `NotFound` of what went with its owner meanwhile. Run it again after a minute, until
it has nothing left to patch.

**Do not remove the finalizer of a CRD**, as with `kubectl patch crd`, where one hangs. Only the CRD goes then.
Its objects stay in the store, and with the next install of Cluster API they are there again, still being
deleted. A `MeshiMachine` that said `CRDDeleted` before goes on waiting for a person. But one that
did not say so counts as deleted by somebody, and **its server comes back erased**. That is so where

- meshi did not run, the cluster was paused, or the host was not in the inventory at that time;
- it was only the CRD of the `MachineSet`s or the `MachineDeployment`s, and Cluster API did not run: the
  `MeshiMachine`s of the workers stay `Ready` then, as nothing has deleted their `Machine`s yet.

If it happened, [take the namespaces off the list](#a-namespace-was-taken-off-the-list) before you
install Cluster API again, and decide for each server there.

### A namespace was taken off the list

The log says it at each start of meshi:

```
a namespace that is not listed for clusters has servers: they stay claimed and run on, and meshi does not look after its machines until it is listed again (--cluster-namespaces)
```

Nothing happens to the servers, and the machines there keep the conditions they had.
[List the namespace again](cluster-api.md#list-a-namespace) to delete the cluster the
normal way. Where that is not wanted, [order each host
back](hosts.md#giving-a-claimed-host-back) in the inventory, and remove the finalizer
`meshi.zhurko.de/machine` from the `MeshiMachine`s. Was the namespace deleted meanwhile, [it
stays `Terminating`](#a-namespace-with-clusters-stays-terminating).

### A cluster stays paused after clusterctl move

`clusterctl move` says that a `MeshiMachine` [blocks the
move](cluster-api.md#pause-move-and-restore) (`Move blocked by
clusterctl.cluster.x-k8s.io/block-move annotation, waiting for it to be removed`), gives
up after more than six minutes, and leaves the `Cluster` paused, as it does when you stop
it. Nothing was moved. Set it going again:

```sh
kubectl -n clusters patch cluster first --type merge -p '{"spec":{"paused":false}}'
```

Do not remove the annotation to have the move go through. The other management
cluster would have machines without their hosts, and this one hosts without their
machines.

### Two nodes have one provider ID

A machine that took a server which had been in the same cluster before is `Ready`,
and its `Machine` never gets a node. Cluster API finds two nodes with the provider ID
of this server: the old one was not deleted as the old machine went, since the
cluster did not answer then. Delete the one that is `NotReady` in the workload
cluster:

```sh
kubectl --kubeconfig first.kubeconfig get nodes -o custom-columns=NAME:.metadata.name,ID:.spec.providerID
kubectl --kubeconfig first.kubeconfig delete node first-workers-old
```

### After a restore

meshi [finds the machines of its hosts
again](cluster-api.md#pause-move-and-restore). Pause the clusters first. Look at two things
before you let them go on:

- **Objects that Kubernetes deletes.** It deletes an object whose `ownerReferences` name
  nothing that is there, by the UID, and after a restore the owners have new UIDs. Those with a
  finalizer are still there, and this lists them with their owners:

  ```sh
  kubectl -n clusters get machinedeployments,machinesets,taloscontrolplanes,machines,meshimachines -o json | jq -r '.items[]
    | select(.metadata.deletionTimestamp) | "\(.kind) \(.metadata.name) \(.metadata.ownerReferences // [] | map(.kind + " " + .name) | join(", "))"'
  ```

  Nobody can take a deletion back. **Leave the cluster paused until this lists nothing**: a
  `MachineDeployment`, a `MachineSet` or a `TalosControlPlane` that is being deleted has all its
  machines deleted as soon as the cluster goes on, the sound ones too. Mend them from the
  top down:

  1. a `MachineDeployment` or a `TalosControlPlane`, whose owner is the `Cluster`,
  2. a `MachineSet`, whose owner is its `MachineDeployment`,
  3. a `Machine`, whose owner is its `MachineSet` or its `TalosControlPlane`,
  4. its `MeshiMachine`, whose owner is the `Machine`.

  Remove the finalizers of each, and make it again from the backup, with `ownerReferences` that have
  the UIDs its owners have now. Then run the command again: what named the object by its UID of
  before is being deleted after that too. Do not write a new UID into an object that is being
  deleted already. It goes all the same, and then it looks as if somebody had wanted that: meshi
  may give its server back.

  What has no finalizer is gone by now, and the list does not show it: the `MeshiCluster`, the
  templates, the bootstrap Secrets and a `MachineHealthCheck`, for example. Compare with the
  backup, and make again what is missing.

  The servers run on meanwhile, and their hosts stay claimed. If a cluster goes on too early,
  Cluster API drains the nodes of the machines that go; meshi orders none of their servers back
  (`MachineGone`).
- **Hosts whose backup is older than their claim.** They are `Available` in it, and
  their servers run a cluster. Hold them before meshi has machines that take a host.
  A machine with its status waits for that (`HostDeleted`, `it is held`). Do not release such a
  host: another machine may take it before the right one does, and with a decision about the disks
  in the backup it is installed anew. Write the claim instead, with the command below, which ends
  the hold as well.

And at these after that, as a machine says nothing while its cluster is paused:

- **Machines with `EarlierMachine`.** They have no provider ID, as their backup is from before the
  install. [You know whether a machine is the one that ran on its
  host](#a-host-is-claimed-for-an-earlier-machine).
- **Machines with `ForeignProviderID`.** Their status was not in the backup, and no
  host names them. The provider ID says which server they had:
  `meshi://hetzner-robot/2345678`. Only if you know that this server still runs the
  machine, write the claim on its host yourself:

  ```sh
  kubectl patch mhost robot-main-2345678 --type merge -p '{"spec":{"hold":null,"consumerRef":{
    "apiVersion":"infrastructure.cluster.x-k8s.io/v1alpha1","kind":"MeshiMachine","namespace":"clusters","name":"first-abc"}}}'
  ```

  Write no `uid`. meshi reports the machine then, and does not install it. Where a hold is
  there, this ends it too. If the server was given back since the backup, delete the `Machine`
  instead: as long as its host says so (`status.giveBack`), the `MeshiMachine` goes by itself.
- **Machines with `GivingBack`.** They were deleted after the backup, and their server is being given
  back. Delete the `Machine` again.

### A claimed host is not given back

Somebody ordered that the host be [given back](hosts.md#giving-a-claimed-host-back), and it
is still `Claimed`. `status.giveBack` says how far it is, and why it waits:

```console
$ kubectl get mhost -A -o json | jq -r '.items[] | select(.spec.giveBack)
    | "\(.metadata.namespace)/\(.metadata.name): \(.status.giveBack | "\(.state), \(.tries // 0) tries failed, next \(.nextAt // "-"): \(.message)")"'
```

`Erasing` for hours is no fault: a hard disk is overwritten whole ([how long it
takes](hosts.md#how-long-it-takes)). After a try that failed meshi tries again by itself,
every hour in the end, and does so without end. What you mend is found at the next
try.

| What the message says | Why | What to do |
|---|---|---|
| `it waits until ... has ended` | Another operation runs on the host, or waits, such as one on a paused account. | Wait for it, or [cancel](hosts.md#cancelling-an-operation) it. |
| `account ... is paused: resume it` | meshi starts nothing on the servers of a paused account. | Resume the account, or give up. |
| `its account ... does not exist: create it again, with the same name` | Somebody deleted the account with kubectl. Without it meshi reaches neither the ISP nor the server. | Create the account again in the same namespace, with the same name, its credentials and its SSH key, or give up. |
| `account ... does not list the server any more` | The server was cancelled or deleted at the ISP, or the account's rights do not reach it. Nothing can be erased there. | Where it comes back, meshi goes on by itself. Where it is gone for good, give up. |
| `the way into the rescue system needs ...` | The account has no SSH key, the server no IPv4 address, or a Hetzner Cloud account does not [trust a rescue system's first host key](accounts.md#a-rescue-systems-first-host-key). | Mend what it names. |
| The rescue system does not answer, or does not let meshi in | As for an [`acquire-rescue`](#an-operation-failed). The server is off between the tries. Each try restarts it, and may start the cluster's system for some minutes. | See to the server at the ISP. |
| `the server was not switched off: ...` | The ISP refused to switch it off, or does not say whether it is off. Then meshi cannot be sure that the old node does not run. | Switch the server off at the ISP. Where the ISP does not tell the power, give up once you made sure of it. |
| `the system that runs on the server lets meshi in, and may be somebody else's; what is there could not be read (...), so meshi does nothing to the server` | The system that runs takes meshi's login, as with [a login of the server's own](hosts.md#a-server-with-a-login-of-its-own). A cluster's with Talos takes none. | Look what runs there. Where it may go, switch the server off: then nothing speaks against the rescue system. |
| `nobody could ask the system that runs on the server whose it is, so meshi does nothing to the server: ...` | The server has a login of its own, and meshi has nothing to log in with: the account has lost its SSH key, or the Secret of the login is gone. | Mend what it names; or switch the server off, as above. |
| `a person gave up, and took that back` | `giveUp` was set and then `false` again. | Nothing: the next try goes on. |
| `disk ... was erased, and the look after that finds something on it` | Somebody wrote to the disk in the rescue system right after the erase. | As for `somebody has written to it since`, below. |
| `not all disks of ... could be erased: /dev/sda: it cannot be written: Input/output error; the others are erased` | The disk takes no zeros, or does not read back empty. While the others are still being erased, the message names it by its serial number. | Have the ISP replace the disk, then the next try goes through and holds the host for the one that is gone; or give up. |
| `/dev/sda was erased, and somebody has written to it since`, or that something uses a disk | Somebody works on the server in the rescue system. meshi does not erase again what somebody put there. | Leave the rescue system alone. Where something was written to a disk that was erased, take it away (`wipefs -a`, and zeros over the first and the last MiB), or give up. |
| `the MeshiHostDisks CRD in the cluster (...) is older than meshi and does not know status.claimed.erase` | meshi cannot write down how far the erase is, so it erases nothing. | [Upgrade meshi's CRDs](install.md#crds-and-new-fields). |
| The try ended after 72 hours | A disk does not answer any more, and its erase never ends. | Have the ISP look at the disk, or give up. |

To give up means that nobody erases the disks: the claim ends, and the host is `Held` with
what is known of them ([how](hosts.md#when-a-give-back-does-not-get-through)).

A host with `spec.consumerRef` and without `spec.giveBack` was never ordered back. A
machine that is gone orders nothing any more ([a claimed host says that its machine is
gone](#a-claimed-host-says-that-its-machine-is-gone)), and meshi erases nothing for that: a person
[writes the order](hosts.md#giving-a-claimed-host-back). `kubectl delete` of such a host, or of
its account, waits for that too.

## Inspections

An inspection's error is in the host's `status.inspection.lastError`,
its `Inspected` condition and `status.lastOperation`.

### The host key changed

For a server without a [login of its
own](hosts.md#a-server-with-a-login-of-its-own), the message is:

```
inspecting 203.0.113.11:22: the SSH host key differs from the recorded one:
the server answers with SHA256:Xb9..., the first inspection recorded SHA256:4fQ...;
refusing to log in (if the server was reinstalled, make meshi forget the recorded key:
with meshi host forget-key, or on Kubernetes by clearing hostKey and loginHostKey in status.inspection of its MeshiHost)
```

The server presents another SSH host key than at its first
inspection. meshi refuses it every time; it never accepts a changed
key by itself.

- **The server was reinstalled** (by you, by ump, from Robot or the
  Cloud Console): a new key is expected. Check it on the server through
  a channel you trust (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`
  and the other `ssh_host_*_key.pub` files; the fingerprint meshi shows
  is one of them).
- **The server is in a rescue system,** which somebody booted. That has a
  host key of its own. Leave the recorded key as it is, and inspect again
  once the server runs its own system.
- **The server was in a rescue system when its key was recorded.** An
  earlier meshi recorded the key of such a system. meshi now keeps none of a
  system that runs from memory, but not every system can tell that, for
  example a rescue system while one of the server's disks is mounted there.
  The message of the operation that recorded the key then ended with `the
  server cannot tell whether it runs from memory, as a rescue system does:
  meshi recorded its host key`. The system with that key is gone: check the
  new key, and delete the old one.
- **Nothing was reinstalled, and there was no rescue system:** do not go
  on. Something may be between meshi and the server; find out what.

When you trust the new key, delete the recorded fingerprint, the only
supported way to reset it, and inspect again. On Kubernetes:

```console
$ kubectl -n default patch mhost robot-main-2345678 --subresource=status --type=merge \
    -p '{"status": {"inspection": {"hostKey": null, "loginHostKey": null}}}'
$ curl -sS -X POST http://localhost:8080/api/v1/hosts/default/robot-main-2345678/actions \
    -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -d '{"action": "inspect"}'
```

`--subresource` needs kubectl 1.24 or newer. Without Kubernetes, a
command of meshi's does what the first line does, and says which key it
was; **Inspect** in the UI does the rest:

```console
$ meshi host forget-key default/robot-main-2345678
```

It refuses while an operation runs on the server, which may log in with
that key. The next inspection records the key it finds, unless the
server [runs from memory](accounts.md#host-keys).

**A server with a login of its own** says instead that `this host's login
was set for SHA256:4fQ...`. That key is the one somebody confirmed. Check
the new key in the same way, then [set the login
again](hosts.md#a-server-with-a-login-of-its-own): the dialog shows both
keys and asks whether the server was reinstalled. A new system often has a
new password too. A login that was set while the server was in a rescue
system ends in this way with the next restart. `meshi host forget-key`
does not help there, and says so:
`the login of default/robot-main-2345678 names its host key: set the login
again with the new key, or remove it`. If nobody confirmed a key for the
login, the message is the first one, and the commands above are right: the
key is in `status.inspection.loginHostKey` then, and they clear both.

For a server that presents an SSH host certificate, meshi records the
fingerprint of the certificate's key, so renewing the certificate
causes no mismatch. A host whose certificate fingerprint an earlier
meshi recorded gets one `HostKeyMismatch` after the upgrade: check the
key and clear the recorded one once.

### The inspection fails

| Message contains | Cause | Fix |
|---|---|---|
| `connecting: dial tcp 203.0.113.11:22: connect: connection refused` | Nothing listens on the port: SSH on another port, or the server is in a rescue system or off. | Set `inspection.port`; check the server; [a host left in the rescue system](#a-host-left-in-the-rescue-system). |
| `connecting: dial tcp 203.0.113.11:22: i/o timeout` | A firewall drops the connection (the Robot firewall, a Cloud Firewall, the server's own), or the server is off. | Allow SSH from the cluster's egress addresses. |
| `the server does not hold the account's key SHA256:...: add the account's public key (on the account's card) to meshi-inspect's authorized_keys, ...` (reason `LoginRefused`) | The server does not accept the key for that user: the public key is not in the user's `authorized_keys`, the user is another one, or a `from=` restriction does not match the address meshi comes from (behind NAT, the NAT's address). | Authorize the key for the user `inspection.user` names ([setup](accounts.md#2-authorize-it-on-the-servers)); check the server's `sshd` log for the reason. Or, as the message goes on, give the server [a login of its own](hosts.md#a-server-with-a-login-of-its-own), or look at it [through the rescue system](hosts.md#acquiring-through-the-rescue-system), which restarts it. |
| `the server refused the password`, or `the server refused the key and the password` (reason `LoginRefused`) | The password in the account's password Secret, or that of the server's own login, is not the user's, or the user may not log in with a password: for `root`, OpenSSH's default `PermitRootLogin prohibit-password` refuses every password. meshi tried the key first where there is one. | Correct the password ([the account's](accounts.md#a-password-instead-of-a-key-or-as-well), or [the server's own login](hosts.md#a-server-with-a-login-of-its-own)), or allow password logins for the user. The automatic inspection tries again only after an hour; inspect on request once it is fixed. |
| `the server took none of meshi's ways to log in (it offers publickey); it takes no password logins` | The account has a password only, and the server takes keys only (`PasswordAuthentication no` and `KbdInteractiveAuthentication no`). `it takes no key logins` is the other way round. | Give the account a key, or let the server take passwords. |
| `the server asks for more than the password (a second factor, or a new password), which meshi does not answer` (reason `LoginRefused`) | The server asks a second question after the password: for an OTP, say, or for a new password, as this one must be changed first. meshi answers the password once and nothing more. The password may well be right: the server did not say. | Log in by hand to see what it asks. A second factor: let meshi's user log in with the password alone, or give the account a key; do not replace the password for this. A new password: as in the next row. |
| `the server wants this password changed at the first login, which meshi does not do: log in once by hand, set a new password, and enter that one` (reason `LoginRefused`) | The password is right, but it must be changed before it is good for anything else. The server let meshi in and ran none of its commands. The first password of a new server can be such a one. | Log in once by hand and set a new password. Then enter that one: as [the server's own login](hosts.md#a-server-with-a-login-of-its-own), or as [the account's password](accounts.md#a-password-instead-of-a-key-or-as-well). The account has one password for all its servers, so the others need the new one too; or give the account a key. The automatic inspection tries again only after an hour; inspect on request once it is fixed. |
| `a password goes only to a recorded host key, and meshi has recorded none for this server` (reason `HostKeyUnknown`) | The account has a password only, and no inspection has recorded the server's host key yet, or it was cleared after a reinstall. meshi did not connect: it sends a password only to a host key it knows. | Give the account a key for the first inspection and check the recorded fingerprint against the server before the password is used ([host keys](accounts.md#host-keys)); or enter the password as [the server's own login](hosts.md#a-server-with-a-login-of-its-own), where you confirm the host key; or set `inspection.passwordToNewHostKey: true` on the account, knowing the risk ([host keys and passwords](security.md#ssh-inspection)). |
| `the server refused the key ...; the password was not sent` | The key was refused, and the password stayed with meshi because no host key is recorded for the server. | As above: a key the server takes, or `passwordToNewHostKey`. |
| `what the server said holds the password, so meshi does not show it` | What the server said after meshi sent it the password (its error output, why it hung up or ended the command) holds the password: the server sent it back, or the password is so short that it turns up in ordinary text. meshi shows none of it. The reason stays (`LoginRefused`, ...). | Find out why the server sends the password back; if you do not trust it, change the password on the account's other servers and in its Secret, and inspect that server no more with it. A password of a few characters: make it longer. |
| `meshi leaves out what the server said: for a login with a password, it shows that only from a connection in which the password went to the server` | The account has a password, and meshi did not send it in this connection: the key logged in, or the connection failed before the login. meshi then shows nothing the server said, whatever it was ([security](security.md#ssh-inspection)). | Read the server's `sshd` log, or log in yourself with `ssh -v` to see what it says. |
| `meshi leaves out what the server said: it may know a password that this login does not send` | The server has a login of its own, and the account has a password, which this server may know too. Or it is the look before an [install that keeps the data](hosts.md#keeping-the-data), which uses the account's key and no password. meshi then shows nothing the server said, whatever it was ([security](security.md#ssh-inspection)). | As above. |
| `the server's error output is longer than meshi keeps, so meshi does not show it` | The script failed, and the server's error output after a password login passed the 4096 bytes meshi keeps. For an account with a password, meshi shows none of it then, as a password could be cut in two at the limit. | Look at the server: run the script ([what an inspection runs](accounts.md#what-an-inspection-runs)) yourself. |
| `the server's answer holds the password; meshi records none of it` | What the server answered (a CPU or disk model, a serial, an interface name), in any letter case, holds the password, or the password is so short that it turns up in ordinary output. meshi records none of it. | As above. |
| `no SSH handshake in time` | Something accepted the connection but did not speak SSH within 60 seconds. | Check what listens on the port. |
| `the inspection script did not finish in time` | The commands took more than 60 seconds (a hung disk can stall `lsblk`). `the acquisition script did not finish in time` is the same for an `acquire`, which has 3 minutes. The look at the disks after it has a time of its own ([not looked at](#not-looked-at)). A server that breaks the SSH protocol, or sends far more than the script does, ends like this too ([security](security.md#ssh-inspection)). | Look at the server. |
| `the server's answer describes more hardware than meshi keeps of a host` | What the server says it has (disks, interfaces, models, serial numbers) is larger than the 256 KiB meshi records of one host. No real server says that much. meshi records none of it. | Find out why the server answers so: run the script ([what an inspection runs](accounts.md#what-an-inspection-runs)) yourself. |
| `the host has no IPv4 address to inspect` | meshi logs in at the host's IPv4 address only; an IPv6-only server cannot be inspected. | None within meshi. |
| `account robot-main has no inspection settings (spec.inspection)` | An `inspect` or `acquire` requested by annotation on an account without inspection (the API refuses such a request with `422`), for a host without a login of its own. | [Set up SSH inspection](accounts.md#ssh-inspection), or give the server [a login of its own](hosts.md#a-server-with-a-login-of-its-own). |
| `... runs a system meshi installed, which lets in ump with the account's key only` | meshi installed the server's system, which lets its administrator in with the account's key only, and the account has a password only ([logging in to an installed server](hosts.md#logging-in-to-an-installed-server)). | Give the account the key the install used. |
| `the server does not hold the account's key SHA256:...`, for `ump's authorized_keys`, on a server meshi installed | The account's key changed after the install: meshi puts the new one on no installed server. | Put the account's new public key in the administrator's `authorized_keys` on the server. |

Problems with the key or the password Secret fail every inspection of
the account:

| Message contains | Cause | Fix |
|---|---|---|
| `reading the inspection secret default/robot-main-ssh: secrets "robot-main-ssh" not found` | `inspection.sshKeyRef` names a Secret that is not in the account's namespace. | Create it, or correct the name. |
| `the inspection secret default/robot-main-ssh has no ssh-privatekey` | The Secret holds the key under another name. | Store it under `ssh-privatekey` ([SSH inspection](accounts.md#3-store-the-key-in-a-secret)). |
| `the ssh-privatekey of secret default/robot-main-ssh is no usable private key (a key with a passphrase is not)` | The key has a passphrase, or is not a private key meshi can read. | Store a key without a passphrase. |
| `the inspection secret default/robot-main-root-password has no password` | `inspection.passwordRef` names a Secret that holds the password under another name, or nothing. | Store it under `password` ([SSH password Secret](reference.md#ssh-password-secret)). |
| `the password of secret default/robot-main-root-password is empty` | The Secret's `password` holds only a line break. | Store the password. |

The API refuses a key with a passphrase when you send it; a Secret you
create yourself is checked when an inspection reads it, and by the
account controller, which says what is wrong in the account's
`status.ssh` ([below](#the-account-shows-no-ssh-key-or-says-why-not)).

### The login of one server does not work

A server with a [login of its
own](hosts.md#a-server-with-a-login-of-its-own) is logged in to with that,
and not with the account's settings. Besides the messages above, there are
these:

| Message contains | Cause | Fix |
|---|---|---|
| `the Secret robot-main-2345678-login of this host's login is not there: set the login again` | The Secret with the password or the private key is gone: somebody deleted it, a backup without it was restored, or it was never made with kubectl. | [Set the login](hosts.md#a-server-with-a-login-of-its-own) again. |
| `the Secret robot-main-2345678-login is not for this login: ...` | The user, the port, the kind or the host key in the host's `spec.login` was changed without the Secret, or the text in a Secret of your own has a mistake. meshi sends the password to no login but its own. | Set the login again. For a Secret that you made, put the text from the message into its key `login`. |
| `the Secret robot-main-2345678-login has no password`, or `has no ssh-privatekey` | A Secret that you made has the value under another name, or it is empty. | Store it under that name ([the login's Secret](reference.md#host-login-secret)). |
| `the Secret robot-main-2345678-login is one meshi writes for itself ...` (reason `SecretNotAllowed`) | The Secret carries the label `meshi.zhurko.de/system-secret`. | Make it without the label. |
| `the server does not take the private key of this host's login for root: set the login again` | The server refused the private key: it has not got the public half for that user, or the user is another one. | Set the login again with the right user and key. |
| `this host's login was set for SHA256:...` (reason `HostKeyMismatch`) | The server shows another host key than the one somebody confirmed. | [The host key changed](#the-host-key-changed). |
| `the host's login uses the account's key, and the account has none` | The login is for the account's key, and that is gone. | Give the account a key, or set the login again with a password or a private key. |
| `the account's password could not be read, so meshi could not tell whether the server's answer holds it: ...` | The account has a password, and its Secret is gone or cannot be used. This login does not send that password, but the server may know it. meshi records nothing it cannot search for the password, so it did not log in. | Correct the account's password Secret, or take the password out of the account. |

Setting a login fails like this:

| Answer | Cause | Fix |
|---|---|---|
| `a password needs hostKey: it goes only to a host key that somebody confirmed` (kubectl) | `spec.login` has `auth: Password` and no `hostKey`. | Add the server's host key ([which one](hosts.md#the-servers-host-key)). |
| the dialog cannot read the host key: `nothing answered on port 22 within 10 seconds`, `the server refuses connections on port 22`, `what answers on port 22 did not show an SSH host key` | SSH is on another port, the server is off, or a firewall is in the way: the server's, the ISP's, or a [network policy](helm.md#network-policy) of the cluster that does not know the port. | Type the right port, or let meshi through. A login with a password cannot be set without the key. |
| `409`, `the Secret robot-main-2345678-login was not made by meshi: change it there, or delete it` | Somebody made the Secret with kubectl. meshi does not write over it. | Change it with kubectl, or delete it and try again. |
| `409`, `... has inspect, asked for by alice; wait for it` | An operation is asked for or runs on the host. It may log in. | Wait for it, or cancel it. |
| `409`, `... is not listed by its account any more, and its address may be another server's by now` | The host is `Missing`. | [Hosts are Missing](#hosts-are-missing). |
| `500`, and the message names the MeshiHost CRD | The cluster's CRDs are older than meshi and do not know `spec.login`. | [Upgrade the CRDs](install.md#crds-and-new-fields). |

**The login is gone, and nobody removed it.** meshi removes it after an
install and when the host is archived ([when meshi removes the
login](hosts.md#when-meshi-removes-the-login)). In the audit log, the
event of the install says `login`: `removed`; an archive in the UI or with
the API has an event of its own.

### The server refuses meshi's new key

After **New key…** (or `POST .../ssh-key`), inspections fail with
`the server does not hold the account's key SHA256:...` (reason
`LoginRefused`) on servers that have only the old public key: meshi
logs in with the new key alone, and it removes nothing from the
servers and adds nothing to them. Put the new public key (the
account's card, or `status.ssh.publicKey`) into the user's
`authorized_keys` on each server, and remove the old line. Compare the fingerprints: `ssh-keygen -lf
~/.ssh/authorized_keys` on the server lists those of every key in the
file, and the card shows the account's.

The answer of the request, and so the card, shows the new key at once.
The account's `status.ssh` shows it once the account controller has
read it, usually within seconds; until then the card may say
`reading the key…`, never the key meshi made before.

### The account shows no SSH key, or says why not

The account's card shows the public key of the Secret
`spec.inspection.sshKeyRef` names, from `status.ssh`. `reading the key…`
means the account controller has not read it yet: after a change to the
account it does within seconds; a Secret you changed with kubectl shows
after the account's next reconcile (within its sync interval; at once on
**Sync now** or a change to its spec or annotations; a paused account's
only on such a change or when it is resumed). `status.ssh.message` says why meshi cannot use the key:

| `status.ssh.message` | Fix |
|---|---|
| `secret robot-main-ssh is not there` | Create it in the account's namespace, or correct `sshKeyRef`. |
| `secret robot-main-ssh is one meshi writes for itself (label meshi.zhurko.de/system-secret); an account cannot use it` | Name a Secret of your own. |
| `secret robot-main-ssh is a Secret that meshi made for a host (label meshi.zhurko.de/host); an account cannot use it` | Name another Secret: this one is for a single server. |
| `secret robot-main-ssh has no ssh-privatekey` | Store the key under `ssh-privatekey` ([SSH inspection](accounts.md#3-store-the-key-in-a-secret)). |
| `the ssh-privatekey of secret robot-main-ssh is protected by a passphrase; meshi needs a key without one` | Store a key without a passphrase (`ssh-keygen -p -N '' -f ./meshi-inspect` removes it from a copy). |
| `the ssh-privatekey of secret robot-main-ssh is no private key meshi can read (OpenSSH or PEM; ed25519, ECDSA or RSA)` | Store a private key in one of those forms, not the public one. |

When meshi cannot read the Secret at all (it may not read Secrets in
the namespace, or the API server is away), `status.ssh` stays as it
was, and meshi's log says why.

### Auto inspection skips a host

With `inspection.auto`, meshi inspects a host by itself only when it is
listed, on, has an IPv4 address, has had its details read (it is not
`Pending`), has no facts from an inspection yet, is not archived, is not
claimed, is not [held](hosts.md#held-hosts-and-release), has no
operation request waiting, does not wait for an
[acquisition](accounts.md#acquisition) (its condition `Acquired` is not
`False`; the acquisition reads the hardware too), did not have its server
there before the account's acquisition was turned on
(`status.acquisition.arrival` is not `Before`), and its last
inspection did not fail within the hour. The account's syncs ask for
these inspections, so a host that meets the conditions is inspected
after the next sync. A host without an IPv4 address (an IPv6-only Cloud
server) cannot be inspected at all. For a host whose last inspection
failed, request an inspection by hand to see the error at once rather
than in an hour. A held host is not inspected by itself before someone
releases it, and a [server that was there
before](concepts.md#servers-that-were-there-before) not before somebody
has looked at it; you can ask for an inspection of both all the same.

### The serial numbers or the UUID are empty

An inspection reads the machine's and the board's serial numbers and
the system UUID from `/sys/class/dmi/id`, whose files
`product_serial`, `product_uuid` and `board_serial` only root may read.

| What you see | Cause | Fix |
|---|---|---|
| No `dmi`, no `firmware` and no disk `wwn` on a host inspected before an upgrade of meshi | The facts are from an inspection made before meshi read these. With `auto`, meshi inspects a host only until it has facts from an inspection, so it does not inspect this one again by itself. | Request `inspect` on the host ([operations](hosts.md#operations)). |
| `status.hardware.dmi` has the maker and model but no `systemSerial`, `systemUUID` or `boardSerial` | The login user is not root: `inspection.user`, or on a server meshi installed the profile's administrator. The rest is read as usual. | Nothing, if you keep the dedicated user ([security](security.md#ssh-inspection)); log in as root only where you want these. |
| One field is missing, as root | The maker left a placeholder there (`To Be Filled By O.E.M.`, `Default string`, `Not Specified`, `System Serial Number`, `0123456789`, a UUID of zeros or Fs), which meshi leaves out. | Nothing: the firmware has no value for it. |
| No `dmi` at all after a recent inspection (`firmware` is there) | The server's firmware has no SMBIOS tables (some virtual and ARM machines), or every value was a placeholder. | Nothing. |

### Not looked at

The **Disks** panel of a host says `not looked at`, or that the last look
failed. The reason is in `status.disks.reason`:

```console
$ kubectl -n default get mhost robot-main-2345678 -o jsonpath='{.status.disks.word}: {.status.disks.reason}{"\n"}'
NotLooked: not root: the look needs root or sudo without a password
```

A look that fails fails nothing else: the inspection or the acquisition
it belongs to is `Succeeded`, and its hardware is recorded. What an
earlier look found stays beside the reason
([hosts](hosts.md#what-is-on-the-disks)).

| What you see | Cause | Fix |
|---|---|---|
| No `status.disks`, and the panel says that nobody has looked yet | No inspection or acquisition has gone through since meshi looks at disks. With `auto`, meshi inspects a host only until it has its hardware, so it does not inspect one again by itself that had it before the upgrade. | Request `inspect`, **Look at the disks** in the panel. |
| `not root: the look needs root or sudo without a password` | The login user is not root, and `sudo -n` gives it no rights: `inspection.user`, or on a server meshi installed the profile's administrator. | Nothing, if you keep the dedicated user ([security](security.md#ssh-inspection)); log in as root where you want to see the disks, or look [through the rescue system](hosts.md#acquiring-through-the-rescue-system). |
| `the look did not end within 60 seconds`, or `3 minutes` in the rescue system | Something on the server does not answer, such as a failing disk. | Look at the server's kernel log, then try again. |
| `the server refused the look, or the connection to it ended` | The server ran no second command on the connection, or the connection broke. meshi does not repeat what the server said. | Look at the server's `sshd` log, then try again. |
| `its answer could not be read: section ..., line ...` | A program on the server answers otherwise than ump expects. The reason never repeats what it said. | [Tell us](#asking-for-help) the reason, the server's system and its version. |
| `its answer could not be read: the output ends in the section ..., before its end` | The script did not run to its end: something on the server ended it, or, with `none`, it never started (a forced `command=` in `authorized_keys`). | Look at the key's line in `authorized_keys`, then try again. |
| `the server's answer is longer than 1 MiB` | The server names more than any real one. meshi keeps nothing of it. | Find out why the server answers so. |
| `the server's answer holds the password; meshi records none of it` | As for [an inspection](#the-inspection-fails): a name on the disks holds the password, or the password is so short that it turns up in ordinary names. | A longer password, or another name. |
| `the server does not run Linux: ...` | The look is for Linux only. | Look through the rescue system, with `acquire-rescue`. |
| `the system's root is not in memory: ...` | After an `acquire-rescue`: the system that answered is no rescue system, so meshi started and mounted nothing. | Check at the ISP what the server booted, then try again. |
| `ump is installing a system on the server at this moment: ...` | After an `acquire-rescue`: ump's installer runs in the rescue system, so its disks are left alone. | Wait until the install has ended, then try again. |
| `the password could not be read, so meshi could not tell whether the answer holds it` | After an `acquire-rescue` where the account or the [server's own login](hosts.md#a-server-with-a-login-of-its-own) has a password: its Secret is gone or could not be read, so meshi could not check that the answer does not hold it. meshi's log says which. | Correct the account's password Secret, or set the server's login again. |
| `the server answered another look than meshi asked for` | The answer says that it comes from a rescue system where meshi asked the server's own system, or the other way round: something on the server answers in the place of the look. meshi keeps nothing of it. | Find out why the server answers so. |
| `meshi could not store what the look found` | The store refused or lost the write; the log has the error. With `is forbidden` there, meshi lacks rights that this version needs: `rbac.create` is `false`, or the Roles are your own. | With `is forbidden`, give meshi the chart's rules ([rights](helm.md#rights)), then request `inspect`. Otherwise look at meshi's log, and try again. |
| In the UI or the API: `what the last look found was written by another version of meshi, and this one cannot read it` | meshi was downgraded. | Request `inspect`: this meshi looks again. |

## OS profiles

### The published profiles do not show

The page **OS profiles** says above the list what went wrong, and so
does `error` of `GET /api/v1/osprofile-catalogue`. meshi reads the list
from ump's storage, `https://ump.zhurko.de/dl` unless `ump.storage` says
otherwise. It asks again a minute after a failure at the earliest, when
someone looks.

| What you see | Cause | Fix |
|---|---|---|
| `no such host`, `connection refused`, `did not answer in time` | meshi's pod does not reach the storage: a NetworkPolicy, a firewall, no internet, a wrong name | Let meshi out to the storage ([network policy](helm.md#network-policy)); behind an outbound proxy give meshi's container `HTTPS_PROXY`; or set `ump.storage` to a mirror it reaches ([the storage](profiles.md#the-storage)) |
| `certificate signed by unknown authority` | the storage, or a proxy in between, has a certificate meshi's image does not trust | Give the mirror a certificate of a public authority |
| `HTTP 500`, or another status | the storage answers with an error | Open `<storage>/profiles/index.json` yourself |
| an error that says the index is none, or too large | the address answers with something else, such as an HTML page | Set `ump.storage` to the folder that holds `profiles/` |
| "this is the built-in list of this meshi's ump" | the storage has no `profiles/index.json` (`404` or `403`) | Nothing, if you expect it; a mirror needs the file for a list of its own |
| The list is old | meshi keeps it for an hour | Wait, or restart meshi |
| A profile says "this meshi's ump does not know ..." | the storage is newer than your meshi | Upgrade meshi ([what still works](profiles.md#a-storage-newer-than-meshi)) |
| The profile you look for is not in the first list | meshi does not offer it itself | Open **Other published profiles** |

meshi does not start with a `--ump-storage` that is no `http` or `https`
URL, or that holds an `@` (a user or a password), a `?` or a `#`: the
pod's log names the flag and what is wrong. It does not repeat a URL with
an `@`.

### A profile is not valid

```console
$ kubectl get mosp web -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

| Reason | Cause | Fix |
|---|---|---|
| `Invalid` | ump does not take the profile; the message says what is wrong, often with the line: a field ump does not know, a key that is there twice, a layout it cannot build, an entry the storage does not have | Correct the text. **Check** in the UI says what ump thinks before you save |
| `Invalid`, `... gave no key` | the keys of a user are only `local`, which means nothing in meshi | Use `ump`, the SSH key of the host's account, or a whole public key line ([keys of users](profiles.md#keys-of-users)) |
| `Invalid`, with `meshi has no SSH agent`, `meshi reads no files` or `meshi has no named keys` | a key reference that works on ump's command line only | Write the whole public key line |
| `Invalid`, with `is not the profile's name` | the text has a `name:` other than the object's | Leave `name:` out |
| `Invalid`, with `takes no YAML aliases`, `at most 65536 bytes` or a word on the `target` of a disk layout | the profile is beyond what meshi reads, though ump's command line takes it | Write the entry out, or make it shorter ([limits](profiles.md#limits)) |
| `StorageUnavailable` (`Valid` is `Unknown`), with the storage's error | the profile names entries of the storage, and the storage does not answer | As above; meshi tries again every minute. Or write the entries out in the profile |
| `StorageUnavailable`, with `entries that this meshi's ump cannot read` | the storage is newer than your meshi: one of its files of named entries holds something meshi's ump does not know. On a mirror, the file may be broken as well, or beyond what meshi reads: 256 KiB, YAML aliases, a repeated key | Upgrade meshi; or write the entries out in the profile; or correct the mirror's file |
| No condition, or the UI stays at `checking…` | the profile is in a namespace meshi does not watch, or no meshi is the leader | See `--watch-namespaces`, and the log of the leader |

### meshi does not stay up after an upgrade

The log ends with `failed to wait for meshiosprofile caches to sync`, or
with `failed to wait for meshihost caches to sync` and `MeshiHostDisks`
in the same line, two minutes after each start. meshi cannot read
objects of the kind `MeshiOSProfile` or `MeshiHostDisks`, for one of two
reasons:

- **The CRD is missing.** With `crds.install: false`, the chart leaves
  the CRDs to you. Apply `files/crds/*.yaml` of the chart's version
  ([CRDs and new fields](install.md#crds-and-new-fields)). This fails
  when it is missing:

  ```console
  $ kubectl get crd meshiosprofiles.infrastructure.cluster.x-k8s.io meshihostdisks.infrastructure.cluster.x-k8s.io
  ```
- **meshi may not read them.** With `rbac.create: false`, or with Roles
  of your own, the rights are yours to add
  ([rights](helm.md#rights)). The log then has lines with `is
  forbidden` before, and this says `no`:

  ```console
  $ kubectl auth can-i list meshiosprofiles.infrastructure.cluster.x-k8s.io \
      --all-namespaces --as=system:serviceaccount:meshi-system:meshi
  ```

  Ask the same of `meshihostdisks`. The user after `--as` is the
  ServiceAccount of meshi's pod. With
  `watchNamespaces`, ask for each of them (`--namespace infra`) instead of
  `--all-namespaces`.

## API and UI

### The UI does not sign in

A new release of the chart asks for a user name and a password: its first
administrator is `admin`, and the one-time password is in the Secret
`meshi-auth-bootstrap` ([sign in](install.md#sign-in),
[a lost one](authentication.md#lost-bootstrap-password)). Where the page
asks for a token, test the token outside the browser first:

```console
$ TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
$ curl -sS -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/info
{"version":"v0.1.0","role":"admin","authMode":"token","defaultNamespace":"default","namespaces":["default"],"multiNamespace":false,"readOnly":false,"principal":{"name":"token:admin","kind":"Token","method":"token","mfa":false},"auth":{"sessions":false,"methods":["token"]}}
```

Without Kubernetes, the first line is `TOKEN=$(meshi token show admin)`.
When that says that the role has no token, people sign in there with accounts
of their own ([the first sign-in](install.md#the-first-sign-in)), and `meshi
token rotate admin` makes a token for a script.

| Symptom | Cause | Fix |
|---|---|---|
| `401` with the token from the Secret | The token was pasted still base64-encoded (without `base64 -d`), with extra characters, from another installation, or it was rotated since. | Read it again with the command above. |
| There is no Secret `meshi-api-tokens` | A new release accepts no shared token. | [Turn tokens on](install.md#a-token-for-scripts) for a script; people sign in as `admin`. |
| There is no Secret `meshi-auth-bootstrap` | The first sign-in is done, the 24 hours are over, or users of an earlier release are there. Or a role binding gives `user-admin` to somebody (`kubectl -n meshi-system get mrb`, or `api.auth.roleBindings`): meshi makes no first administrator then, and its log says `this is not a fresh installation`. Or the release has the shared tokens: the notes of the install say which, `helm get notes meshi -n meshi-system`. | [Lost bootstrap password](authentication.md#lost-bootstrap-password), or [what the notes say](helm.md#how-people-sign-in). For a binding that was left behind: [installing again](install.md#installing-again). |
| `401` with every token | The role's token file is empty, missing or too short: the role is off. meshi logs `token file not found; the role is off`, `token file is empty; the role is off`, or, as an ERROR, `token file admin has 20 characters; at least 32 are required; the role is off`; at startup without any token, `no API token is set; every API request is refused until one is`. | Check that the Secret `meshi-api-tokens` has `admin` and `viewer` keys of at least 32 characters (`openssl rand -hex 32`) and is mounted at `--tokens-dir`. |
| `401` right after a rotation | Kubernetes updates the mounted Secret within a minute or two; meshi reads the files again at most every 5 seconds, and after `meshi token rotate` that is all the wait there is. | Wait, then try the new token. |
| The UI says `The API did not accept the token any more. Sign in again.` | The token was rotated or its role turned off while the UI was open: the event stream ended and its reconnect got `401`. | Sign in with the current token. |
| `421 misdirected_host`: `meshi does not serve the host "meshi.example.com"; use one of the names in --allowed-hosts` | meshi answers only its own names: the Service's, `localhost`, the chart's Ingress hosts, the host of `publicURL` and `api.allowedHosts`. A new Ingress host, or an Ingress or proxy the chart does not render, is not among them. | Add the name to `api.allowedHosts` (or `ingress.hosts`) and upgrade. |
| `429 too_many_failures` for everyone behind the Ingress | 30 failed sign-ins in 10 minutes from one address lock that address out for the rest of the window. Without `api.trustedProxies`, every request seems to come from the Ingress controller, so one person's typos lock out everyone. | Set `api.trustedProxies` to the Ingress controller's pod addresses, so meshi takes the client's address from `X-Forwarded-For`; then wait `Retry-After`. |
| `503 auth_unavailable`, or the UI says `meshi cannot check sign-ins right now; retrying` | meshi cannot read its keyring, or a busy replica has too many password checks running. Sessions stay; shared tokens keep working. | Check meshi's log and the Secret `meshi-auth-keyring` ([the identity provider is down](authentication.md#the-identity-provider-is-down) and [rotating the keyring](authentication.md#rotating-the-keyring)). |
| No answer, or a connection error | The port-forward ended, or the Ingress does not reach meshi. | Start the port-forward again; check the Ingress and its Service. |
| The UI asks for the token in every new tab | Without sign-in sessions the token is kept per tab (`sessionStorage`) and goes when the tab closes. | Nothing: that is on purpose. With `api.auth.publicURL`, a sign-in holds for every tab; over `http` a new tab takes a local user's from one that is open. |
| A page says the web UI was not built into this binary | A development build made without `make ui-build`. | Use a release image, or build the UI first ([development](development.md)). |

### Helm says that meshiusers or clusterroles are forbidden

```
Error: INSTALLATION FAILED: ... clusterroles.rbac.authorization.k8s.io "cluster-admin" is forbidden:
User "deployer" cannot get resource "clusterroles" ... at the cluster scope
Error: INSTALLATION FAILED: ... meshiusers.auth.meshi.zhurko.de is forbidden:
User "deployer" cannot list resource "meshiusers" ... in the namespace "meshi-system"
```

The chart asks the cluster whether a release is new
([how people sign in](helm.md#how-people-sign-in)), and whoever runs Helm may
not look at what it asks for: a ClusterRole that every cluster has, meshi's
users, or its role bindings (`meshirolebindings`). Nothing was installed. Say
how people sign in, and the chart does not ask:

- `--set api.auth.signIn=two-factor` for a new release, when the installer
  may make ClusterRoles. People's sign-in brings three; without that right
  the install ends with `could not get information about the resource
  ClusterRole "meshi-auth-admin"`, and makes nothing either.
- `--set api.auth.signIn=token`, the shared tokens, for an installer with
  rights in [its namespaces only](install.md#restricting-meshi-to-namespaces).

Or give the installer `get` on `clusterroles`, and `list` on `meshiusers` and
`meshirolebindings` in meshi's namespace.

### Sign-in with sessions fails

People sign in with an identity provider or as local users. [Authentication](authentication.md#troubleshooting)
lists every sentence of the sign-in page and every API answer with what
to check; the common cases, and further down those of [a meshi with a
database](#the-first-sign-in-does-not-work):

| Symptom | Cause | Fix |
|---|---|---|
| The sign-in page offers only the token and `If you have an account, sign in at https://meshi.example.com` | The page is open at another address than `publicURL` (a port-forward, another Ingress host). Sessions belong to the host of `publicURL`. | Open `publicURL`. |
| The sign-in page says `Accounts do not work at this address. They work at http://localhost:8080 on the machine that runs meshi, …` | `publicURL` is an `http` address, which names the computer that opens it, and the page is open under another name or address: an Ingress whose TLS the chart does not know, or a port that is published to the network. | Open that address through a port-forward or a tunnel, or on the machine that runs meshi ([how to get there](authentication.md#sign-in-over-http)). For good: HTTPS in front, and `publicURL` with that address. |
| `If you have an account, sign in at http://localhost:8080. A tunnel or a port-forward has to have this port on your side.` | The page is open at another port than the one of `publicURL`. | Start the port-forward or the tunnel with that port: `kubectl -n meshi-system port-forward svc/meshi 8080:80`. |
| People cannot sign in at the Ingress of a new release | The Ingress has no TLS for its first host, so the address is still `http://localhost:8080`; the notes of the upgrade say so. | Name the host in `ingress.tls`, or set `api.auth.publicURL` to the `https://` address ([an Ingress](install.md#an-ingress)). |
| `On an http address a sign-in belongs to the tab it was made in. Sign in again in this one.` | Over `http` a local user's session needs a value that only the page has which signed in, and no other tab of this address gave it: all were closed, or the browser does not let tabs talk to each other. Or meshi was updated, and the session is older. | Reload the page and sign in ([sign-in over http](authentication.md#sign-in-over-http)). |
| `page_value_required` in a script | A script signed in over `http` and sent the cookie alone. | Send the `X-Meshi-Page` of the sign-in's answer with it ([API](api.md#credentials)), or use a bearer token. |
| There is no field for a token | No shared token is set, as without Kubernetes until somebody makes one, or `tokens.uiSignIn` is `false`. | Sign in as a person; `meshi token rotate admin` or the chart's `api.auth.tokens.enabled` makes one. |
| `Nobody can sign in here yet: neither users nor a shared token is set up for this page.` | No shared token is set, and people cannot sign in either: `api.auth.publicURL` (`auth.yaml` without Kubernetes) is not set, sets no local users and no provider, or was refused. | Set one of them ([sign-in methods](authentication.md#sign-in-methods)). When it is set, `meshi_auth_config_valid` is 0 and meshi's log says what is wrong with `auth.yaml`. |
| A provider's button says it is unavailable | meshi cannot read the provider's discovery document or keys: a wrong issuer, a private CA meshi does not trust, or a NetworkPolicy without egress to the provider. **Administration → Identity providers** and meshi's log say which. | Correct the issuer or add the CA ([network and private CAs](authentication.md#network-and-private-cas)); with `networkPolicy.enabled`, allow egress to the provider ([the chart](helm.md#network-policy)). |
| `You signed in, but you have no role in meshi.` | No role binding names the person, their email or one of their groups. | Run a test sign-in as the person and grant a role ([test sign-in](authentication.md#test-sign-in)). |
| The provider says the redirect URI is wrong | The callback URL registered at the provider is not meshi's. | Copy the **Callback URL** from **Administration → Identity providers**. |
| `Sign-in failed. Check your user name, password and code.` | A wrong password, user name or code, a locked user, or a code from a phone with the wrong time. The answer never says which. | Look for the user's `auth.login.failure` events in the audit log; a user-admin can **Unlock…** or reset the user ([a locked-out administrator](authentication.md#a-locked-out-administrator)). |
| meshi asks for a code though I just signed in | The page was loaded anew and no other tab of meshi was open, or the sign-in was with a recovery code, with a password alone, or more than 15 minutes ago. The page keeps the proof in its memory only. | Type the code that the app shows now ([asking again](authentication.md#asking-again-for-the-second-factor)). |
| `This code was used already. Wait for the next one.` | Each code works once, also the one of the sign-in. | Wait until the app shows the next one, at most 30 seconds. |
| `The code was not accepted.` though the app shows it | The clock of the phone or of meshi's machine is wrong by more than 30 seconds, it is the code of another entry in the app, or the account is locked after failed attempts. | Set the clock to automatic. A user-admin sees `Locked` in the list of users and can **Unlock…**; it ends by itself after 30 minutes. |
| `meshi got 10 wrong codes in this session, and takes no code in it any more.` | So many wrong codes were typed in this session, by you or by somebody who has it too. Unlocking the account does not change that. | Sign out and in again: the code of the sign-in counts. If it was not you, end the others under **Your sessions**, and change the password. |
| `The identity provider you signed in with is not in auth.yaml any more, …` | The provider was taken out of `auth.yaml`, or has another `id` now, while you were signed in. meshi can ask nobody for your second factor. | Sign out, and sign in in another way or at the provider under its new name. |
| The first tab still waits after **Sign in again** | The new tab was opened in another browser or a private window, or the sign-in took place more than a minute before the page could ask, and `The other tab cannot go on` says why. | Use the button of the dialog again. |
| meshi asks people of a provider for nothing | The provider has no `maxAuthAge`, or tells of no second factor. | Set `maxAuthAge: 15m`; look at the provider's MFA policy and at `amr` in a [test sign-in](authentication.md#test-sign-in). |
| Nobody can manage access | The last user-admin left, was disabled, or lost their binding. | [Nobody can manage access](authentication.md#nobody-can-manage-access). Without Kubernetes, `meshi user enable` and `meshi user reset-password` let a user-admin in again who is disabled, inactive or locked out. |

### Changes are refused with 403

```json
{"error": {"code": "forbidden", "message": "token:viewer does not hold the permission hosts.update in namespace default", "permission": "hosts.update", "namespace": "default"}}
```

You may read the namespace, but not make this change: you signed in with
the viewer token, or your role in that namespace is `viewer` or
`operator` (`operator` may not force, delete hosts or change accounts).
Sign in with a token or as a person with the permission, or ask a
user-admin for a binding ([roles and
permissions](authentication.md#roles-and-permissions)). A host or
account in a namespace you may not read at all answers `404 not_found`,
as if it did not exist, and lists leave that namespace out.

```json
{"error": {"code": "csrf_header_missing", "message": "POST /api/v1/hosts/default/robot-main-2345678/actions without a bearer token needs the header X-Meshi-CSRF: 1"}}
```

A change made with a session cookie, or in auth mode `none` with no
credential at all, must carry `X-Meshi-CSRF: 1`. The UI sends it; a
script behind an authenticating proxy must add it, and a script with a
token sends `Authorization: Bearer` and needs nothing more.

```json
{"error": {"code": "second_factor_required", "reason": "code", "message": "Nothing was changed. This needs a code from your authenticator app from the last 15 minutes. If the page does not ask for it, reload the page and try again."}}
```

The change lets somebody in or gives a right, and meshi wants [a second
factor](authentication.md#asking-again-for-the-second-factor) that is not
old. The page of this meshi asks for it. One that was open during an update
does not know the question yet: load it again. A script that uses the
session of a local user sends `X-Meshi-Factor` ([API](api.md#a-second-factor-again)).

```json
{"error": {"code": "forbidden", "message": "POST /api/v1/hosts/default/robot-main-2345678/actions from another site is refused"}}
```

The browser marked the request as coming from another site or a
sibling host name of the same site (`Sec-Fetch-Site: cross-site` or
`same-site`): a page elsewhere tried to change something in meshi, or a
tool of yours sets that header. meshi refuses such changes
([security](security.md#cross-site-requests)). Serve the UI from
meshi's own host name and use it there.

### The UI does not update live

The UI follows changes through the event stream `GET /api/v1/events`
and falls back to polling when the stream does not work, so changes
appear late instead of at once. The usual cause is a proxy between the
browser and meshi that buffers the answer or closes idle connections.
Check the stream through the same address the browser uses:

```console
$ curl -sSN -H "Authorization: Bearer $TOKEN" https://meshi.example.com/api/v1/events
event: ready
data: {}

: keepalive
```

`event: ready` must come at once and `: keepalive` every 25 seconds. If
nothing comes until the connection ends, the proxy buffers; if the
connection ends after a fixed time, the proxy's timeout cut it.

- **nginx, ingress-nginx:** meshi sends `X-Accel-Buffering: no` on the
  stream, which nginx honors. If you changed the defaults, set
  `proxy_buffering off;` and a `proxy_read_timeout` well above 25
  seconds (ingress-nginx: the annotations
  `nginx.ingress.kubernetes.io/proxy-buffering: "off"` and
  `nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"`).
- **Other proxies and load balancers:** turn off response buffering
  and compression for `/api/v1/events`, and set the idle timeout above
  25 seconds.

### No terminal opens

**There is no button Terminal** on a host's page: [terminals on
hosts](install.md#terminals-on-hosts) are off, you signed in with a shared token, or
your role in the host's namespace is not `admin`. Where the button is grey, it says why
when the mouse is over it.

**`No connection. A proxy between you and meshi may not pass WebSockets.`** meshi
answered the page, but the terminal got no connection. Browsers do not say more. The
page has looked whether terminals are on and whether you still may, so it is most likely
one of the last two here. Ask as below, or look into the browser's developer tools
(**Network**, **WS**), for the answer:

| Answer | Why | What helps |
|---|---|---|
| `404` | terminals are off, or you do not read the host's namespace | `terminal.enabled: true` in `auth.yaml`; the log then says `terminals on hosts are on`. With several meshis on a PostgreSQL server, in [the file of each](install.md#terminals-on-hosts): a balancer leads to any of them |
| `401` | nobody is signed in, or the session ended | sign in |
| `403`, `Terminals are for people who signed in` | it was with a shared token | sign in with an account of your own |
| `403`, `hosts.shell` | your role there is not `admin` | [a role binding](authentication.md#role-bindings) |
| `403` about the `Origin` | the request names another address than `publicURL`, to the letter: `http` for `https`, another name or port | open meshi at its `publicURL` |
| `426`, or a page of the proxy | a proxy took the WebSocket out of the request | [what the proxy needs](install.md#terminals-on-hosts) |

To see whether it is the proxy, ask through it with the cookie of your session,
which the browser's developer tools show. `$COOKIE` is its name, `=` and its value:

```console
$ curl -sS -i --http1.1 --max-time 10 -H "Cookie: $COOKIE" \
    -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
    -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: bWVzaGktdGVybWluYWwtMQ==' \
    -H 'Origin: https://meshi.example.com' \
    https://meshi.example.com/api/v1/hosts/default/robot-main-2345678/terminal
```

`101 Switching Protocols` is the good answer, and after 5 seconds comes `The page did
not say in 5 seconds what to open.` `426` says that the request did not come through
whole. No terminal opens by this. The cookie opens your session: sign out
afterwards.

**The page says why no terminal opened** (in [the API](api.md#a-terminal-on-a-host) it
is `ended` with the `reason` `not-opened`), and what to do. The ones that are asked
about most:

- `You have no authenticator app in meshi.`, or that meshi cannot ask GitHub or Google
  or a provider without `maxAuthAge`: [who gets no
  terminal](authentication.md#terminals-on-hosts).
- `Nobody has confirmed yet that this host key is the server's.` Compare the
  fingerprint with the server's, on the server through a channel you trust (`for k in
  /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done`), then tick it on the page
  (`looked` in the API).
- That meshi knows no host key yet: [inspect](hosts.md#hardware-facts) the host first.
- `The server shows another key than the one meshi knows.` As at an inspection:
  [the host key changed](#the-host-key-changed).
- `This server does not accept SSH, so there is no terminal for it.` Nothing takes SSH
  on that port, and meshi knows no host key of the server. On Talos that is so for
  good, and `talosctl` is the way.
- `Nothing takes SSH on port 22 now.` meshi knows the server, so it took SSH before. It
  is restarting, or its sshd does not run or has another port by now ([its
  login](hosts.md#a-server-with-a-login-of-its-own) names the port).
- `The server refused root with the account's key.` The key is not in the
  `authorized_keys` of that user, `from=` beside it names another address than meshi's,
  or sshd does not let the user in at all (`PermitRootLogin no`). sshd's own log says
  which (`journalctl -u ssh`, or `-u sshd`).
- `The server lets this key open no terminal. Write restrict,pty in its
  authorized_keys.` The key is held to commands (`restrict`, `no-pty`).
- `No answer on port 22 ...` A firewall, or a server that is off.
- That it is meshi's own server: a terminal there takes the role `admin` [in all
  namespaces](security.md#meshis-own-server). When meshi says so of every server, it
  cannot read the addresses of its machine, and its log says that too. A service from an
  archive then lacks [the newer `meshi.service`](install.md#with-the-binary).

**A terminal that ends by itself** says why, too: the time that the settings give, a
session that ended, an operation that began on the server ([when it
ends](security.md#when-it-ends)). `The connection to meshi was cut.` means that nobody
said anything: not meshi, not the proxy. After a computer slept, or on a phone that
changed its network, that is all there is to it. What was typed right before may not have
arrived. While the page still tries, `meshi does not answer now.` stands above the
terminal, and `Nothing came from meshi any more, so this page gave the connection up.`
below it when that did not help. One that ends so always after the same
time was cut by a proxy or a balancer, which has a limit of its own for connections:
[raise it](install.md#terminals-on-hosts). So was one that ends that way while meshi [is not
ready](#readyz-says-not-ready): [a balancer](install.md#one-address-for-several-machines)
cuts what leads there. In the audit log both are `shell.closed` with the reason `closed`.

**`the server of a terminal that ended keeps a part of its connection in meshi's memory
until meshi restarts`** in the log: the terminal is over, and that server did what no SSH
server does by itself to hold on ([what it can
cost](security.md#what-stands-against-whom)). Look at the server that the line names.

### /readyz says not ready

`/readyz` on the port of the API has no reason in its answer, as anybody
can ask it, and `not ready` means that this meshi sends people away. The
reason is in its log, once, when a check begins to fail:

```
"logger":"meshi.readiness","msg":"meshi is not ready, and /readyz says so","check":"database","cause":"..."
```

`meshi is ready now, and /readyz says so` follows when it is over. As long
as no check hangs, the port 8081 names all of them:

```console
$ kubectl -n meshi-system port-forward deploy/meshi 8081:8081
$ curl -sS 'http://localhost:8081/readyz?verbose'
```

Without Kubernetes, on the machine itself, the second line is enough.
With Docker Compose that port is in the container only: read the log.

| Check | Why it fails | What to do |
|---|---|---|
| `auth` | meshi has just started, and does not have the sign-in sessions yet. It gives up after a minute, and is ready with shared tokens only. With `--auth-mode none` it has not read `auth.yaml` yet. | Wait. If the log says `sign-in sessions stay off`, it says why. |
| `cache` | meshi reads a kind of object for the first time, or may not read it. | Wait. If it stays so, look for errors about `list` or `watch` in the log, such as a CRD that is missing or a right that meshi does not have. |
| `database` | The database cannot be read. | [The API answers 503 unavailable](#the-api-answers-503-unavailable). |
| `api` | meshi starts or ends just now. | Wait. |

`"cause":"no answer within 3s"` means that the check hangs. The port 8081
does not answer then: it waits for the check, without a limit. The log has
the name. For the database it is most often the disk that hangs, such as
one of the network that is gone.

A load balancer that gets a `404` asks `/readyz/`, or a path below it:
write it without a slash at the end.

### The UI is blank behind an Ingress

meshi serves the UI at the root path, and the UI loads its files from
`/assets/` and calls `/api/v1/`. Under a path prefix
(`https://ops.example.com/meshi/`) those requests miss. Give meshi a
host name of its own and route `/` to the Service `meshi`, port 80
([installation](install.md)).

## A meshi with a database

For meshi [without Kubernetes](install.md#without-kubernetes).

### It does not start

Where the reason is:

| How it runs | Look at |
|---|---|
| the package | `sudo systemctl status meshi`, and `sudo journalctl -u meshi -n 50` for the last lines of the log |
| Docker Compose | `docker compose ps -a`, and `docker compose logs meshi` |
| the binary | the terminal |

The service tries again after 5 seconds, ten times at most. Then
`systemctl status` says `failed`, and the log `Start request repeated too
quickly`. The lines before that say why. Mend the cause, such as a flag in
`/etc/meshi/meshi.env`, and start it again:

```console
$ sudo systemctl reset-failed meshi
$ sudo systemctl start meshi
```

Docker goes on trying, and `docker compose up -d` takes a changed
`compose.yaml`.

`meshi.service: start operation timed out. Terminating.` means that meshi
was not ready within five minutes. That can be a very slow disk, or an
update that has to change a large database. Give it more time with `sudo
systemctl edit meshi`:

```ini
[Service]
TimeoutStartSec=30min
```

When the database does not open, meshi writes one line and ends with
exit code 1:

| The message says | Why | What to do |
|---|---|---|
| `another meshi has the database ... open` | A meshi runs on this file already, or one of [its commands](install.md#commands) does: one process at a time. meshi has waited 5 seconds for it. | Use that one, or stop it; a command ends by itself. The file `meshi.db.lock` blocks nothing by itself; leave it. |
| `the directory ... of the database does not exist` | meshi makes files, not directories. A `~` after `sqlite:` is no home directory either: most shells leave it as it is. | Make the directory, or write `$HOME`. |
| `the user who runs meshi needs the right to read and write this file, and to make files in its directory` | The file that the message names belongs to somebody else or has not the mode `0600`, such as after a start as `root` or a restore. In a container: a directory of the machine that the user of the container may not write to. | Give it to the user who runs meshi (`chown`, `chmod 600`), or start meshi as its owner. With the package that is `sudo chown -R meshi:meshi /var/lib/meshi`, in a container the number 65532 ([a directory instead of the volume](install.md#with-docker-compose)). |
| `the key file ... is missing, and the database holds secrets`, `... which is not in the key file`, `the database's key file: ... not a key in base64`, or for a command `there is no key file ...` | The key file is not the one of this database, or it is damaged. | Put the right one back from its backup, or name it with `--database-key-file`. When the message names a line that is no key, the key may be intact in another one: put `#` before that line, and start meshi. meshi makes no new key in its place: without the old one the secrets cannot be read. A backup from before `meshi database rotate-key` needs the key file from then. When no copy of the key is left, `meshi database forget-key` keeps the servers and everything else, and you enter the credentials again ([when the key is lost](install.md#when-the-key-is-lost)). |
| `a newer meshi wrote it` | The database has been opened by a later version, which has brought it up to date. | Run that version. Or [go back](install.md#update-and-go-back): the later version has left the database from before the update beside it, as `meshi.db.for-<version>-<time>`, and `meshi database restore` puts it back. |
| `this one updates it only once there is a copy of it from before` | The first start after an update puts a copy beside the database before it changes anything, and that failed. What follows in the message says why, such as a full disk. Nothing has changed, and the older version still opens the database. | Do what the message says: the copy needs as much room as `meshi.db`. Then start meshi again. |
| `this meshi has brought the database up to date, and an older one does not open it any more` | `meshi database forget-key` failed after it had opened a database that an older version wrote. No secret has been deleted. | Do what the beginning of the message says, and run the command again. Or, to stay with the older version, restore the copy that the message names ([update and go back](install.md#update-and-go-back)). |
| `not a database`, or `not one of meshi's` | The name leads to another file. meshi has not changed it. | Name the right one. |
| `disk I/O error`, `database or disk is full`, `no space left on device` | The disk of the database is full. `disk I/O error` can also mean that it fails. | Make room on the disk. If there is room, look at the system's log. |
| `... names a directory` | The name of the database ends in a slash. | Name a file in the directory, such as `meshi.db`. |
| `the file is damaged` | The disk or a copy of a running meshi's file. | Restore the [backup](install.md#back-up-and-restore) with `meshi database restore`, which keeps the damaged file beside it. |

When meshi starts but logs a `WARNING` that other users can write in a
directory, or that a file belongs to another user, see [who can do what
with the files](security.md#meshis-database).

An exit code of 2 means that meshi cannot use a flag; the message names
it. With `--sign-in` these are:

| The message says | What to do |
|---|---|
| `flag provided but not defined: -sign-in` | This meshi is older than the flag, as after [going back](install.md#update-and-go-back). Take the flag out. |
| `--sign-in "...": use two-factor, password or token`, or `--sign-in is empty` | Write one of the three words, or leave the flag out. |
| `--sign-in does not go with --auth-config: ...` | The `auth.yaml` says how people sign in. Take one of the two out. `local.mfa.required: false` in the file turns the second factor off. |
| `--sign-in=two-factor is not possible here: meshi listens on ..., an address in the network, ...` | A password does not go over `http` in a network. Let meshi listen on `127.0.0.1`, and use a tunnel, or [put HTTPS in front](install.md#in-the-network-without-https). |
| `--sign-in is for a meshi with --database. ...` | On Kubernetes the chart's values say how people sign in. |
| `--api-bind-address: ...: write it with a port, as in 127.0.0.1:8080` | The address has no port, or one that does not exist. Nothing has been made or changed. |
| `--tokens-dir is empty, ...` | There are no shared tokens then, and nobody could sign in with an account here. Leave `--tokens-dir` out, or do what the message says. |

`the database notes that people sign in with "...", which this meshi does not
know` ends meshi with exit code 1: a newer version has written that. Start
that version, or say with `--sign-in` how people sign in. So does `--tokens-dir
is empty, and the shared tokens are the way to sign in to this database`: leave
that flag out, or [go over to people](install.md#from-shared-tokens-to-people).

### The first sign-in does not work

A new meshi without an `auth.yaml` has the user `admin` with a one-time
password ([the first sign-in](install.md#the-first-sign-in)).

| What you see | Why | What to do |
|---|---|---|
| `meshi user initial-password` says `people sign in with the shared tokens here, so there is no one-time password` | The database is from before `--sign-in`, or was made with `--sign-in=token`, or other machines reach this meshi without HTTPS, or did at its first start; then the log has a WARNING that says so. | `meshi token show admin` prints the token. Or [go over to people](install.md#from-shared-tokens-to-people), or [in a network](install.md#in-the-network-without-https) put HTTPS in front first. |
| `there is no one-time password: that of admin ran out at ..., unused` | It works for 24 hours. | `meshi user reset-password admin --reason "first sign-in"` prints a new one. |
| `there is no one-time password: admin has used it` | Somebody has signed in with it, and has chosen a password. | Sign in with that one. If it was not you: make a new one with `meshi user reset-password admin --reset-mfa --reason "..."`, and look in the audit log for `auth.login.success`. |
| `there is no one-time password` right after the start | meshi makes the user some moments after it has begun to answer. | Wait for `meshi is ready` in the log. When it does not come, a line above says why. |
| `meshi token show admin` says `the role admin has no token: ...` | People sign in with accounts of their own, so meshi has made none. | For a person `meshi user initial-password`, for a script `meshi token rotate admin`. |
| `The code is not right. Check that the time on your phone is right, and enter the newest code.` while you set up the app, or `Sign-in failed. Check your user name, password and code.` after its code at a later sign-in | A mistyped code, the code of another entry in the app, or the clocks of the phone and of the machine that meshi runs on differ by more than half a minute. | Take the next code. When that one is not taken either, set both clocks by the network. |
| `The code does not match now: it was right 4 minutes ago. …` while you set up the app | The clocks differ by about that much. The page says what time meshi has: compare it with a clock that is right. | When the phone is wrong, set its time to automatic. When meshi is wrong, set the clock of its machine by the network; with Kubernetes that is the node of its pod. Then type the code that the app shows. |
| The page says `Accounts do not work at this address. They work at http://127.0.0.1:8080 on the machine that runs meshi, …` | You have opened meshi under another name or address. | Open it on the machine itself, or [through a tunnel](install.md#in-the-network-without-https). With a container the port is the one that is published there: 9000 of `9000:8080`. Behind a web server with HTTPS, meshi needs an [`auth.yaml`](install.md#an-authyaml-of-your-own) with that address. |
| `No user here can manage access`, in the log or from `meshi user initial-password` | The first administrator is from an older meshi, whose `auth.yaml` gave them the role, and you start this one without that file. They can sign in, and may do nothing. | [Start this version once with that file](install.md#from-shared-tokens-to-people), without `--sign-in`. |
| The log says `the first administrator was left half made, ... meshi makes them again` | meshi ended while it made the user, as when the power goes. | Nothing. Ask for the password again. |
| After an update or a restore there is a page for a token in the place of accounts, or the other way round | The database decides: it notes how people sign in, and one from before `--sign-in` has tokens. | [What it notes](install.md#sign-in-for-people). |

### It does not open the PostgreSQL database

For a meshi [with PostgreSQL](install.md#with-postgresql). While the server does
not answer, or does not let meshi in, a start tries again for a minute, and says
so once for each reason: `the database does not open yet; trying again`. Then it
ends with `after 60 seconds of waiting: ...`, and the service starts it again. So
what you mend on the server works by itself. What is wrong in meshi's own
settings ends the start at once.

| The message says | Why | What to do |
|---|---|---|
| `connection refused`, `no route to host`, `i/o timeout`, `no such host` | The server does not run, does not listen on that address, a firewall is between, or the name in the URL is wrong. | On the server: `listen_addresses` in `postgresql.conf`, which holds only after a restart of PostgreSQL, and `sudo ss -ltnp`. |
| `password authentication failed for user ...` | The password in the file is another one, or the role does not exist. | `sudoedit /etc/meshi/db-password`, or `\password meshi` in psql on the server. meshi reads the file again at each attempt. |
| `no pg_hba.conf entry for host ...` | The server lets this role in from another address only, or not with TLS, or not to this database. | [The line](install.md#the-role-and-the-database) in `pg_hba.conf`, and `SELECT pg_reload_conf();`. |
| `database "..." does not exist` | It has not been made yet, or has another name, as [during a restore](install.md#back-up-and-restore-with-postgresql). | Make it, or look at the name in the URL. meshi makes only the tables. |
| `this machine does not trust the server's certificate` | It is from a CA of your own, signed by itself, or has expired. | `?sslrootcert=/etc/meshi/db-ca.pem` behind the URL, with the CA's certificate in that file, which the user `meshi` may read. Restart meshi after a change of the file. |
| `the server's certificate has no name in the subjectAltName, and that in the CN does not count` | The certificate was made in an old way. | Make a new one with the `subjectAltName` that the message names. |
| `the server's certificate is for another name` | The URL has a name or an address that is not in the certificate. | Write the name that is in it into the URL. |
| `the server has no TLS, and meshi does not go on without` | `ssl` is off on the server. | Turn it on there. |
| `the server asks for the password in a way that anybody could read on the way or use again` | The certificate is not checked (`sslmode=require` or `disable`), and the server has the password as MD5 or wants it in clear. | Check the certificate, or [renew the password](install.md#the-url-of-the-database). |
| `the server lets the role in without asking for the password, so nobody knows whether it is the right one` | meshi has a password, no certificate says who the server is, and `pg_hba.conf` has `trust` or `peer` for the role. The address may be somebody else's by now. | Write `scram-sha-256` into the line for the role. Or [give meshi no password](install.md#the-url-of-the-database) when that is meant so. |
| `there is a flag, or a value of one, that it does not take`, or `there is an argument that it does not take`, and `It is not repeated here, as a password may be in it` | The URL of the database is not right behind `--database=`, or has a space or a quote in it. | Write it into `$MESHI_DATABASE`, or without the password right behind `--database=`. Whatever has started meshi so may have the password in its own log: [give the role another one](install.md#a-new-password-for-the-role). |
| `the database has secrets under the key ..., and the key file ... does not exist`, or `which is not in the key file` | This machine has no copy of the key file, or that of another database, or an old one from before a new key. | Copy `/var/lib/meshi/meshi.key` from a machine whose meshi runs, for the user `meshi`, with the mode `0600`. Keep the lines of an old file, or the file under another name. Only when no machine and no backup has the key: [when the key is lost](install.md#when-the-key-is-lost-with-postgresql). |
| `the key file ... has the key ... in its line ..., where meshi does not read it` | The key is there, behind a `#`, in quotes, or in one line with another key, as when something was added below a line that had no end. | Give the key a line of its own, with nothing else in it, and start meshi. |
| `it is not a database for this meshi` | Another program has its tables there, or a second meshi, in another schema. meshi has changed nothing. | Name a database that is empty, or meshi's own. |
| `the role of meshi needs a database that it owns` | The database belongs to somebody else, or its tables do, as after a restore without `--no-owner` or as another role. | `ALTER DATABASE meshi OWNER TO meshi;`, or restore as [the steps](install.md#back-up-and-restore-with-postgresql) say. |
| `the tables of the database have no keys yet: a backup is being put back, or that was broken off` | `pg_restore` works on this database, or was stopped, and ran without `--single-transaction`. | Let it end. Otherwise begin the restore again, into a new database. |
| `its server is PostgreSQL ..., and meshi needs 15 or newer`, `its encoding is ..., and meshi needs UTF8` | | Another server, or a database made with `ENCODING 'UTF8' TEMPLATE template0`. |
| `the server does not say which one it is` | The provider does not let the role call `pg_control_system()` or `pg_walfile_name()`. | Have the administrator allow it. Otherwise meshi [cannot use this server](install.md#with-postgresql). |
| `a newer meshi (...) has taken it over ...: update this one` | A meshi of a later version on another machine has updated the tables. | Install the same version here, and start it. |
| `these sessions use its tables, which no update can wait for longer: ...` | The first start after an update has to change the tables, and somebody else is in a transaction on them, such as a long `pg_dump`. | Let it end, or end the session that the message names. The service tries again by itself. |
| `the password file ...: ...`, or in an answer of the API `the password for the database cannot be read` | The file is not there, belongs to somebody else, is empty, or has more than one line. | One line with the password, for the user who runs meshi. |
| `a database on a PostgreSQL server needs --database-key-file` | With PostgreSQL there is no file to put the key beside. | `--database-key-file=/var/lib/meshi/meshi.key`. |

A `WARNING: the database was empty, and the key file was there before` in the log
means that the URL most likely names the wrong database, when this machine has
worked with another one before. Stop meshi, and look at the name.

`sudo meshi database check` says the same things from the side: which server
answers, whether it takes writes, which meshis are connected, and what is wrong.

### meshi ends and starts again by itself

`meshi ends at once, for it has lost the lead; its service starts it again` in
the log, with exit code 1, is no fault of meshi's. Of several meshis on one
PostgreSQL database one leads. It ends when it could not reach the database for
75 seconds, was cut off or stood still, or when the database [has lost
changes](install.md#when-another-server-takes-over). So no second one works
beside it. The `error` in the same line says which of these it was. When it comes
again and again, look at the network to the server and at what the server logs.

Errors about the lock `meshi/meshi.zhurko.de` every few seconds, for up to a minute
and a half after another server has taken over, end by themselves: nobody leads
until then.

### A host says that the database lost its last changes

With a PostgreSQL server that a standby has taken over from, or with a backup that
was put back, meshi cannot know what it had done in the changes that are missing.
A host then says so in one of these, with the time:

| The host says | What it means | What to do |
|---|---|---|
| `interrupted: the database lost its last changes at ... UTC; the ... may have reached the provider before that` | An operation of one step, such as a reboot, was asked for before, and meshi does not send it a second time. | Look at the server. Ask again if there is still a reason to. |
| `interrupted: the database lost its last changes at ... UTC, and the ... may have gone further before that than its record says` | The same for an operation of several steps, such as an install. Its cleanup finds out what runs on the server. | Wait for its end, and read what it says then. |
| `... and with them perhaps that meshi had begun to move this server: look which system it runs` | meshi may have begun to move a new server into the rescue system. Every account says so of a server that the first sync after that finds anew: whether it moved new servers by itself may be lost too. | Look at the server, and move it yourself if it is to wait there. |
| `... and with them perhaps what somebody decided about this server` | The server has left the rescue system, and is not moved back by itself for 24 hours: somebody may have wanted it out. | Look at the server, and ask for the move if it is to wait there. |
| the account: `... and with them perhaps that it was not to do so any more; it does so again 24 hours after that` | The account moves new servers into the rescue system by itself, and somebody may have turned that off in the lost minutes. | Look at the account's setting. New servers of these 24 hours are left to you, and say `... and with them perhaps that meshi was not to move the account's new servers any more`: move those that are to wait. |

A `409` with `the database lost its last changes, and the ... may have begun before
that` answers who wants to withdraw such a request, or to put another one in its
place. meshi finds out how the server is, in some minutes. Then try again.
[When another server takes over](install.md#when-another-server-takes-over) has the
rest.

### The port is taken

`bind: address already in use` in the log means that another program has
the port that the line names: 8080 is the UI's and the API's, 8081 the
health checks', 8082 the metrics'. meshi does not start without any of
them. `cannot assign requested address` means that this machine does not have
the address. Give it another one with
`--api-bind-address`, `--health-probe-bind-address` or
`--metrics-bind-address`. With the package they go into `MESHI_ARGS` in
`/etc/meshi/meshi.env`:

```
MESHI_ARGS=--api-bind-address=127.0.0.1:8090
```

With Docker Compose the message comes from Docker, `port is already
allocated` or `address already in use`. Change the first port of
`127.0.0.1:8080:8080` in `compose.yaml`, such as `127.0.0.1:8090:8080`.
`sudo ss -ltnp` says on Linux which program has a port, and `lsof -nP
-iTCP:8080 -sTCP:LISTEN` on macOS.

### A command is refused

meshi's [commands](install.md#commands) end with exit code 1 when they
could not do their work, and with 2 when they cannot be meant as typed.
Each says why in one line:

| The message says | Why | What to do |
|---|---|---|
| `neither --database nor $MESHI_DATABASE nor /etc/meshi/meshi.env names one` | The command does not know which database, or this meshi runs on Kubernetes. `/etc/meshi/meshi.env` is there only with the package, and names one only with a line `MESHI_DATABASE=sqlite:<file>`. | Set `MESHI_DATABASE` as for the server, or add `--database`. In a container, run the command there, with `docker compose exec meshi /meshi ...`. On Kubernetes use the `kubectl` line that the message has. |
| `no database is named, and only root and the user who runs meshi may read /etc/meshi/meshi.env` | The package is installed, and you are neither of them. | `sudo meshi ...`, or name a database of your own with `--database`. |
| `the database ... belongs to the user meshi, and no meshi takes commands there` | `root` runs the command, and the service of the package is stopped, or runs without a socket. Without one only meshi's own user may use the database, so that no file of `root`'s is left there and no link there leads `root` to another file. | `sudo systemctl status meshi` says whether it runs. If not, start it, or use `sudo -u meshi meshi ...`. If it does, look in its log for `meshi's commands work only while meshi is stopped`, which says why it has no socket. |
| `root does not open the database ... while meshi is stopped: ... belongs to the user ...` | The database is `root`'s, and a directory on the way to it is not. Its owner could put another file there, for `root` to write to. | Give the directory and the database to one user, and run meshi and its commands as that one. With the package that is `sudo chown -R meshi:meshi /var/lib/meshi`, such as after a start by hand as `root`. |
| `root does not open the database ... while meshi is stopped: ... has the mode 0770, so other users can put another file in its place` | The same, as a group or everybody may write in a directory on the way. | If meshi runs as `root`, take that right away with `sudo chmod go-w <directory>`. Else give the directory and the database to the user who runs meshi, and run its commands as that one. |
| `root does not use the token in ... while meshi is stopped: ...` | The same for the directory of the tokens, which `--tokens-dir` names. | As in the two lines above, for that directory. |
| `the database ... belongs to the user ...: run this command as that user`, or `... with sudo` | Only the user who runs meshi may use the commands; `root` may too while meshi runs. | `sudo meshi ...` with the package. Elsewhere `sudo -u <user> meshi ... --database sqlite:<file>`, as sudo does not pass `MESHI_DATABASE` on, or `docker compose exec` for a container. |
| `meshi is still starting, and nobody can sign in yet` | The command is about users. meshi has not read `auth.yaml` or its database, or made its session keys, within a minute. | Look in its log for an ERROR, and try again. |
| `there is no database ...` | The name leads nowhere, and a command makes no database. Before the first start of meshi there is none. A command waits for that start for 5 seconds when the settings or `MESHI_DATABASE` name the database. | Start meshi once, or name the right file. |
| `nothing has changed. With --yes, ...` | The command cannot be undone, and nobody is at a terminal to ask. | Read what would happen, and add `--yes`. |
| `another process has the database ... open, most likely meshi, and cannot take commands` | The name of the database is too long for a socket beside it: more than 94 bytes on macOS, 98 on Linux. | Stop meshi for the command, or move the files into a directory with a shorter name. |
| `another process has the database ... open and takes no commands` | meshi starts or ends just now, another command runs, or meshi could not make its socket. | Try again. If it stays so, look in the log for `meshi's commands work only while meshi is stopped`, which says why, and stop meshi for the command. |
| `the role ... has no token: there is no file ...` | People sign in with accounts of their own, and meshi has made no token. Or meshi is stopped, and is started with a `--tokens-dir` that the command does not know. | `meshi token rotate admin` makes one [for a script](install.md#a-token-for-a-script). Or name the same directory with `--tokens-dir`; so too when a new token does not work. |
| `name the file with --auth-config` | meshi is stopped, and the command needs what is in `auth.yaml`. | Add `--auth-config` as for the server. |
| `people sign in with the shared tokens here, so there is no password to reset` | This meshi has no accounts. | `meshi token show admin`, or [go over to people](install.md#from-shared-tokens-to-people). |
| `the backup is written, but the key ... is not in the key file` | The key file beside the database is another one, or somebody has changed the key just then. | `meshi database check` says which keys the database needs. Put the right key file there, and make another backup. |
| `the lock of the database, ..., is a symbolic link` | Somebody has put a link in the place of the file `meshi.db.lock`. meshi follows none there, as that would change the file it leads to. | Find out who did, remove the link, and try again. |
| `meshi runs on the database ...: stop it first` | `database restore` puts another file in the place of the database, and `database forget-key` deletes secrets that meshi uses. | Stop meshi, run the command, and start it. Before `forget-key`, look at the key file that the message names: a meshi that runs has opened the secrets with it. |
| `the key is not lost: ...` | `database forget-key` has found the key that the database needs: in the key file, or in a file beside it. | Nothing is lost. Do what the message says, and start meshi. |
| `the key file ... has the key ..., which the database needs. But meshi does not read the file as it is` | The key is intact, and another line of the file is no key: words without a `#`, or a key that was cut when it was copied. | Put `#` before the line that the message names. When the database needs a second key, run the command again: only what that one has encrypted can be lost. |
| `the database needs the key ..., and the key file may have it: ... permission denied`, or `the file ... may have it` | The file belongs to somebody else, such as `root` after `sudo cp`. `forget-key` deletes nothing before it could look into it. | Give it to the user who runs meshi (`chown`, `chmod 600`), and run the command again. It says then whether the file has the key. |
| `the key file ... is not the one of this database: it has the key ...` | The name leads to the key file of another database, or the file is an old copy. `forget-key` deletes nothing then. | Name the right file with `--database-key-file`. Only when the key is [really lost](install.md#when-the-key-is-lost), move this file away, as another database may need it, and run the command again. |
| `the running meshi is ..., and does not know this command of ...` | The running meshi is older or newer than the program you typed. With `another version than this command`, the two have the same version, and are not the same build. | Use the program that runs, or start meshi again with the new one. |

`meshi database check` says whether the database is in order.

With a [PostgreSQL server](install.md#commands-with-postgresql) a command opens the
database by itself, so many of these do not come, and these do:

| The message says | Why | What to do |
|---|---|---|
| `the key file ... belongs to ..., who runs meshi: run this command with sudo` | The commands are for that user, and for root. | `sudo meshi ...`. |
| `only a meshi that starts makes the tables`, or `only a meshi that starts brings it up to date` | The database is empty or an older one, or the URL has another name than you think. A command changes no tables. | Start the service, or name the right database. |
| `nothing has changed: a database on a PostgreSQL server is copied and put back with PostgreSQL's own programs, as above` | `database backup` and `database restore` only print what to type. | Do [what the lines say](install.md#back-up-and-restore-with-postgresql). |
| `the new key ... cannot seal yet: not every meshi that is connected to the database has it` | This is the second run of `database rotate-key`, and the machines in the message have the old key file. With `--yes` it is the same. | Copy the key file to them, wait for 10 seconds, and run it again ([a new key](install.md#a-new-key-with-postgresql)). When such a machine is gone for good, the server notices that within two minutes. |
| `the new key ... cannot seal yet: the server of the database was started again, or another one has taken over` | The second run of `database rotate-key` came less than half a minute after that, or after a crash of one of the server's processes, and a meshi without the new key may not be connected again yet. | Try again after the time in the message. |
| `a change of the key has begun: the new key ... was added on another machine`, or `the key file on ... has the new key ..., and ... lacks it` | Somebody has begun to change the key on another machine. | Copy the key file from there, and run the command again. |
| `the last change of the key is not finished` | The second run of `database rotate-key` was cut off. Every secret can be read. | Run `sudo meshi database rotate-key` once more, without other flags, on a machine that has the key file. |
| `adding a new key to the key file ...: ... permission denied`, or `read-only file system` | meshi may not write that file: a tool or a container provides it. | Add the line of a new key where the file comes from, and [name it with `--new-key`](install.md#where-a-tool-provides-the-key-file). |
| `that is no id of a key` | `--new-key` wants the ID, which `database check` prints, and not the key. | Give the ID. When you have typed the key itself, take another one: the history of the shell has it now. |
| `the key is not lost: ... a meshi that is connected to it has that: ...` | `database forget-key` deletes nothing while a meshi has the key. | Copy the key file from that machine. When its file is gone too, [read this](install.md#when-the-key-is-lost-with-postgresql) before you stop that meshi. |
| `the key may not be lost: ...` | A meshi is connected, or starts at this moment. It needed the key at its start. | Look into the key file on its machine. When the key is not there, stop that meshi, and run the command again. |
| `the meshi on ... has led a moment ago, and it has not stopped in order since` | That meshi was killed, or its machine is off or cut off from the database. It has the key, at least in its memory. | Look on that machine first. When it is gone for good, run the command again after the time in the message. |
| `the key ..., and nothing is encrypted with it yet` | Somebody has run `forget-key` on another machine, and this one lacks the new key file. | Copy the key file from that machine. Only when no machine has it, [make one yourself](install.md#where-a-tool-provides-the-key-file), and go on with `sudo meshi database forget-key --new-key=ID`. |
| `the server of the database was started again, or another one has taken over: waiting until every meshi that runs is connected again` | A meshi that runs, and has the key, may not be connected again yet. | Nothing: `forget-key` goes on by itself, within half a minute. |
| `the database has secrets under the key ..., and the key file ... does not exist: copy the key file ...`, `... is not in the key file ...: add the line of that key ...`, or `a database on a PostgreSQL server needs --database-key-file` | The command has other settings than the service, or this machine has no copy, or an old one. | `sudo meshi ...` takes those of `/etc/meshi/meshi.env`. Elsewhere, add the flags of the server. Copy the key file from another machine. Only when no machine and no backup has the key: [when the key is lost](install.md#when-the-key-is-lost-with-postgresql). |

### The API answers 503 unavailable

The UI and the API say `meshi's database does not answer, or cannot store
anything, at the moment`. The log has the cause, with the logger
`meshi.database`. Most often the disk is full: everything can still be
read, and nothing can be changed or synced. Make room; meshi goes on by
itself. `the database did not answer in time` in the log means that a
request waited in vain, 30 seconds for a change: another program keeps
the database locked, such as a shell of SQLite, or the disk hangs.

With sign-in sessions people are signed out while that lasts, with `You
were signed out after 15 minutes without activity.` also when they were
active: meshi could not store that they were, and the log has `the activity
of a session could not be recorded`. Nobody can sign in again before there
is room. Shared tokens, where there are any, go on to work in the API.

`/readyz` says `ok` as long as the database can be read, and `not ready`
when it cannot; then the log has the cause once, as `the database cannot
be read`, and `the database can be read again` when it is over. So `ok`
does not mean that the disk has room. Two [metrics](reference.md#metrics)
tell you of that:
`meshi_database_errors_total` and `meshi_database_size_bytes`.

With PostgreSQL the log says what the server lacks. Most often it is one of
these: `the server of the database cannot be reached`; `the disk of the database
is full`, which is [seldom meshi's doing](install.md#what-to-watch-with-postgresql);
`the server of the database takes no writes`, as it is a standby; `the write before
this one does not end`, as a transaction of somebody else holds meshi's tables, or
the server waits for a standby that is gone. Unless the database is away for longer
than `sessions.idleTimeout`, 15 minutes, nobody is signed out. [What people see
meanwhile](install.md#when-another-server-takes-over) depends on the meshi they are
on.

## Asking for help

When you open an issue, include:

- meshi's version: the UI's footer, `GET /api/v1/info`, or the image tag
  (`kubectl -n meshi-system get deploy meshi -o jsonpath='{.spec.template.spec.containers[0].image}'`);
- the account and host as YAML (`kubectl get macct,mhost -o yaml`),
  their conditions and events;
- meshi's log around the time of the problem.

Never include Secrets, tokens, SSH keys, or real server names and
addresses: replace them with made-up ones. Report security problems as
[SECURITY.md](../SECURITY.md) says, not in issues.

## See also

- [ISP accounts](accounts.md): credentials, rate limits, SSH
  inspection.
- [Hosts](hosts.md): phases, operations, deleting hosts.
- [OS profiles](profiles.md): the storage, keys, the check.
- [Authentication](authentication.md#troubleshooting): every sign-in
  failure and API answer, and the [runbooks](authentication.md#runbooks).
- [Security](security.md): tokens, sessions, the audit log, RBAC, host
  keys.
- [REST API](api.md#errors) and the [reference](reference.md#error-codes):
  error codes.
