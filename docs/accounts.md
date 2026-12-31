<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# ISP accounts

A `MeshiAccount` (short name `macct`) is one set of credentials at one
ISP: a Hetzner Robot web service user, or the API token of a Hetzner
Cloud project. meshi lists the account's servers in the background and
keeps one `MeshiHost` per server. Each account needs two objects in the
same namespace:

- a **Secret** with the credentials, under the keys of the account's
  type, and
- the **MeshiAccount**, which names the type and the Secret.

This page covers each provider type's credentials and rate limits,
creating and changing accounts, SSH inspection, acquisition, and
accounts in GitOps.
[Concepts](concepts.md) explains how accounts, hosts and syncs fit
together; [the resource reference](reference.md) lists every field.

| Type | Lists | Secret keys | Where the credentials come from |
|---|---|---|---|
| `hetzner-robot` | the dedicated servers of a Robot account | `login`, `password` (optional `url`) | Robot: Settings → Web service and app settings |
| `hetzner-cloud` | the servers of one Cloud project | `token` (optional `url`) | Cloud Console: the project → Security → API tokens |

`spec.type` cannot change once the account exists. To move to another
type, create a new account.

## Hetzner Robot (`hetzner-robot`)

### Create a web service user

meshi talks to the Robot web service, not to the Robot web interface,
so it needs the account's web service user rather than your Robot
login:

1. Sign in to Robot and open **Settings → Web service and app
   settings**.
2. Create the web service user, or set a new password for the existing
   one. Its login looks like `#ws+AbCdEfGh`.
3. Keep the login and the password for the Secret below.

The web service user has the rights of the web service, which include
resetting servers. Treat its password as you would the Robot account's
own.

### The Secret

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-credentials
  namespace: default
type: Opaque
stringData:
  login: "#ws+AbCdEfGh"
  password: "<web service password>"
```

Quote the login. In YAML an unquoted `#` starts a comment, and the
login would be empty.

### Rate limit and sync interval

The Robot web service allows **200 requests per hour per account**.
Every program that uses the same Robot account (meshi, ump, your own
scripts) spends the same budget. Requests over the limit are refused
with `RATE_LIMIT_EXCEEDED` until the hour's budget recovers.

What meshi spends:

| Work | Robot requests |
|---|---|
| One sync | 1 for the server list, plus 1 per ready server for its power state (cancelled servers and servers that are not ready are not asked); with [`registerKey`](#the-key-at-the-isp) 1 more to look for the account's key, and another 1 when the key is not there and meshi adds it |
| One refresh of a host | about 3: the server, its power and reset state, its rescue state |
| The product catalog (hardware facts) | 1, at most once in 6 hours per account (again after meshi restarts, or after the account or its Secret changes) |
| A power operation | about 3: read the power state, press the button or reset, read the power state again |
| The reverse DNS entries | 1 for the account's whole list, read at the first refresh once the list meshi has is 10 minutes old, and after a `set-rdns`; other refreshes spend nothing on it |
| A `set-rdns` | 2 or 3: set or remove the entry (creating one takes a second request), read the account's list again |
| An inspection | none (SSH to the server) |
| An acquisition | none (SSH to the server), or 1 for the product catalog when no refresh has read the server's hardware yet |
| An acquisition through the rescue system | about 14, or 16 where the server goes back to its disks: the account's keys, the rescue system's state, arming and disarming it, the shutdown, the start and the reset back, and the server's power before and after each. One that is slow to go down takes 1 more each time meshi asks for its power while it answers nothing: 6 times 30 seconds apart, then every 5 minutes. A start that Robot refuses, or does not say it took, takes about 3 each time meshi asks for it again, soon only every 5 or 10 minutes; so does switching a server off again that was off before. And it takes 1 more before the shutdown and before the start where the rescue system was armed more than 5 minutes ago. meshi starts only as many in an hour as [leaves room for the rest](#how-many-moves-an-hour) |
| An [install](hosts.md#installing-an-operating-system) | about 9 to 13: the account's keys, the server's firewall, the rescue system's state, arming and disarming it, the server's power, the reset into it, and in a cleanup the reset back; the reboot into the new system is the server's own. On a server that [waits in the rescue system](hosts.md#an-install-on-a-server-that-waits) about one, after the installer: whether the rescue system is armed; and in a cleanup where nothing answers the server's power |

A sync every `syncInterval` costs `(ready servers + 1, and 1 more with
registerKey) × 60 / interval in minutes` requests an hour. Keep syncs to
about half of the budget, 100 requests an hour, so that refreshes,
operations and other programs have the rest:

```
syncInterval in minutes ≥ 0.6 × (ready servers + 1, and 1 more with registerKey)
```

| Ready servers | Requests per sync, without `registerKey` | Per hour at the default 15m | Recommended `syncInterval` | Per hour then |
|---|---|---|---|---|
| 5 | 6 | 24 | `15m` (the default) | 24 |
| 20 | 21 | 84 | `15m` (the default) | 84 |
| 40 | 41 | 164 | `30m` | 82 |
| 80 | 81 | 324 | `1h` | 81 |
| 150 | 151 | 604 | `2h` | 76 |

From about 190 ready servers on, one sync needs nearly the whole hour's
budget, or more than it, whatever the interval. The listing itself still
goes through, but Robot refuses the power-state requests over the limit:
meshi stops asking at the first refusal, and the servers it did not ask
keep Robot's status (`ready`) and show power `unknown`.

**The first sync of a large account** also refreshes every new host,
about 3 requests each. An account of 50 servers spends 51 requests on
the listing and about 150 on refreshes, which is over the limit. A
refresh that Robot refuses for the limit waits: its operation goes back
to `Pending` and runs again 5 minutes later, and its host stays
`Pending` until a refresh gets through. Expect a large account to need
an hour or two before all its hosts are `Available`, and longer with
[acquisition](#acquisition) on, which takes its hosts in turns once
their details were read; start it with a long `syncInterval` (`1h`) so
that the refreshes get the budget, and shorten it afterwards.

When a sync hits the limit, the account's `Synced` condition turns
`False`, its hosts are left as they are, and meshi tries again in 5
minutes. A refresh, power or `set-rdns` operation that hits it, or an
`acquire` that has to ask the provider for the hardware, waits 5
minutes (`Pending`) and runs again; an `acquire-rescue` or `install`
waits 5 minutes at the step it is at. See
[troubleshooting](troubleshooting.md#rate-limits).

### Hardware facts

Robot does not report a server's hardware. meshi reads it from Robot's
product catalog by the server's product (`AX41-NVMe`): CPU model and
cores, memory, a disk per drive. A server bought at the server auction,
a product Hetzner no longer sells, a product whose catalog entry names
no CPU, memory or disk, and drives added after the order are not in
the catalog; such hosts have no or incomplete hardware facts until you
[inspect them over SSH](#ssh-inspection). Robot states no prices, so
Robot hosts have none until you set one
([your price and your date](hosts.md#your-price-and-your-date)).

meshi keeps the catalog for 6 hours. When it is due again and Robot
fails for the moment (the rate limit, an error of Robot's, the network,
no answer within 2 minutes), the catalog fetched before keeps serving
and Robot is asked again a minute later. When Robot refuses the
catalog (HTTP 401, 403 other than the rate limit, 404), the hosts'
refreshes go on without hardware facts for 6 hours.

## Hetzner Cloud (`hetzner-cloud`)

### Create an API token

One account is one Cloud project. To create its token:

1. In the Cloud Console, open the project, then **Security → API
   tokens**, and generate a token.
2. Choose the permission:
   - **Read** is enough for the inventory: listing, refreshes, hardware
     facts, the reverse DNS entries. Hetzner refuses power operations,
     rescue boots, new SSH keys and reverse DNS changes to such a token.
     Power operations and `set-rdns` then fail with Hetzner's error
     (`insufficient permissions`), `acquire-rescue` and `install` with
     `the account's Hetzner Cloud token has Read permission only: a
     rescue boot needs a Read & Write token`. meshi cannot register [the
     account's key](#the-key-at-the-isp) either, and the account's card
     says so; it finds the key once you add it to the project yourself.
   - **Read & Write** is needed for power operations (power on, power
     off, reboot, reset), for acquiring hosts [through the rescue
     system](hosts.md#acquiring-through-the-rescue-system), for
     [installing](hosts.md#installing-an-operating-system) them, for
     setting reverse DNS (`set-rdns`) and for registering the account's
     key in the project.
3. Copy the token; the Console shows it only once.

A Read token is the safer choice when you want meshi to see the
servers but never change them: no one can power a server, boot it into
a rescue system, change its reverse DNS or add a key to the project
through meshi then, whatever meshi's own settings say.

### The Secret

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: cloud-main-credentials
  namespace: default
type: Opaque
stringData:
  token: "<Hetzner Cloud API token>"
```

### Rate limit

Hetzner Cloud limits API requests per project, and the limit is
generous: Hetzner's API documentation gives 3600 requests an hour per
project by default. All tokens of a project share it (meshi, the hcloud
CLI, Terraform, the cloud controller manager). meshi spends little of
it:

| Work | Cloud requests |
|---|---|
| One sync | 1 per 50 servers (the list is paged); the power state comes with the list. With [`registerKey`](#the-key-at-the-isp) 1 more to look for the account's key, and 1 or 2 more when the key is not there and meshi adds it |
| One refresh of a host | 3, one of them for the reverse DNS entries |
| A power operation | a few: the action, then its progress until it is done |
| A `set-rdns` | 2 (the server, the action), then 1 every 2 seconds until the change shows, for at most 20 seconds |
| An acquisition through the rescue system | about 13: the project's SSH keys, the rescue system, the shutdown, the start and the reset back, and the progress of each action; 1 more each time meshi asks for the power of a server that answers nothing and is slow to go off (every 30 seconds), and 1 more before the shutdown and before the start where the rescue system was armed more than 5 minutes ago |

The default `syncInterval` of 15m suits projects of any size. A
project that hits the limit gets HTTP 429; meshi then waits 5 minutes,
as for Robot.

## The credentials Secret

The Secret is in the account's namespace (`credentialsRef` names it,
there is no namespace field). Its data keys are the settings of the
account's type:

| Type | Required keys | Optional keys |
|---|---|---|
| `hetzner-robot` | `login`, `password` | `url` |
| `hetzner-cloud` | `token` | `url` |

- Keys that are not settings of the type are ignored.
- A required key that is missing, empty or only whitespace makes the
  account `Ready=False` with a message naming the key.
- One trailing newline is ignored (files written by an editor or
  `echo` end with one). Other whitespace is part of the value.
- meshi reads the Secret on every sync and every operation, so a
  change is noticed without a restart.

To create the Secret without writing the password into a file or your
shell history:

```console
$ read -rs ROBOT_PASSWORD
$ kubectl -n default create secret generic robot-main-credentials \
    --from-literal=login='#ws+AbCdEfGh' \
    --from-literal=password="$ROBOT_PASSWORD"
$ unset ROBOT_PASSWORD
```

```console
$ kubectl -n default create secret generic cloud-main-credentials \
    --from-file=token=./cloud-main.token
```

### The `url` key

`url` replaces the API's base URL. Leave it out to use Hetzner's:

| Type | Default |
|---|---|
| `hetzner-robot` | `https://robot-ws.your-server.de` |
| `hetzner-cloud` | `https://api.hetzner.cloud/v1` (keep the `/v1`) |

Set it when meshi must reach Hetzner through a proxy or gateway of your
own, and in tests. It must be an absolute `http` or `https` URL with a
host (`https://proxy.example:8443`); anything else makes the account
`Ready=False` with reason `InvalidSecret` (`url must be an http or
https URL (e.g. https://proxy.example:8443)`, `url has no host` or `url
is no valid URL`; the message does not repeat the value, which may hold
credentials). Plain `http` is allowed, for a gateway inside the
cluster.

meshi sends the account's credentials to this URL, so whoever can write
the Secret decides where they go; see
[security](security.md#the-url-setting-and-outbound-requests). That is
why `url` is set in the Secret only, with kubectl or GitOps: the API
refuses it in `credentials` (`422`), and the UI's add-account form does
not offer it. A rotation through the API or the UI keeps a `url` that
the Secret holds.

## Creating an account

### With kubectl

Apply the Secret and the account:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: robot-main-credentials
  namespace: default
type: Opaque
stringData:
  login: "#ws+AbCdEfGh"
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
  description: Dedicated servers of the platform team
  hostLabels:
    env: prod
```

```console
$ kubectl apply -f robot-main.yaml
$ kubectl -n default get macct
NAME         TYPE            HOSTS   READY   SYNCED   LAST SYNC   AGE
robot-main   hetzner-robot   12      True    True     40s         1m
```

Hosts are named `<account>-<server ID>`: `robot-main-2345678` for Robot
server 2345678, `cloud-main-100001` for Cloud server 100001. Keep
account names short so that host names stay readable; the API and the
UI take names of up to 40 characters. The UI and `kubectl get mhost`
show each server's own name first ([host names and server
names](hosts.md#host-names-and-server-names)).

### With the UI

Open **Accounts → Add account**, choose the type, and fill in the name,
the type's credentials and, if you like, a description, the sync
interval and host labels. SSH inspection is on, with a key meshi makes
and automatic inspection off ([SSH inspection](#1-generate-a-key));
paste a key, name a Secret, choose a password, or turn it off.
The box **Available means: waits in the rescue system, ready for an install**
is on as well: a host is `Available` only once somebody moved its server there, and
meshi moves the server back after a restart, at most 3 times a day
([below](#servers-that-wait-in-the-rescue-system)). Untick it where `Available` is to
say only that meshi looked at the server ([acquisition](#acquisition), which is on
either way). Until then the account's hosts are `Pending` ([from a new account to
Available hosts](#from-a-new-account-to-available-hosts)). With it a second box is ticked,
**Take new servers with this key by itself**: a server that you order later with the
account's key meshi [restarts into the rescue system by
itself](#new-servers-by-themselves). The servers that are there now are none of those. New
accounts go into the default namespace (the manager's
`--default-namespace`, `default` unless you set it). While all accounts, hosts and OS profiles are in that
one namespace, the dialog asks for none; once you work with several,
it has a namespace field ([one namespace or
several](install.md#one-namespace-or-several)). The UI stores the
credentials in a Secret `<name>-credentials` and creates the account.
The account appears at once; its hosts follow with the first sync.
Adding, editing, pausing and deleting accounts needs the `admin` role
in the account's namespace (the permission `accounts.write`); **Sync
now** needs `operator` (`accounts.sync`) ([web
UI](ui.md#roles-and-what-you-may-do)).

### With the API

The UI uses `POST /api/v1/accounts` ([REST API](api.md#accounts)).
Write the request to a file, so that the password does not end up in
your shell history:

```json
{
  "namespace": "default",
  "name": "robot-main",
  "type": "hetzner-robot",
  "description": "Dedicated servers of the platform team",
  "syncInterval": "30m",
  "hostLabels": {"env": "prod"},
  "credentials": {"login": "#ws+AbCdEfGh", "password": "<web service password>"}
}
```

With [a token for scripts](install.md#a-token-for-scripts) turned on:

```console
$ TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
$ kubectl -n meshi-system port-forward svc/meshi 8080:80 &
$ curl -sS -X POST http://localhost:8080/api/v1/accounts \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    --data-binary @robot-main.json
$ rm robot-main.json
```

The answer is `201` with the account. The API creates the Secret
`robot-main-credentials` from `credentials`, then the account. It turns
the account's [acquisition](#acquisition) on unless the request says
otherwise (`"acquisition": {"enabled": false}`). Where the account has an SSH key, as
here, it also requires that [the servers wait in the rescue
system](#servers-that-wait-in-the-rescue-system) for their hosts to be `Available`.
For `Available` without that send `"acquisition": {"enabled": true, "rescue":
{"required": false}}`. meshi moves [new servers there by
itself](#new-servers-by-themselves) only where the request says so
(`"rescue": {"required": true, "newServers": true}`).

To use a Secret you created yourself, send `"existingSecret":
"robot-main-credentials"` instead of `credentials`. Exactly one of the
two is required.

The API refuses (`422`) an account whose Secret is one meshi writes for
itself (labeled `meshi.zhurko.de/system-secret`) or made for a host
(labeled `meshi.zhurko.de/host`), and, while sign-in sessions are on, an
account in meshi's own namespace, where its users, sessions and
keys live ([REST API](api.md#accounts)). An account made with kubectl that
names a Secret with one of these labels is not `Ready`, with the reason
`SecretNotAllowed`.

**Managed Secrets.** A Secret the API creates (the credentials, an
SSH key or password) is labeled `meshi.zhurko.de/managed-by: meshi`
and `meshi.zhurko.de/account: <name>`, and owned by the account: the
API replaces the settings you send when you rotate the credentials or
ask for a new key in the UI or the API, and Kubernetes deletes it with
the account. A Secret you created
yourself (`existingSecret`, or any account made with kubectl) is yours:
meshi only reads it, never changes or deletes it, and the API refuses
to rotate its credentials (`409`).

### From a new account to Available hosts

On an account added in the UI or through the API,
[acquisition](#acquisition) is on: each server is looked at and checked
before its host is `Available`. With an SSH key the account also has its servers [wait
in the ISP's rescue system](#servers-that-wait-in-the-rescue-system): somebody moves
each one there before its host is `Available`. The first sync lists the servers, a
refresh reads each one's details, and then the hosts wait, `Pending`.

The servers that are there at that first sync were there before the
account: something may run on them that meshi knows nothing of. It logs
in to none of them by itself, and starts nothing on them. Each host says
`this server was there before: look at it, then take it or leave it
alone`. So go through them, one by one:

1. **Look at the server.** `inspect` logs in and reads its hardware and
   what is on its disks, and changes nothing. Where the server refuses
   the login, the message names the ways on; they are the list below.
2. **Make it ready, or leave it alone.** **Make ready for an install…**
   (`acquire-rescue` with `then=wait`) has the server's system shut down, and starts the
   server into the ISP's rescue system, where it waits. It checks the server and takes it
   as well. What runs on it stops. `hold` leaves it alone: nothing is installed on it,
   and meshi does not log in to it by itself ([held
   hosts](hosts.md#held-hosts-and-release)). In an account whose servers need not wait
   there `acquire` takes the server, which runs on.

A server that comes to the account later is not one of these. meshi
acquires it by itself, at most 2 hosts of an account at a time, and tries
a host it could not log in to again after an hour
([servers that were there
before](concepts.md#servers-that-were-there-before)). Making it ready for an install
is the step that is left to you, as with the others. Where the account has meshi [take its
new servers by itself](#new-servers-by-themselves), it does that for a server that proves
to be new; an account from the UI has this unless you took it away.

meshi needs something to log in with, for a server that was there before
as for a new one. Do one of these:

1. **Choose the account's key when you order a server.** This is the way
   for every new server. meshi registers the key at the ISP in the
   account's first sync, and the account's card shows its name there,
   such as `meshi-default-robot-main-0fd0d53a` ([the key at the
   ISP](#the-key-at-the-isp)). [What happens
   then](#a-server-ordered-with-the-key) is below.
2. **Put the account's public key on the servers you have.** It is on
   the account's card; add it to root's `authorized_keys` ([authorize
   it](#2-authorize-it-on-the-servers)). This is the way to prefer for
   them.
3. **Give the account a password** the servers take for root, and turn
   `passwordToNewHostKey` on for servers whose host key meshi has not
   recorded: meshi then sends the password to the first host key each
   server presents ([a password instead of a
   key](#a-password-instead-of-a-key-or-as-well) says what that
   risks).
4. **Give a server a login of its own**, where only one or a few are
   different: the ISP sent you a user and a password for this server, or
   its SSH is on another port. **Enter login…** on the host's page asks
   for them ([a server with a login of its
   own](hosts.md#a-server-with-a-login-of-its-own)).

Without any of them there are three ways left:

1. **Acquire a host through the ISP's rescue system**, for a server
   meshi cannot log in to, or one that has no system yet. Where the servers wait there,
   **Make ready for an install…** does it. Elsewhere somebody asks
   for it on the host's page and types the host's name: the server
   restarts into the rescue system and back, and whatever runs on it
   stops. It needs the account's key, not the key on the server
   ([acquiring through the rescue
   system](hosts.md#acquiring-through-the-rescue-system)).
2. **Accept the hosts as they are**, one by one, with a note that says
   why ([accepting a host](hosts.md#accepting-a-host)).
3. **Turn acquisition off** in the account's edit dialog. Every host
   whose details were read is `Available` then, unseen.

Then **decide about the disks.** An acquisition also looks at what is on
each server's disks. A host whose disks look empty needs no decision: it is `Available`
once it is acquired, and its server waits in the rescue system where the account wants
that. A host with anything on them stays `Pending` until
somebody decides what may happen to it: the hosts page's summary says
`31 servers wait for a decision about their disks` and leads to them,
and each host's page has the panel **What happens to its disks**. Only a
decision that lets others use the server without asking again makes the
host `Available` ([what happens to a server's
disks](hosts.md#what-happens-to-a-servers-disks)); a server that is in
use is left alone instead. Hosts that were `Available` before meshi had
decisions, or before the account's acquisition was turned on, stay so,
except where the account is to have its servers wait in the rescue system.

Accounts you write yourself, with kubectl, in git or in the chart's
values, have acquisition off until their `spec.acquisition` turns it
on: their hosts are `Available` once their details were read. Their syncs
register the key at the ISP only with
[`registerKey`](#the-key-at-the-isp).

### A server ordered with the key

1. You order a server at the ISP and choose the account's key by its
   name. The ISP puts it on the server's `root`: in the operating system
   that you ordered, or [in its rescue
   system](#a-server-in-the-isps-rescue-system).
2. The next sync after the ISP lists the server creates its host, and a
   refresh reads the details.
3. With [acquisition](#acquisition) on, the sync after that asks for the
   host's `acquire`, for at most 2 hosts of an account at a time; the end
   of another acquisition asks too. meshi logs in with the key, records
   the host key that it sees first, unless it is a rescue system's, and
   checks the server. It needs no password and sends none.
4. A server that
   the ISP delivers with an operating system has that system on its
   disks: its host is acquired and stays `Pending` until somebody
   [decides about them](hosts.md#what-happens-to-a-servers-disks). Disks that look empty
   need no decision.
5. Somebody moves the server to the ISP's rescue system with **Make ready for an
   install…**, and its host is `Available` ([servers that wait in the rescue
   system](#servers-that-wait-in-the-rescue-system)). In an account whose servers need
   not wait there it is `Available` without that.

Where the account has meshi [take its new servers by itself](#new-servers-by-themselves),
the fourth and the fifth step are meshi's: it has the server prove that its system is
fresh, decides that this may be erased, and moves the server. A server that does not
prove it waits for you, as above.

With the default `syncInterval` of 15 minutes this takes up to about 30
minutes after the ISP lists the server as ready. **Sync now** on the
account and **Acquire** on the host make it faster. Where the first
login fails, because the server is still starting for example, meshi
tries again by itself after an hour; **Acquire** tries at once. meshi
does not try by itself while the ISP says that the server is off;
**Acquire** does. Hetzner Robot does not tell the power of every server.
meshi tries such a one by itself once Robot has it as `ready`, unless the
account also has a password that it may send to new host keys
([acquisition](#acquisition)). If it is off, the acquisition fails, and
meshi tries again every hour.

The key gets meshi in as `root` on port 22. An account with another user
or port cannot use it on such a server: give the server [a login of its
own](hosts.md#a-server-with-a-login-of-its-own) with the user `root`,
the port 22 and the account's key.

### A server in the ISP's rescue system

A new server may wait in the ISP's rescue system, because it was ordered
without an operating system. meshi acquires it there, as it does any
server that lets the account's key in. Where the account has meshi [take its new servers by
itself](#new-servers-by-themselves) and the server's disks are empty, it is ready then,
without a restart: meshi turns password logins off there, notes the host key that the
rescue system shows, and its host is `Available`. With anything on its disks it waits for a
person. In any other account that has its servers [wait in the
rescue system](#servers-that-wait-in-the-rescue-system), make it ready like any server:
there meshi counts only a rescue system that it started itself, so the server restarts into
a fresh one. Where the account does not have them wait, do not use `acquire-rescue`, which restarts it: with
nothing on its disks its host is `Available`, and you can [install a
system](hosts.md#installing-an-operating-system) on it. With an old system or data on
them somebody decides first, as on any server.

A rescue system runs from memory and makes itself a new host key each
time it starts. So meshi keeps no host key of it, and says so at the end
of the operation's message: `the server runs from memory, as a rescue
system does: meshi keeps no host key of it`. (Of one that is ready there meshi keeps it apart, in
`status.waiting`, for as long as the server waits.) The next login to a system
that runs from the server's disks records that system's key. If you mount
one of the disks in the rescue system, unmount it before you ask for an
inspection there: else the rescue system's key is recorded ([host
keys](#host-keys)).

## Account settings

| Field | Default | What it does |
|---|---|---|
| `syncInterval` | `15m` (the manager's `--default-sync-interval`) | How often the servers are listed. A Go duration (`30m`, `1h`, `2h30m`) of at least `1m`; Kubernetes refuses anything else, `1d` and `30s` included (`must be a Go duration of at least 1m (e.g. 15m, 1h30m)`). For Robot, see [the rate limit](#rate-limit-and-sync-interval). |
| `paused` | `false` | Stops the account's syncs and its hosts' operations. |
| `description` | | Free text for the operators, up to 1024 characters (characters, not bytes: `é` is one). |
| `hostLabels` | | Labels put on every host of the account, for selecting hosts; at most 64. Keys under `meshi.zhurko.de` are meshi's own, and Kubernetes refuses them (`keys under meshi.zhurko.de are meshi's own`), as it refuses keys that are no label keys and values longer than 63 characters. A value with characters a label value may not hold (`has space`) passes kubectl, but the API refuses it and the sync worker does not put it on the hosts. The API refuses all of these, more than 64 entries included. |
| `inspection` | | SSH inspection; see [below](#ssh-inspection). |
| `acquisition` | off; on for accounts added in the UI or through the API | Whether meshi looks at each server before its host is `Available`; see [below](#acquisition). `acquisition.rescue` says whether a host is `Available` only while its server [waits in the rescue system](#servers-that-wait-in-the-rescue-system), and whether meshi moves [new servers there by itself](#new-servers-by-themselves); who starts with it is in [the table there](#what-a-new-account-starts-with). |

A change to the spec starts a sync at once. Changes to `hostLabels`
reach the hosts with that sync: new keys are set, and keys you removed
from `hostLabels`, or whose value is no longer a valid label value, are
removed from the hosts.

```console
$ kubectl -n default patch macct robot-main --type merge \
    -p '{"spec": {"syncInterval": "1h", "hostLabels": {"env": "prod", "team": "platform"}}}'
```

The same with the API (`PATCH` takes any of `description`, `paused`,
`syncInterval`, `hostLabels`, `credentials`, `inspection`,
`acquisition`; `hostLabels` replaces the whole map):

```console
$ curl -sS -X PATCH http://localhost:8080/api/v1/accounts/default/robot-main \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    -d '{"syncInterval": "1h", "hostLabels": {"env": "prod", "team": "platform"}}'
```

## Checking an account

```console
$ kubectl -n default get macct -o wide
NAME         TYPE            HOSTS   READY   SYNCED   LAST SYNC   PAUSED   AGE
cloud-main   hetzner-cloud   2       True    True     4m          false    3d
robot-main   hetzner-robot   12      True    True     11m         false    3d
```

- **Ready** is `True` when meshi read the Secret and built the
  provider client, and the ISP did not refuse the credentials. `False`
  means the Secret, a key or the type is wrong, or the ISP answered
  the last listing with HTTP 401 (reason `AuthenticationFailed`); the
  condition's message says which.
- **Synced** is `True` when the last listing went through. `False`
  means it failed (credentials, rate limit, network) or the account is
  paused.
- `status.lastSyncTime` is the last successful listing,
  `status.lastSyncAttempt` the last one at all, `status.lastSyncError`
  the error of the last one (empty when it went through).
- `status.hosts` is the number of servers the last successful listing
  found, archived ones the ISP still lists included (the hosts page
  leaves them out),
  `status.capabilities` what the provider can do (`inventory`,
  `describe`, `power`, `hardware`, ...).
- `status.acquisition.enabledSince`, with
  [acquisition](#acquisition) on, is when a sync first brought all the
  account's listed hosts in line with it. `status.acquisition.known` is the list of the
  servers that the account ever had, where meshi [takes the new
  ones](#new-servers-by-themselves).

```console
$ kubectl -n default describe macct robot-main
```

[Troubleshooting](troubleshooting.md#accounts) explains each failure.

## Syncing now

A sync runs every `syncInterval`. To run one now, use **Sync now** on
the account in the UI, the API:

```console
$ curl -sS -X POST http://localhost:8080/api/v1/accounts/default/robot-main/sync \
    -H "Authorization: Bearer $TOKEN"
```

or set the `meshi.zhurko.de/sync-requested` annotation to a new value.
Any new value asks for a sync; the time is a good one:

```console
$ kubectl -n default annotate macct robot-main --overwrite \
    meshi.zhurko.de/sync-requested="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

When the sync has run, `status.lastSyncRequest` holds the value it
answered. A requested sync runs at once, even during the 5-minute wait
after a rate limit, and a paused account ignores it. On a Robot account,
every sync spends requests; see [the rate
limit](#rate-limit-and-sync-interval).

## Pausing an account

```console
$ kubectl -n default patch macct robot-main --type merge -p '{"spec": {"paused": true}}'
```

While an account is paused:

- no sync runs; `Synced` is `False` with the reason `Paused`;
- its hosts stay as they are: nothing becomes `Missing`, and no host
  is acquired;
- no operation starts but `hold` and `release`, which change only the
  host: the API refuses other requests (`409`), and another request
  made by annotation stays `Pending` with a message saying the account
  is paused, until you resume it or [cancel
  it](hosts.md#cancelling-an-operation);
- an operation of several steps that has started goes on to its end,
  or to its cleanup; Cancel on the host page stops it.

Pause an account while you change its credentials at the ISP, during
ISP maintenance, or to keep meshi from starting operations on its
servers. Set `paused` back to `false` (or choose **Resume** on the
account in the UI) and a sync runs at once.

## Rotating credentials

meshi reads the Secret on every sync and operation and builds a new
client when the Secret changed, so a rotation needs no restart: change
the Secret and the next sync uses the new credentials.

Credentials of another Cloud project, or of another Robot customer, list
other servers. With the account's [acquisition](#acquisition) on, those
count as servers that came later, however old they are: meshi logs in to
them by itself. Add another account for them instead. Then they [wait for
you](concepts.md#servers-that-were-there-before). An account that has meshi [take its new
servers by itself](#new-servers-by-themselves) is more careful: after any change of its
credentials it lists its servers anew, and every server that only the new ones list was
there before. meshi neither logs in to such a server by itself nor restarts it. For the 10
minutes or so until the list is closed again there is no new server, and one that meshi was
about to move is left to you. So change credentials when no new server is on its way.

**Hetzner Cloud** (no gap: two tokens can be valid at once):

1. Create a new token in the project (Security → API tokens).
2. Put it into the Secret:

   ```console
   $ kubectl -n default create secret generic cloud-main-credentials \
       --from-file=token=./cloud-main.token --dry-run=client -o yaml | kubectl apply -f -
   ```

3. [Sync now](#syncing-now) and check that `Synced` is `True`.
4. Delete the old token in the Cloud Console.

**Hetzner Robot** (the old password stops working when you set a new
one, so be quick or pause the account first):

1. Set a new password for the web service user in Robot (Settings →
   Web service and app settings).
2. Put it into the Secret:

   ```console
   $ read -rs ROBOT_PASSWORD
   $ kubectl -n default create secret generic robot-main-credentials \
       --from-literal=login='#ws+AbCdEfGh' --from-literal=password="$ROBOT_PASSWORD" \
       --dry-run=client -o yaml | kubectl apply -f -
   $ unset ROBOT_PASSWORD
   ```

3. Sync now and check that `Synced` is `True`.

For an account whose Secret meshi manages (created in the UI or with
`credentials` in the API), rotate in the UI (**Edit** on the account)
or with the API. Send every setting the account needs (`login` and
`password` for Robot, `token` for Cloud): the API replaces those in the
managed Secret and keeps a `url` set there with kubectl, which the API
itself does not take. When that Secret, `<name>-credentials`, is gone, it
makes it again. Put `{"credentials": {"token": "<new token>"}}`
into a file and send it:

```console
$ curl -sS -X PATCH http://localhost:8080/api/v1/accounts/default/cloud-main \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    --data-binary @new-credentials.json
$ rm new-credentials.json
```

New credentials that the UI or the API writes start a sync at once. After
a change of the Secret with kubectl, [sync now](#syncing-now), or wait
for the next sync.

## Deleting an account

```console
$ kubectl -n default delete macct robot-main
```

or **Delete** in the UI, or `DELETE /api/v1/accounts/default/robot-main`.

- The account's hosts go with it: they are owned by the account, and
  Kubernetes deletes them. Their labels, descriptions and history go
  too.
- Its archived hosts stay: they have no owner. They keep their record
  and history in the archive, where the UI shows their account as
  deleted; they cannot be restored until you add the account again.
  The UI's dialog says how many stay. The API first lets go
  of an archived host the account still owns (one archived with
  kubectl a moment before); with kubectl, archive at least a few
  seconds before you delete the account, so that the host controller
  has removed the owner reference
  ([archiving a host](hosts.md#archiving-a-host)).
- An account you add again with the same name finds its archived hosts
  and leaves them archived: it does not own them, and the summary
  counts none of them (its `status.hosts` still counts those the ISP
  lists). Restore one to count it again; restoring gives it the new
  account as its owner.
- The UI and the API refuse (`409`) while one of the account's hosts is
  claimed by a cluster (`consumerRef`) or
  [held](hosts.md#held-hosts-and-release); the message names the host
  and its consumer, or who holds it. kubectl does not check: do not
  delete such an account with it. Held hosts of an account that is
  deleted with kubectl go with it, and come back with the account
  without their holds.
- They refuse too (`409`) while one of its hosts, archived ones
  included, has an operation of several steps under way or requested:
  its cleanup needs the account's credentials. Cancel the operation and
  wait for its cleanup, or wait for it to end; the UI's dialog shows
  the refusal. The API reads the hosts as they were a moment before, so
  a request written at that moment can slip through. A kubectl delete
  of the account ends the cleanup of its hosts at once: it fails with
  `meshiaccount ... does not exist`.
- A Secret meshi manages goes with the account. A Secret you created
  stays; delete it yourself.
- Nothing changes at the ISP: the servers keep running, and the
  credentials stay valid until you revoke them there (delete the Cloud
  token, change the Robot web service password). The keys that meshi
  registered there stay too; [remove them by
  hand](#the-key-at-the-isp). Note their names first:
  `status.keysAtISP` goes with the account.

To stop syncing but keep the hosts, [pause](#pausing-an-account) the
account instead. To keep the record of servers you gave up, archive
their hosts first.

## SSH inspection

The ISPs' APIs know a server's hardware only roughly (Robot's catalog)
or not in detail (Cloud server types). An inspection logs in to the
server over SSH with a key, or a password
([below](#a-password-instead-of-a-key-or-as-well)), runs read-only
commands and records what it finds: CPU model, cores and threads,
memory, every disk with its size, type, model, serial number, World
Wide Name and firmware revision, what the firmware says of the machine
(its maker, model, serial number and UUID, the board's and the BIOS's;
the serials and the UUID as root only), whether it booted by UEFI or
BIOS, and the network interfaces with their MAC addresses and speeds.
Facts from an inspection (source `ssh`) take precedence over the
provider's and are never replaced by a refresh. It also looks at [what
is on the disks](hosts.md#what-is-on-the-disks), as root only.

The settings of this section are those of every login of meshi's to the
system a server runs: an account's [acquisition](#acquisition) uses them
too. In a rescue system that meshi started it logs in with the same key,
but always as `root` on port 22, and never with a password.

### 1. Generate a key

meshi makes the key for an account you add in the UI or through the API
with SSH on and no key of your own. That is the UI's default: the add
dialog opens with SSH on, **meshi makes a key** chosen, its registration
at the ISP on and automatic inspection off. The key is an Ed25519 key
without a passphrase, one per account, in the Secret `<name>-ssh` (type
`kubernetes.io/ssh-auth`, labeled and owned by the account like the
[credentials Secret](#with-the-api)). Its comment is
`meshi:<namespace>/<name>`. The private half stays in that Secret: no
answer, page, log or event shows it, and there is no download.

The public half and its fingerprints are on the account's card in the
UI and in the account's status:

```console
$ kubectl -n default get macct robot-main -o jsonpath='{.status.ssh.publicKey}{"\n"}'
ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJPphGimEHK50dSB7Wo+UdlHuO2EB3In5JIRsQvbKO25 meshi:default/robot-main
$ kubectl -n default get macct robot-main -o jsonpath='{.status.ssh.fingerprintSHA256}{"\n"}'
SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE
```

`status.ssh.fingerprintMD5` has the older form (`0f:d0:d5:3a:...`), as
Robot's key management shows it, and `status.ssh.generated` is `true`
for a key meshi made. A new server has the key from the start when you
choose it as you order or create the server: meshi [registers it at the
ISP](#the-key-at-the-isp) for an account with `registerKey`. For another
account, add the public key to Robot's key management or to the Cloud
project's SSH keys yourself.

An account you write yourself (with kubectl, in Git, or in the [Helm
chart](helm.md#accounts-from-values)) names a Secret of its own: meshi
makes no key for it. Generate one for meshi alone, without a
passphrase (meshi cannot enter one):

```console
$ ssh-keygen -t ed25519 -N '' -C meshi-inspect -f ./meshi-inspect
```

OpenSSH and PEM private keys of the types ed25519, ECDSA and RSA work.
meshi shows the public half of that key in `status.ssh` too, with
`generated: false`.

### 2. Authorize it on the servers

Put the public key into `authorized_keys` on each server. meshi logs in
at each host's IPv4 address, on port 22 unless you set another, as
`root` unless you set another user. meshi does not put the key on
servers itself.

The card shows the account's `status.ssh`, which anyone who may change
the account's status can set
([security](security.md#what-rights-on-meshis-objects-mean)). meshi
works the card's fingerprints out of the line its copy button copies,
so they always belong to that line. With the right to read Secrets in
the namespace, check the key against the Secret `sshKeyRef` names
(`<name>-ssh` for a key meshi made): the fingerprint must be the
card's.

```console
$ kubectl -n default get secret robot-main-ssh -o jsonpath='{.data.ssh-privatekey}' |
    base64 -d | ssh-keygen -y -f /dev/stdin | ssh-keygen -lf -
256 SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE meshi:default/robot-main (ED25519)
```

kubectl shows `status.ssh` as it was written, its fingerprints too:
there, check the line you copy, not the fingerprint next to it. It
must print one line, with the Secret's fingerprint.

```console
$ kubectl -n default get macct robot-main -o jsonpath='{.status.ssh.publicKey}' | ssh-keygen -lf -
256 SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE meshi:default/robot-main (ED25519)
```

The inspection does not need root: it reads files and runs commands that
an ordinary user may read and run on common Linux systems, except the
DMI serial numbers and the system UUID, which only root may read. For
another user these stay empty, and the rest is read as usual ([what an
inspection runs](#what-an-inspection-runs)). A dedicated unprivileged
user limits what the key can do if it ever leaks. (Should another fact
come out empty for that user, a disk's serial number say, check what the
user may read on that system.) An [acquisition](#acquisition) is meant
to log in as root: only root can ask the disks how they are and look for
the BMC, so for another user the check of the disks' health is left out.
Only root sees [what is on the disks](hosts.md#what-is-on-the-disks)
either: for another user the host says that they were not looked at.
The dedicated user is for accounts you only inspect. To create the user
on a server, with the public key from the account's card:

```console
# useradd -m -s /bin/sh meshi-inspect
# install -d -m 700 -o meshi-inspect -g meshi-inspect /home/meshi-inspect/.ssh
# echo 'restrict,from="198.51.100.7" ssh-ed25519 AAAAC3Nza... meshi:default/robot-main' > /home/meshi-inspect/.ssh/authorized_keys
# chown meshi-inspect:meshi-inspect /home/meshi-inspect/.ssh/authorized_keys && chmod 600 /home/meshi-inspect/.ssh/authorized_keys
```

Add `restrict` and `from=` yourself: the public key meshi shows has
neither. `restrict` turns off forwarding and terminals, which the
inspection does not use; `from=` admits the key only from your
cluster's egress address (`198.51.100.7` here). Where you turned on [terminals on
hosts](install.md#terminals-on-hosts) and want them on this server, write
`restrict,pty`. Give the user no sudo
rights: where `sudo` asks it for no password, meshi uses that to look at
the disks, and whoever has the key is root as well. meshi starts `sh`
and sends its scripts on the standard input, so the server needs `sh`,
and the user's login shell must run commands (not `nologin`). Any name
will do but `meshi`: that is the user of the service where [meshi's
package](install.md#with-a-package) is installed, and whoever is that
user can read all that meshi keeps.

To use root instead, add the public key to root's `authorized_keys`
(for a key of your own: `ssh-copy-id -i ./meshi-inspect.pub
root@203.0.113.11`).

Firewalls in front of the servers (the Robot firewall, Hetzner Cloud
Firewalls, the servers' own) must let SSH in from the cluster's egress
addresses.

### 3. Store the key in a Secret

Only for a key of your own: a key meshi makes is in its Secret
already. The private key goes into a Secret of type
`kubernetes.io/ssh-auth`, under the key `ssh-privatekey`, in the
account's namespace:

```console
$ kubectl -n default create secret generic robot-main-ssh \
    --type=kubernetes.io/ssh-auth \
    --from-file=ssh-privatekey=./meshi-inspect
```

With the API you skip this step: it creates the Secret from the key you
send (below). Once the key is in a Secret, delete the private key file
(`rm ./meshi-inspect`); keep the public key to authorize it on new
servers.

### 4. Turn inspection on

An account you write yourself names the Secret:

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
  inspection:
    sshKeyRef:
      name: robot-main-ssh
    user: meshi-inspect   # default: root
    port: 22              # default: 22
    auto: true            # inspect hosts by themselves; default: false
    registerKey: true     # keep the public key at the ISP; default: false
```

With the API, `inspection` in a create, or in a patch of an account
that has no inspection yet, takes the key one of four ways:

- **Left out** (or `""`), without `existingSecret`: meshi makes a key
  in `<name>-ssh`, as [above](#1-generate-a-key). The answer's `ssh`
  has its public half.
- **`sshPrivateKey`**: a private key of your own. The API checks that
  it parses and has no passphrase, and writes it into `<name>-ssh`.
- **`existingSecret`**: a Secret you created, as in step 3.
- **`"sshPrivateKey": null`**: no key. The account then needs a
  password ([below](#a-password-instead-of-a-key-or-as-well));
  otherwise the API answers `422`.

```console
$ jq -n '{inspection: {user: "meshi-inspect", port: 22, auto: false}}' |
  curl -sS -X PATCH http://localhost:8080/api/v1/accounts/default/robot-main \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    --data-binary @-
```

makes a key for `robot-main`; with a key of your own:

```console
$ jq -n --rawfile key ./meshi-inspect \
    '{inspection: {sshPrivateKey: $key, user: "meshi-inspect", port: 22, auto: true}}' |
  curl -sS -X PATCH http://localhost:8080/api/v1/accounts/default/robot-main \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    --data-binary @-
```

or name a Secret you created: `{"inspection": {"existingSecret":
"robot-main-ssh", "user": "meshi-inspect"}}`. A patch of an account that has
inspection already keeps the key you leave out: meshi makes a new key
there only on request ([below](#a-new-key)). A key you paste, a Secret
you name and `"sshPrivateKey": null` replace or remove the key meshi
made; `{"inspection": null}` turns inspection off. Either way the API
deletes a Secret it created that the account no longer uses. The audit
log's `api.write` event records what happened to the key, never the
key: `sshKey: generated` for a key meshi made, `set` or `replaced` for
one you gave, `removed`, and `rotated` for a [new key](#a-new-key) in
place of the old one.

### A new key

**New key…** on the account's card, or in its edit dialog, makes a
new key after a confirmation; through the API it is `POST
/api/v1/accounts/<namespace>/<name>/ssh-key` ([REST
API](api.md#accounts)). Both need `accounts.write`, and the account
must have inspection on (`422` otherwise).

- meshi writes the new key into `<name>-ssh`, in place of the old one,
  and points `sshKeyRef` at it. For an account that logs in with a
  password only, the button says **Let meshi make a key…**, and the
  account keeps its password.
- An account that names a Secret of your own gets `<name>-ssh` too
  (also **Let meshi make a key…**). Your Secret stays as it is; meshi
  only stops using it. A Secret `<name>-ssh` that meshi did not create
  is yours: the API leaves it alone and answers `409`.
- Servers keep the old public key in their `authorized_keys`: meshi
  removes nothing from them. They no longer let meshi in by key until
  you add the new public key. Remove the old line by hand once it is
  no longer needed.
- With [`registerKey`](#the-key-at-the-isp), a sync that starts at once
  registers the new key at the ISP. The old one stays there. The two
  have different names, as each name ends with digits of its own key:
  for the next server, choose the one on the account's card.
- A server that you ordered with the old key and that is not there yet
  will not let meshi in. Wait for it before you make a new key, or put
  the new public key on it afterwards, or acquire it [through the rescue
  system](hosts.md#acquiring-through-the-rescue-system).
- meshi makes a new key only when someone asks for it, never by
  itself. A key you give (pasted, or a Secret you name) always wins
  over one meshi would make: meshi replaces it, or stops using your
  Secret, only when someone asks for a new key as above.
- Two key changes of one account at the same moment (two people press
  **New key…**): the one whose key went in last wins, and the other
  answers `409` (`the SSH key of meshiaccount default/robot-main changed
  meanwhile; ask again`) and changes nothing on the account.
- While a host of the account is acquired through the rescue system or
  installed, or is to be installed, the key stays: a new key, another key or
  none answers `409` (`meshiaccount default/robot-main has acquire-rescue
  under way on robot-main-2345678; wait for it or cancel it`). The rescue
  system is armed with the key, and no other gets in; an install gives
  the new system's administrator its public half. A move that only [waits for
  its turn](hosts.md#one-move-after-another) keeps no key: it takes the one
  that the account has when it starts.
- While a server of the account [waits in the rescue
  system](hosts.md#a-server-that-waits-in-the-rescue-system), another key
  or none is refused too (`409`), unless you say that you know what it
  leaves open: [another key while servers
  wait](#another-key-while-servers-wait).
- meshi logs in to a server it installed with the account's key only, as
  the profile's administrator. After a new key, put its public half on
  such servers yourself: meshi does not.

### The key at the ISP

An ISP puts a key on a new server when you choose it as you order the
server, and arms a rescue system with a key that it knows. With
`spec.inspection.registerKey`, meshi keeps the **public** half of the
account's key at the ISP for that. Only the public half goes there:

| ISP | Where |
|---|---|
| Hetzner Robot | the account's key management |
| Hetzner Cloud | the project's SSH keys (**Security → SSH keys**) |

```yaml
spec:
  inspection:
    sshKeyRef:
      name: robot-main-ssh
    registerKey: true
```

| Account | `registerKey` |
|---|---|
| added in the UI | on with a key; the box **Register the key at Hetzner Robot** (or **Hetzner Cloud**) turns it off |
| added through the API | on with a key, unless the request has `"registerKey": false` |
| that gets its first inspection settings in the UI or through the API | as for a new account |
| written with kubectl, in git or in the chart's values | off, unless it has `registerKey: true` |
| from before meshi had the setting | off, until somebody turns it on |

To turn it on, press **Register it at Hetzner Robot** on the account's
card, or set the field:

```console
$ kubectl -n default patch macct robot-main --type merge -p '{"spec": {"inspection": {"registerKey": true}}}'
```

With the API it is `registerKey` in the `inspection` of a `PATCH`. Send
`user`, `port`, `auto` and `passwordToNewHostKey` with it, as they go back
to their defaults when you leave them out ([REST API](api.md#accounts)).
The button and the API need `accounts.write`.

**When.** In every sync that goes through, meshi looks for the key by its
fingerprint, and registers it when it is not there. That costs one
request, and one or two more when it registers the key. A new account's
key is there after the first sync. A [new key](#a-new-key), a key you
paste in the UI and the setting itself start a sync at once. A paused
account does nothing. An account that logs in with a password only has no
key to register.

**The name** is `meshi-<namespace>-<account>-` and the first 8 digits of
the key's MD5 fingerprint, such as `meshi-default-robot-main-0fd0d53a`
for a key whose fingerprint starts with `0f:d0:d5:3a`. Two keys of one
account so have two names, and Robot shows the fingerprint beside each.
A key that the ISP has already, under whatever name, is found and keeps
its name. That is so for a key that you added by hand, and for one that
an earlier meshi registered as `meshi-<namespace>-<account>`, without the
digits.

**What you see.** The account's card has the key's name at the ISP, and
so has the status, once a sync has looked for the account's present key:

```console
$ kubectl -n default get macct robot-main -o jsonpath='{.status.ssh.atISP}{"\n"}'
{"name":"meshi-default-robot-main-0fd0d53a"}
```

`message` beside the name says why a sync could not look, or why the ISP
did not take the key ([what the messages
mean](troubleshooting.md#the-key-is-not-at-the-isp)). That is no failure
of the account: its syncs go on, and each one tries again.

**meshi puts the key back.** `registerKey` means that the key is to be
there. When somebody removes it at the ISP, the next sync registers it
again. To have it gone, turn the setting off first, then remove the key
at the ISP.

**Without the setting**, meshi registers the key only when it needs it:
when somebody acquires a host [through the rescue
system](hosts.md#acquiring-through-the-rescue-system), or
[installs](hosts.md#installing-an-operating-system) one, and the ISP does
not have the key yet. The name is the same.

**meshi removes no key there.** A key stays at the ISP when the account
gets a new one, when the setting is turned off and when the account is
deleted. It opens nothing by itself: it gets into a server that somebody
orders with it, into a rescue system that somebody arms with it, and into
a new system that somebody installs with it at the ISP. The account's
`status.keysAtISP` lists the keys that meshi registered, with their
fingerprints, names and since when, at most 16 (the oldest go first). A
key that the ISP had already is not in it:

```console
$ kubectl -n default get macct robot-main -o jsonpath='{range .status.keysAtISP[*]}{.name} {.fingerprintMD5} {.registeredAt}{"\n"}{end}'
meshi-default-robot-main-0fd0d53a 0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16 2026-12-12T10:03:11Z
```

Remove a key you no longer use by hand: in Robot's key management, or in
the Cloud project's SSH keys, by the fingerprint above (both show the MD5
form). `status.keysAtISP` goes on listing it; meshi does not look whether
the keys that the account no longer uses are still there.

**Several accounts in one project.** Each account has its own key and
registers it under its own name. Choose the key of the account that is to
acquire the server: the others cannot log in to it.

### A password instead of a key, or as well

meshi can log in with a password too: instead of a key, or as a second
way when a server refuses the key. The user and the port are the
account's, as for the key (`root` and `22` unless you set others).

- **The key first.** With both, meshi offers the key first, then the
  password, in one connection: by password login, then by
  keyboard-interactive login, where it answers the password to the
  server's prompts. It answers one round of prompts; when a server asks
  again (a second factor, or a new password), meshi gives no answer and
  the login fails.
- **Only to a host key meshi knows.** meshi sends the password only to
  a server whose host key an inspection or an acquisition has recorded
  ([host keys](#host-keys)), after a login with the key, say. A server
  without a recorded key gets no password: with a key, meshi tries the
  key alone; with a password only, it does not connect at all, and the
  inspection fails with the reason `HostKeyUnknown` and a message that
  names the setting below (a host that waits for its acquisition keeps
  waiting, with the same advice). A server whose key changed gets
  nothing, as always. A recorded host key is only as trustworthy as the
  first login that recorded it, one with the key included: a fake
  server can let any key in. Someone between meshi and the server at
  that first login has their host key recorded, and gets the password
  at a later login by refusing the key. Before you give an account
  that has a key a password too, check the recorded fingerprints
  against the servers ([host keys](#host-keys)).
- **`passwordToNewHostKey: true`** lets the password go to a new server
  as well: meshi trusts the first host key the server presents, and
  records it, but [not a rescue system's](#host-keys). That is a risk:
  someone between meshi and the server at
  that first connection gets the password, and with it every server of
  the account that has it. With [acquisition](#acquisition) on, meshi
  makes that first connection by itself to each server that comes to the
  account later (where it [takes the new servers](#new-servers-by-themselves): to those that
  may be new); to those that were there before, when somebody asks for
  it. Turn it on
  only where you trust the network between meshi and the servers, and
  off again once their keys are recorded.

  On a Hetzner Cloud account it has a second meaning, also without a
  password: it allows what [the setting of its
  own](#a-rescue-systems-first-host-key) allows. Do not turn this one on
  for that: it lets the password go to new host keys as well.
- **A wrong password** fails the inspection with `the server refused the
  password` (reason `LoginRefused`); the message names the ways meshi
  tried, never the password. The automatic inspection and acquisition
  try a host again only after an hour, so a wrong password does not
  hammer the server. Correct it and inspect, or acquire, on request.
- **A password that must be changed at the first login** does not work:
  the server lets meshi in and runs nothing. The inspection fails with a
  message that says so (reason `LoginRefused`). Log in once by hand, set
  a new password, and give the account that one.

**What a password cannot do that a key can.** A key in
`authorized_keys` can be held to meshi's addresses (`from=`) and to
commands without forwarding or a terminal (`restrict`; `restrict,pty` lets [a
terminal](security.md#the-terminal) through)
([above](#2-authorize-it-on-the-servers)). A password has no such
limits: whoever has it logs in from anywhere, with all the user may do.
And one password per account opens every server that has it. Prefer a
key; use a password where you cannot put a key on the servers yet. For a
password that only one server has, give that server [a login of its
own](hosts.md#a-server-with-a-login-of-its-own) instead.
meshi does not yet put the key it made on a server after a password
login: you add it ([roadmap](roadmap.md#ssh-with-a-password)).

**The server must take passwords.** OpenSSH takes them with
`PasswordAuthentication yes` or `KbdInteractiveAuthentication yes`, and
for `root` only with `PermitRootLogin yes`: the usual default,
`prohibit-password`, refuses every password for root. The systems ump
installs set no password at all.

The password goes into a Secret in the account's namespace, under the
key `password`. Write it to a file first, so that it does not end up in
your shell history; meshi drops a line break at the end of the value,
as a file written with `echo` has one:

```console
$ kubectl -n default create secret generic robot-main-root-password \
    --type=kubernetes.io/basic-auth \
    --from-file=password=./ssh-password
$ rm ./ssh-password
```

and the account names it, with a key or without one:

```yaml
  inspection:
    sshKeyRef:                  # optional when there is a password
      name: robot-main-ssh
    passwordRef:                # optional when there is a key
      name: robot-main-root-password
    passwordToNewHostKey: false # default: the password only to a recorded host key
```

Kubernetes refuses an `inspection` with neither (`give sshKeyRef,
passwordRef or both: meshi logs in with a key or a password`). meshi
refuses, before any login, a `passwordRef` that names a Secret an
account of the namespace uses as its credentials (reason
`SecretNotAllowed`): a Robot web service user's Secret holds a
`password` too, and meshi would send it to every server it inspects. It
refuses the Secret that it made for [a server's own
login](hosts.md#a-server-with-a-login-of-its-own) in the same way.
Give your password Secret a name the API never writes (not
`<name>-ssh-password`): a new password through the API or the UI goes
only into a Secret the API made, and for yours you change the Secret.

With the API, send the password itself; the API writes it into the
Secret `<name>-ssh-password` (type `kubernetes.io/basic-auth`, labeled
and owned like `<name>-ssh`):

```console
$ jq -n --rawfile pw ./ssh-password \
    '{inspection: {password: ($pw | rtrimstr("\n")), user: "meshi-inspect", auto: true}}' |
  curl -sS -X PATCH http://localhost:8080/api/v1/accounts/default/robot-main \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    --data-binary @-
```

In a patch, a key or a password you leave out is kept (the key above),
a new one replaces it, and `null` removes it (`"sshPrivateKey": null`,
`"password": null`) and deletes the Secret the API made for it. The
account must keep a key or a password, or turn inspection off
(`"inspection": null`); otherwise the API answers `422`. The other
settings (`user`, `port`, `auto`, `passwordToNewHostKey`) are taken as
sent, and their defaults when left out. The API takes passwords of up
to 1024 bytes without control characters (a line break copied with it
would never log in). Its answers say only `"passwordSet": true`, and the
audit log's `api.write` event records who set, replaced or removed it
(`password: set`), never the value. The UI's account dialogs have the
same: a password field that is never filled in again, **set** once
saved, and **Replace it** and **Remove it** ([web
UI](ui.md#inspection-settings)). A new password goes only into a Secret
the API made: for a Secret of your own that the account names, the API
answers `409` (`it is the account's own password Secret, which meshi
does not write; change its password with kubectl`); change the password
in that Secret instead. A patch that writes several Secrets (new
credentials, a new key, a new password) checks them all first, so such
a refusal changes nothing.

### Running inspections

- **On request:** the `inspect` operation, from the host's page in the
  UI, `POST /api/v1/hosts/default/robot-main-2345678/actions` with
  `{"action": "inspect"}`, or the operation annotation
  ([hosts](hosts.md#with-kubectl-annotate)).
- **By itself**, with `auto: true`: meshi inspects every host of the
  account that is listed, on, has an IPv4 address, has had its details
  read, has no facts from an inspection yet, is not archived, held or
  claimed by a cluster, is not kept `Pending` by its acquisition, is not
  a server that [was there
  before](concepts.md#servers-that-were-there-before) and that nobody has
  looked at, and has
  no operation request waiting. A host whose inspection failed is not
  tried again by itself within the hour. The account's syncs ask for
  these inspections, so they start with the next sync (at once when you
  have just changed the account).

`auto` governs inspections only. With the account's
[acquisition](#acquisition) on, meshi logs in to each new host whatever
`auto` says, and the host has its facts from that login; `auto` then
has nothing left to inspect but the new hosts that someone accepted.
The servers that were there when acquisition was turned on it leaves to
people, those that stayed `Available` included. An account whose
acquisition was on before meshi told these servers apart has none that is
marked: there `auto` still inspects the hosts that stayed `Available`.

A host without an IPv4 address cannot be inspected: meshi logs in at
that address only.

An inspection takes at most 60 seconds for the login and the hardware,
and then at most 75 seconds to look at what is on the disks. Its outcome
is in the host's `status.inspection` (`hostKey`, `lastInspected`,
`lastError`), its `Inspected` condition and `status.lastOperation`; what
was on the disks is in `status.disks`.

### What an inspection runs

One POSIX shell script of read-only commands, run in the C locale. It
reads:

- `id -u` (whether the login user is root),
- `uname -m` (the architecture),
- `nproc` (or `getconf _NPROCESSORS_ONLN` where `nproc` is missing),
  `lscpu -J` where it is installed, and `/proc/cpuinfo` (the CPU),
- `lsmem -b --summary=only` (the memory installed) and `/proc/meminfo`
  (its `MemTotal`, used where `lsmem` is missing),
- `lsblk -J -b -d -o NAME,SIZE,ROTA,TYPE,TRAN,MODEL,SERIAL,WWN,REV`
  (the disks, with their World Wide Name and firmware revision; the
  same without `WWN,REV` where `lsblk` does not have them; loop, RAM,
  zram, network block, optical, floppy, software RAID and device-mapper
  devices are left out),
- the files `sys_vendor`, `product_name`, `product_serial`,
  `product_uuid`, `board_vendor`, `board_name`, `board_serial`,
  `bios_vendor`, `bios_version` and `bios_date` of `/sys/class/dmi/id`
  (what the firmware says of the machine: its maker, model, serial
  number and UUID, the board's and the BIOS's),
- whether `/sys/firmware/efi` exists (the server booted by UEFI, else
  by BIOS),
- `/proc/self/mountinfo` with `awk`, and whether
  `/etc/ump-rescue-version` exists (whether the system runs from memory,
  as a rescue system does, or from a disk),
- `/sys/class/net/*/address` and `/sys/class/net/*/speed` of the
  interfaces that have a `device` (the physical network interfaces).

A command that is missing leaves its part empty. It writes nothing,
installs nothing and changes no setting; it runs no `ip` and no
`dmidecode`. The DMI serial numbers and the UUID are readable by root
only: logged in as another user, they stay empty, and the rest is read
as usual. The script is `inspect.Script` in
`internal/inspect/inspect.go`.

Then, on the same connection, a second script looks at [what is on the
disks](hosts.md#what-is-on-the-disks). It is ump's
(`install/survey.sh` in [ump](https://github.com/ofzhur/ump), started
with `inspect.LookCommand`), and it reads:

- of the machine: its architecture, whether it booted by UEFI or BIOS,
  its maker, model, serial number and UUID (`/sys/class/dmi/id`), its
  clock, how long it has been running (`/proc/uptime`), the ID of this
  boot (`/proc/sys/kernel/random/boot_id`), and which of the tools below
  are installed,
- the block devices, with their sizes, models, serial numbers and World
  Wide Names and how much was written to them since the boot
  (`/sys/class/block`, `/run/udev/data`), and what is mounted or swapped
  to (`/proc/self/mountinfo`, `/proc/swaps`),
- what each of them holds, by its signature: `blkid`, and, where they are
  installed, the tools of LVM, software RAID, btrfs and ZFS (`pvs`,
  `vgs`, `lvs`, `mdadm --detail` and `--examine`, `btrfs filesystem
  show`, `zpool list`), and `dumpe2fs -h` and `xfs_db -r` for file
  systems that nobody mounted,
- how much of the mounted file systems is used (`df`),
- of the system: `os-release`, the host name, `/etc/fstab` and
  `/etc/crypttab` (what is mounted where, and what is encrypted), which
  devices the links under `/dev` that these two name lead to, and
  whether `/etc/cryptsetup-keys.d` has a key file for a volume, not what
  is in it,
- the sizes (`du`) of a short list of folders where data usually is:
  `/srv`, `/data`, `/home`, `/root`, `/opt`, `/var/www`, `/var/mail`,
  `/var/vmail`, `/var/opt` and those of databases, containers, virtual
  machines and the like in `/var/lib`, and of places where more of the
  system's own file system is mounted; on btrfs, `find` looks for
  subvolumes in them, which `du` leaves out,
- only for an `inspect` with the parameter `folders`: the sizes of all
  folders up to two levels deep on each system's root (`du -x -d 2`), of
  which the names and sizes of the 64 largest leave the server, home
  folders and so the names of users among them,
- samples of a disk or partition without a signature, and of a disk with
  a partition table and nothing in it: whether the first and last 4 MiB
  and 64 places between them hold zeros. Of these, only the number of
  bytes that are not zero and a checksum leave the server.

It writes nothing on the disks, starts no array, activates no volume,
opens no encryption and mounts nothing. Reading folders and samples runs
with the lowest priority. The script has 60 seconds and ends by itself;
meshi waits 15 seconds longer. It needs root: logged in as another user,
meshi starts it with `sudo -n`, where that asks for no password, and
without root the disks stay not looked at. A look that fails does not
fail the inspection. What leaves the server, and what does not, is in
[security](security.md#what-is-on-the-disks).

### Host keys

The first inspection of a host trusts the SSH host key the server
presents and records its SHA256 fingerprint in
`status.inspection.hostKey` (for a server that presents an SSH host
certificate, the fingerprint of the certificate's key: a renewed
certificate is the same server). Hosts whose certificate fingerprint
was recorded by an earlier meshi get one `HostKeyMismatch` after the
upgrade; clear the recorded fingerprint once, as below. Every later inspection compares: a server
that answers with another key is refused, before meshi offers it a key
or a password, never accepted, and the inspection fails with a message
such as

```
inspecting 203.0.113.11:22: the SSH host key differs from the recorded one:
the server answers with SHA256:Xb9..., the first inspection recorded SHA256:4fQ...;
refusing to log in (if the server was reinstalled, make meshi forget the recorded key:
with meshi host forget-key, or on Kubernetes by clearing hostKey and loginHostKey in status.inspection of its MeshiHost)
```

A new host key is expected after a reinstall. Anything else (the same
system, a different key) can mean that someone is between meshi and the
server; find out before you trust the new key. To check the recorded
fingerprint against the server, compare it with

```console
# for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done
```

on the server (through the ISP's console, or a connection you trust).
When you trust the new key, clear the recorded one; the next inspection
records the new key (an account with a password only needs
`passwordToNewHostKey` for that one inspection, or a key):

```console
$ kubectl -n default patch mhost robot-main-2345678 --subresource=status --type=merge \
    -p '{"status": {"inspection": {"hostKey": null, "loginHostKey": null}}}'
```

`--subresource` needs kubectl 1.24 or newer, and you need `patch` on
`meshihosts/status`. [Without Kubernetes](install.md#commands) a command
does it, which shows the key first and asks:

```console
$ meshi host forget-key default/robot-main-2345678
```

These are the only supported ways to reset a host key. The trust model
is described in [security](security.md#ssh-inspection).

**A server with a login of its own** has its key elsewhere. The key that
somebody confirmed for the login is in `spec.login.hostKey`: when the
server shows another one, set the login again with the new key
([the server's host key](hosts.md#the-servers-host-key)). `meshi host
forget-key` refuses while the login names a key. Without a confirmed key,
meshi records the one it sees in `status.inspection.loginHostKey`, and
both ways above clear that one too. meshi never sends the account's
password to a key that only the server's own login saw.

A rescue system has a host key of its own, new at each boot. Of one that
it starts itself, meshi keeps the key only for the operation, never in
`status.inspection.hostKey`: the recorded key of the server's own system
stays as it is ([acquiring through the rescue
system](hosts.md#acquiring-through-the-rescue-system)).

**A server that runs from memory**, though meshi did not start its rescue
system, was handed over so by its ISP, or somebody booted it. The script
of an inspection or an acquisition asks the system what it runs from:

- **No key is recorded for the server yet:** none is recorded now. Until
  a system answers that runs from the server's disks, each login trusts
  the key that it sees. With `passwordToNewHostKey`, the account's
  password can go to that key each time. A server that always runs from
  memory, or over the network, is one that never gets a recorded key.
- **A key is recorded:** a rescue system has another one, so meshi does
  not log in (`HostKeyMismatch`). Leave the recorded key as it is, and
  inspect the server once its own system runs again.
- **The system cannot tell**, and no key is recorded yet: then meshi
  records the key, as it does for any other system, and the operation's
  message ends with `the server cannot tell whether it runs from memory, as
  a rescue system does: meshi recorded its host key`. So it is at any login
  to a rescue system while one of the server's disks is mounted there, also
  after logins that recorded none. Unmount it before you ask for an
  inspection. If the key was recorded, clear it as above once the server
  runs another system.

## Acquisition

With an account's acquisition on, each of its servers is looked at
before the host is `Available`: meshi logs in over SSH with the
[inspection settings](#ssh-inspection) above, reads the hardware and
the health of the disks, and compares them with what the provider says
the server has. It also looks at [what is on the
disks](hosts.md#what-is-on-the-disks), which keeps an acquired host
`Pending` while something on them waits for [a
decision](hosts.md#what-happens-to-a-servers-disks). Until then the host
is `Pending` and says what it waits for. How that looks on
a host, what is checked, and what to do when a host does not get through
is in [hosts](hosts.md#acquisition).

```yaml
spec:
  acquisition:
    enabled: true
```

| Account | Acquisition |
|---|---|
| added in the UI | on; the dialog's **Acquire hosts before they are Available** turns it off |
| added through the API | on, unless the request has `"acquisition": {"enabled": false}` |
| written with kubectl, in git or in the chart's values | off, unless it has `spec.acquisition` |
| from before meshi had acquisitions | off, until somebody turns it on |

`--acquisition-for-new-accounts=false` (Helm:
`acquisition.enabledForNewAccounts: false`) turns the default for the
UI and the API off.

**Turning it on.** Hosts that are `Available` at that moment stay so,
unless you also have the servers [wait in the rescue
system](#servers-that-wait-in-the-rescue-system). Every other host waits for its acquisition: those that are `Pending`,
and those claimed, [held](hosts.md#held-hosts-and-release), in
maintenance, archived or missing once they are given back, released, out of
maintenance, restored or listed again. New hosts wait from the start.
The first sync that goes through marks every host the account has then
(`status.acquisition.arrival: Before`): its server was there before, so
meshi logs in to it only when somebody asks for it ([servers that were
there before](concepts.md#servers-that-were-there-before)).

**Turning it off.** The hosts that waited, failed or were ruled out
become `Available` with the sync that the change starts (on a paused
account, once it is resumed). The records of the acquisitions stay, and
so does the mark of the servers that were there before: `auto` inspects
none of them that nobody has looked at. Turned on again, acquisition
marks every host there is by then.

```console
$ kubectl -n default patch macct robot-main --type merge -p '{"spec": {"acquisition": {"enabled": true}}}'
```

With the API, `{"acquisition": {"enabled": true}}` in a `PATCH`, and
`null` removes the setting; in the UI, it is in the account's edit
dialog. Both need `accounts.write`. An account whose servers are to wait
in the rescue system needs acquisition: turn both off together
(`{"acquisition": {"enabled": false, "rescue": {"required": false}}}`), or
the answer is `422`.

**When meshi acquires by itself.** It asks for an acquisition of each
host whose server came after acquisition was turned on, that waits and is
listed, on, has an IPv4 address and has had its
details read, once the account has a key, or a password it may send to
that host, or the server has [a login of its
own](hosts.md#a-server-with-a-login-of-its-own). A Robot server whose
power Robot does not tell counts as on once Robot has it as `ready`,
where the account has a key or the server a login of its own. Two cases
wait for you to ask for `acquire`: an account with a password alone, and
one with `passwordToNewHostKey` and a password beside its key, for a server
without a recorded host key. There meshi does not send the password by
itself. The host first seen longest ago comes first, at most 2 of an
account at a time
(`--max-automatic-operations-per-account`; Helm:
`maxAutomaticOperationsPerAccount`), and all accounts together leave a
worker free for people's requests, unless there is only one
(`maxConcurrentOperations: 1`); the accounts take turns. A host whose
acquisition failed is tried again after an hour, behind the hosts that
wait for their first. One that is ruled out is not: ask for `acquire`
when the server is put right, or accept the host.

An account without inspection settings can have acquisition on: its
hosts then wait until someone gives them a login of their own or accepts
them.

meshi never acquires a host [through the rescue
system](hosts.md#acquiring-through-the-rescue-system) by itself for the first time:
that restarts the server, and somebody has to ask for it. There are two exceptions, both
only where the account wants its servers there: a server that waited there
and restarted it [moves back](hosts.md#when-a-server-that-waits-restarts), and [new
servers](#new-servers-by-themselves) it moves there where the account says so.

### Servers that wait in the rescue system

`Available` says that nothing is in the way of an install. It says nothing
of what the server runs: its old system may be up, or it may be off. An
account can have it mean more: **the server waits in the ISP's rescue
system, and an install can start right there.**

```yaml
spec:
  inspection:
    sshKeyRef:
      name: robot-main-ssh
  acquisition:
    enabled: true
    rescue:
      required: true
```

| `required` | A host of the account is `Available` |
|---|---|
| `true` | only while its server [waits in the rescue system](hosts.md#a-server-that-waits-in-the-rescue-system) and answers there. Its disks look empty, or somebody decided about them. Where that decision [keeps the data](hosts.md#keeping-the-data), the old system has to have [shut down before the move](hosts.md#keep-on-waiting). A server that restarts there [is moved back](#moved-back-after-a-restart), unless its data is to be kept |
| `false` | as it always was: what its server runs does not matter |
| absent | as with `false`; nobody has answered yet, and the UI asks |

<a id="what-a-new-account-starts-with"></a>
**What a new account starts with:**

| The account | `required` | [`newServers`](#new-servers-by-themselves) |
|---|---|---|
| added in the UI | on: the box is ticked, and you can untick it. On Hetzner Cloud it takes the trust in [a rescue system's first host key](#a-rescue-systems-first-host-key) with it, and the dialog says so. Without an SSH key it is off, and nobody has answered | on with it: a box of its own is ticked, and you can untick it. It is off for whoever may not install (`hosts.install`) |
| added with the API, and the request does not have `rescue.required` | on, where acquisition is on and the account has an SSH key. `trustFirstHostKey` is not set for you: the answer's `acquisition.rescue.problem` says that a Hetzner Cloud account lacks it, and no host of it is `Available` before you set it | off, unless the request says so |
| written with kubectl, in git or in the chart's values | not answered, unless you write it | off, unless you write it |
| there before the upgrade | not answered: meshi changes no account by itself | off |

Where meshi runs with `--acquisition-for-new-accounts=false`, the UI's box starts
off, and an account from the API has it only where the request turns acquisition on.
For a script that wants the other meaning of `Available`, send `"rescue":
{"required": false}`.

**What it needs.** Acquisition; the account's SSH key, as the rescue
system lets nobody in without one; an ISP that has a rescue system and
power control, as both of Hetzner's have; and on Hetzner Cloud that the
account [trusts a rescue system's first host
key](#a-rescue-systems-first-host-key). The API refuses it otherwise
(`422`), and the UI shows the box in grey with what is missing. The API
does not take away what a `true` needs either. Kubernetes refuses it
without `enabled: true` only. An account written with kubectl that lacks
the rest has no host that becomes `Available`, and the account's card says
why.

**Turning it on restarts nothing.** The hosts that are `Available` while
their servers do not wait there become `Pending`, at once, and each says so
(`nobody moved it to the rescue system yet`). A server that waits there already is
[moved back](#moved-back-after-a-restart) from then on when it restarts. Hosts that are claimed, held
or in maintenance keep their phase; once given back, released or out of
maintenance, the same holds for them. meshi logs in to no server because of it.

**Making servers ready** is a person's work. The hosts page and the account's
card say how many hosts are `Pending` for that, and **Make them ready for an
install…** there opens [one dialog for all of
them](hosts.md#many-servers-at-once). For each server:

1. **Look** at one that was there before, as in [every
   account](#from-a-new-account-to-available-hosts).
2. **Move it** with **Make ready for an install…**, on the host's page or for
   the hosts that you select (`acquire-rescue` with `then=wait`). It has the server's old system
   [shut down](hosts.md#the-old-system-shuts-down-first), and starts the
   server into the rescue system. Whatever runs on it stops, and stays
   stopped. The move acquires the server as well, or meshi has done that
   before.
3. **[Decide about its
   disks](hosts.md#what-happens-to-a-servers-disks)**: before the move, [in the
   same dialog](hosts.md#saying-it-before-the-move), or while it waits. While meshi sees the server ready there, a decision
   does not run out.

**A server whose data is to be kept** can wait there as well. An install that
[keeps the data](hosts.md#keep-on-waiting) starts there where the old system shut
down before the move, and the host is `Available` with that decision then, for that
install and for nobody else. Where the server was reset for the move, or was off
before it, meshi does not know that the data was written out. The host is `Pending`
then and says so: `its data is to be kept, and an install cannot start in the rescue
system: ...`. Start the server from its disks once more, and install then, without
moving it again: the install shuts the system down itself. Only where the account's
key does not get in to that system, move the server again, without the reset. So do
not allow the reset in the move of such a server. [The dialog for many
servers](hosts.md#many-servers-at-once) never does.

A server that comes later is examined by meshi itself, in the system that
it runs. After that it is `Pending`, `not in the rescue system`, until
somebody makes it ready too, or meshi does [by itself](#new-servers-by-themselves).

**What happens afterwards:**

| What happens | What follows |
|---|---|
| somebody installs on the server | it leaves the rescue system with the install, and its host is held for it. Once somebody [releases](hosts.md#releasing-a-host) the host, it is `Pending`, `anna installed debian-13 on it`: the server runs its new system. It is `Available` again when somebody has made it ready again and its disks are free or decided about: the release [frees them](hosts.md#releasing-and-the-disks) only if it says so |
| an install ends before the server leaves the rescue system: somebody cancels it, or ump's rescue system cannot be loaded | nothing: the server waits on, and its host is as it was |
| an install ends there as the disks are not those that somebody decided about | the server waits on. Its host is `Pending`, `the disks changed since anna decided: ...`, until somebody decides again |
| the server restarts: a power cut, a reset at the ISP | **it starts its old system, and [meshi moves it back](#moved-back-after-a-restart).** meshi sees the restart within about 10 minutes; until then the host is still `Available`. Then it is `Pending`, for some minutes where nothing is in the way. One whose data is to be kept stays `Pending`: a person installs on it as it is, or moves it |
| somebody reboots it or switches it off with meshi | its host is `Pending` at once |
| nothing answers there any more | within 5 minutes of the look that found it so the host is `Pending`, `does not answer`; `Available` again once the server answers |
| its host is archived and restored, or `Missing` and listed again | it is `Pending` until meshi has looked at the server again, a minute or two later |
| meshi cannot reach any server, or the account is paused | nothing: meshi does not hold its own trouble against a server |

A server without an IPv4 address cannot wait there. Its host stays
`Pending` and says so: [leave it alone](hosts.md#held-hosts-and-release).

<a id="moved-back-after-a-restart"></a>
**Moved back after a restart, at most 3 times a day.** Nobody asks for this
move, so its rules come first. meshi makes it only where the account has `required:
true`, the system that runs is the one that was shut down for the rescue system, and
nobody has used the server since: it is not held, claimed, archived or in
maintenance, meshi found no other system on it, and nobody asked for anything on it. It
asks that system to shut down.
A server whose data is to be kept it leaves as it is: the system that somebody wants
that data from runs again, and somebody may be at work there. An install that keeps the
data starts from that system without a move.
One that does not runs on, and its host is `Pending` until a person decides. These
moves come after all that people ask for, and one server of the account is moved so at
a time. After the third within 24 hours meshi leaves the server alone: it goes on
restarting, and somebody has to look. [Hosts](hosts.md#when-a-server-that-waits-restarts)
has all of it.

If you want to use a server again that waits, start it from its disks with
meshi, and [leave it alone](hosts.md#held-hosts-and-release). A reset in the ISP's
console looks like a power cut, and meshi moves the server back. The same goes for a
**second meshi** with the ISP's account, or an older copy of it: it does not know what
is asked for in the other. Have one of them use the account, and pause it in the other.
Two accounts of one namespace that have the same server meshi sees, and moves nothing
back then: that server may be held, or in use, in the other one. In two namespaces it
does not look for that.

**Turning it off restarts nothing either.** The hosts are `Available` or
`Pending` by the rules of the other accounts. There a decision about the
disks for an install of your own is not enough: such a host can become
`Pending` ([`DisksFree`](hosts.md#the-condition-disksfree)), and you can
install on it all the same. Servers that wait go on waiting, and meshi
goes on looking at them there, but moves none back after a restart, and drops the
moves of its own that wait for their turn. It turns [the setting for new
servers](#new-servers-by-themselves) off too. Start the servers from their disks when you want
their systems back.

**The ways to set it.** All need `accounts.write`, or the right to write
the object:

- in the UI, the box **Available means: waits in the rescue system, ready
  for an install** in the account's dialogs. It turns acquisition on with
  it, and on Hetzner Cloud the trust in the first host key;
- with the API, `PATCH` with `{"acquisition": {"enabled": true, "rescue":
  {"required": true}}}`. What the request leaves out of `rescue` stays, and
  so does all of it when `rescue` is left out. `required` `false` or `null` turns
  `newServers` off as well, unless the request names that;
- with kubectl:

```console
$ kubectl -n default patch macct robot-main --type merge \
    -p '{"spec": {"acquisition": {"enabled": true, "rescue": {"required": true}}}}'
```

- in the chart's values, `acquisition.rescue.required` of the account
  ([Helm](helm.md#accounts-from-values)).

meshi's [audit log](security.md#the-audit-log) has who changed it in the UI
or with the API, from what and to what. A change with kubectl, the chart or
git is not in it: see the audit log of Kubernetes, or git.

**The question.** An account that nobody has answered for (`required` is
absent) and that has hosts is asked about once: on the hosts page and on
its card, `In this account Available does not mean that a server is ready
for an install: it may run its own system, or be off.` There are two
answers. **Have them wait in the rescue system…** opens the account's
dialog at the box, where nothing changes before you save. **Leave it as it
is** writes `required: false`, which changes no host, and nobody is asked
again. Only people who may change the account see it. `"rescue": null` in
a `PATCH` takes the answer back.

**An account in git, or in the chart's values**, is not changed by meshi.
Put `rescue: {required: false}` or `true` there: an answer that somebody
gives in the UI is undone by a GitOps tool that has the whole
`acquisition`, or stays beside it, as your tool does with fields that git
does not have.

#### New servers by themselves

You order a server and choose the account's key for it. The ISP installs the system that
you chose, and meshi would examine the server and wait for you. With `newServers` it goes
on: **it restarts the new server into the rescue system, and the host is `Available`
without anybody having done anything.** The server's fresh system may be erased then.

```yaml
spec:
  acquisition:
    enabled: true
    rescue:
      required: true
      newServers: true
```

**The rule to know:** do not order servers with this key that meshi is not to have. A
server of the account that takes the key, and holds nothing but the system that the ISP
installed, is meshi's, as long as nobody has logged in to it.

**Which server is new.** Only one that comes to the account while meshi is watching:

1. When the setting is turned on, meshi begins a list of the account's servers. The ones
   that are there are not new, and never will be.
2. The list is closed once two complete listings in a row have the same servers, at least
   10 minutes apart. With the default `syncInterval` that is the second sync. The
   account's card says then from when on a server is new.
3. A server that comes after that, and that meshi has never listed in this account, may be
   new. It is moved once [its system proves
   it](hosts.md#a-new-server-that-meshi-moves-there-by-itself).

So **the first servers of an empty account wait for you**: a listing without any server
never closes the list, as an ISP's API that answers wrongly does the same. Make the first
one ready by hand, or have it there before you turn the setting on.

A server is not taken for new where meshi cannot know. It is left to a person, and its host
says why:

- it came while the list was open, or meshi was not running, was started anew before the
  server had moved, or the account was paused;
- its credentials were changed meanwhile, so the servers are listed anew;
- the listing it came with was incomplete, or had more than 25 servers that meshi did not
  know;
- no sync had gone through for more than 7 days;
- the account has had more than 2000 servers;
- another account that this meshi has, of any namespace, has the same server.

**What a new server goes through** takes a few minutes after its sync: meshi acquires it,
asks its system how old it is and who has logged in to it, decides that this system may be
erased, and moves the server as in any `acquire-rescue` with `then=wait`. The move is asked for by `meshi` with the
reason `new server`. It waits behind the moves of people and [moves back after a
restart](#moved-back-after-a-restart), one server at a time, and counts for [the moves of
the hour](#how-many-moves-an-hour). When a move does not go through, meshi leaves that
server to you and waits an hour before it moves the account's next new one: what stood in
the way may stand there again. [Hosts](hosts.md#a-new-server-that-meshi-moves-there-by-itself)
has all of it, and how to stop it for one server.

A server ordered without a system [waits in the ISP's rescue
system](#a-server-in-the-isps-rescue-system) already. With empty disks it is ready there.

**What changes for the other servers.** With the setting on, meshi logs in by itself only
to servers that may be new. Without it, it does so with every server that comes later. A
server that is left to a person waits for that person, as [one that was there
before](concepts.md#servers-that-were-there-before) does.

**Turning it on** needs `accounts.write`, and `hosts.install` in the account's namespace:
whoever turns it on says of disks that nobody has seen yet that they may be erased. It
needs `required` and all that [that needs](#servers-that-wait-in-the-rescue-system).
Turning it on restarts nothing.

- In the UI, it is the box **Take new servers with this key by itself**, below the box for
  the rescue system. It is ticked for a new account.
- With the API, `{"acquisition": {"enabled": true, "rescue": {"required": true,
  "newServers": true}}}`.
- With kubectl:

```console
$ kubectl -n default patch macct robot-main --type merge \
    -p '{"spec": {"acquisition": {"enabled": true, "rescue": {"required": true, "newServers": true}}}}'
```

- In the chart's values, `acquisition.rescue.newServers` of the account.

The [audit log](security.md#the-audit-log) has who turned it on or off in the UI or with the
API.

**Turning it off** restarts nothing either. Servers that wait in the rescue system stay
there, and their hosts stay as they are. Every other new server is left to you, also one
whose move waits for its turn or has begun: meshi asks no server to shut down any more, and
one that went down already it starts from its disks again. Only a server that is on its way
into the rescue system by then arrives there. Pausing the account does the same.

**Two meshis on one ISP account** know nothing of each other. Each takes the other's logins
for somebody's, and leaves a server to you that the other logged in to first. Have the
setting on in one of them only, and give each its own key. The same goes for a copy of
meshi's database that runs beside the original. A backup that is put back, or a cluster that
is set back, does no harm: a server is new only where the meshi that runs now saw it
come.

**What the ISP's system has to show.** Three things, or the server is left to a person:

- Its SSH host keys and its `/etc/machine-id` were made for this server, by the system itself
  at its first start or by the ISP's installer before that, and its clock is right: meshi reads
  the age of the system from them.
- Its log (systemd's journal) goes back to before the host keys, or, on its disks, to [the
  system's very first start](hosts.md#a-system-that-an-installer-made). It has the logins over
  SSH: meshi reads there that nobody has logged in but meshi.
- It has no other service open to the network. The cloud images of Rocky Linux 10 and CentOS
  Stream 10 have Cockpit on port 9090, where one can log in, so meshi leaves these to you.

The cloud images of Debian 11 to 13, Ubuntu 22.04 to 26.04, AlmaLinux 8 and 9 and Rocky
Linux 9 do all three in a virtual machine, and Hetzner Cloud's Ubuntu 26.04 does on a real
server. At Hetzner Robot the installer (`installimage`) makes the host keys in the rescue
system. The Debian 13 that it installs keeps its log on its disks, and shows its first start. One
that keeps its log in memory is left to a person there. That a server ordered at Robot goes
through is still [to be tried](roadmap.md#acquisition-before-available). A server ordered
with cloud-init user data is left to a person, too: somebody has plans for it. [After a
restart](hosts.md#a-new-server-that-meshi-moves-there-by-itself) meshi moves a new server back
only where its log is on the disks.

`status.acquisition.known` has the list:

```console
$ kubectl -n default get macct robot-main -o jsonpath='{.status.acquisition.known}' | jq '{closedAt, message, servers: (.ids | length)}'
{
  "closedAt": "2026-12-26T09:14:02Z",
  "message": null,
  "servers": 12
}
```

#### Where the servers are

The account's card counts its servers: `9 ready`, `1 moving`, `1 does not
answer`, `2 not there`, and each number leads to those hosts. The API has
the same in `acquisition.rescue.counts` of the account, beside `problem`,
which says what keeps the account's servers from waiting there. With
kubectl:

```console
$ kubectl get mhost -l meshi.zhurko.de/account=robot-main -o json | jq -r '.items[]
    | .metadata.name as $name | .status.conditions[]?
    | select(.type == "InRescue" and .status == "False") | "\($name) \(.reason): \(.message)"'
robot-main-2345680 NotThere: it restarted: its own system runs again
robot-main-2345681 Moving: a move to the rescue system is asked for, and waits for its turn
```

#### How many moves an hour

meshi [moves at most three servers of an account at a
time](hosts.md#one-move-after-another). On Hetzner Robot it also starts
only as many in an hour as the [200 requests](#rate-limit-and-sync-interval)
leave room for: 40 stay for refreshes, power actions and what goes wrong,
the syncs take theirs, and meshi counts 20 for a move. An ordinary one takes
[14 to 16](#rate-limit-and-sync-interval), and one whose server is slow to shut
down some more. A move that began earlier and is not at its end counts as well.
So the `syncInterval` decides how fast many servers are moved:

| Ready servers | `syncInterval` | Requests an hour for syncs | Moves an hour |
|---|---|---|---|
| 5 | `15m` | 24 | 6 |
| 12 | `15m` | 52 | 5 |
| 40 | `15m` | 164 | 1 |
| 40 | `30m` | 82 | 3 |
| 40 | `1h` | 41 | 5 |
| 48 | `15m` | 196 | 0 |
| 48 | `30m` | 98 | 3 |

**0 means that no move starts.** meshi has a server shut down first, and Robot
might refuse its start then, as the syncs use up the limit. So at least 30
requests an hour have to be left. The moves wait, and say so: `no move starts,
as Robot allows 200 requests an hour and listing 48 servers takes 196 of them;
set a longer syncInterval`. They go on by themselves after that. An account with
more than about 170 servers has no room for a move even at `1h`, and meshi moves
none of its servers.

The account's card says the number and why, and so do `movesAnHour` and
`syncRequestsAnHour` in the account's `acquisition.rescue` of the API. Set a
longer `syncInterval` before you move many: the dialog for [many
servers](hosts.md#many-servers-at-once) says how many moves `1h` would give,
where that is more. This holds for every
`acquire-rescue`, whatever the account means by `Available`, and not for Hetzner
Cloud, whose limit is far away.

#### A rescue system's first host key

Hetzner Robot reports the host keys of the rescue system it arms, and
meshi lets no other in. Hetzner Cloud reports none. So for a Hetzner Cloud
account somebody has to say that meshi may trust the first host key that a
rescue system shows which meshi started:

```yaml
spec:
  acquisition:
    rescue:
      trustFirstHostKey: true
```

`acquire-rescue` and `install` need that there, whatever the account means
by `Available`. No password goes to a rescue system: meshi logs in there
with the account's key only. The risk is another one: someone between meshi
and the server at that moment could answer in its place and make up the
hardware that meshi records ([security](security.md#ssh-inspection)). For
an install of Talos the risk is larger: the [machine
configuration](profiles.md#talos) goes to the server that answers there, and
with it the keys of the cluster
([security](security.md#the-machine-configuration-of-talos)).

In the UI it is the box **Trust a rescue system's first host key**. An
account with the older
[`passwordToNewHostKey`](#a-password-instead-of-a-key-or-as-well) has what
this allows without it. That setting also lets the account's password go to
new host keys, and this one does not. The box is ticked for a new account whose
servers are to [wait in the rescue
system](#servers-that-wait-in-the-rescue-system), as they cannot without it. meshi
turns it on for no other account.

#### Another key while servers wait

A rescue system lets in the key that it was started with, and nothing but a
restart changes that. When the account gets another key, or none, whoever
has the old one can go on logging in as `root` to each server that waits,
and meshi cannot. So the API refuses such a change while servers of the
account are in a rescue system that does not let the new key in (`409`), and
names them:

```
2 servers of meshiaccount default/robot-main wait in the rescue system (robot-main-2345678, robot-main-2345679),
and they go on letting the old key in as root until they restart: send force: true to change the key all the same
```

The UI names them in the dialog, before you confirm, and sends `force`
then. Where you give a key of your own, it cannot tell whether that is the
one that they let in, and says so. It restarts none of them. At meshi's
next look, within about 10 minutes, the hosts say `the account has another
key now`, and those of an account that wants them in the rescue system are
`Pending`. The account's card lists the servers that may still let the old
key in, archived ones too (`openToOldKey` in the API). Move a server there
again, which gives it the new key, or start it from its disks. Do so at
once if you change the key because somebody else may have it.

If the change was a mistake, give the account the old key again. That needs
no `force`, unless other servers were moved there with the key in between. At
meshi's next look, within about 10 minutes, the hosts whose servers still wait
there say `Ready` again. So it is after the key was missing from its Secret
for a while.

The list has the servers that may run a rescue system with the old key,
also those that a failed `acquire-rescue`, or an `install` that failed
before it wrote, left there. A `reset` that the ISP took takes a server from
it. Any other restart does so once meshi has seen another system there: it
looks every 10 minutes, and does not log in for it. A server stays on the
list as long as meshi does not look, on a paused account or while its host is
archived or `Missing`. It stays as well where meshi cannot tell: it shows no
host key, or an operation failed and an unknown system answers. `inspect`,
`reset` or move such a server.

The list does not have a server whose install failed [once it may have
written](hosts.md#when-it-fails-while-writing). Its host is held and says
that the server stays in the rescue system. That one has the old key, too.

meshi can only name the servers that it knows to be there. A key that
somebody changes in a Secret with kubectl, or in a secret manager, is not
refused: the hosts say so after the next look.

### What an acquisition runs

The script of [an inspection](#what-an-inspection-runs), with two more
parts. It writes nothing on the server and installs nothing. Logged in
as root, it also reads:

- whether the server has a BMC: the entries of
  `/sys/firmware/dmi/entries` and an IPMI device (`/dev/ipmi0` and its
  like); where there is a device and `ipmitool` is installed,
  `ipmitool lan print`, of which meshi keeps the MAC and the IP address
  only,
- the health of each disk, for at most 64 disks: `smartctl -n standby
  -H -A`, or `nvme smart-log` for an NVMe drive where `smartctl` is
  missing. It starts no self-test and wakes no disk from standby.

It loads no kernel module. Each of these commands gets at most 10
seconds, and no health check starts later than 60 seconds after the
first. All of this takes at most 3 minutes from the connection on. Then
the acquisition looks at what is on the disks, as [an
inspection](#what-an-inspection-runs) does, for at most 75 seconds.

Log in as root for it. Another user gets the same facts as from an
inspection, the disks' health is not checked, and the host says so
(`the login user is not root`); the number of disks and the memory are
checked all the same. What is on the disks another user sees only with
`sudo` without a password. Install `smartmontools` (or `nvme-cli`) on
the servers' images to have the disks checked: without them a disk's
health is `unknown`, which rules nothing out.

The outcome is in the host's condition `Acquired`, in
`status.acquisition` and `status.lastOperation`, and, as for an
inspection, in `status.inspection`, `status.disks` and the condition
`Inspected`.

## Accounts in GitOps

A MeshiAccount is a plain custom resource and belongs in git like any
other. Its Secret does not: keep the credentials in a secret manager or
encrypt them, and let the cluster produce the Secret.

**External Secrets Operator**, from a secret store you have configured:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: robot-main-credentials
  namespace: default
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: vault
  target:
    name: robot-main-credentials
  data:
    - secretKey: login
      remoteRef:
        key: hetzner/robot-main
        property: login
    - secretKey: password
      remoteRef:
        key: hetzner/robot-main
        property: password
```

**Sealed Secrets**: write the Secret as above, seal it with
`kubeseal --format yaml < robot-main-credentials.yaml >
robot-main-credentials.sealed.yaml`, and commit the sealed one only.
SOPS-encrypted Secrets (Flux) work the same way.

Then commit the account:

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
  hostLabels:
    env: prod
  inspection:
    sshKeyRef:
      name: robot-main-ssh
    user: meshi-inspect
```

The SSH key Secret (`kubernetes.io/ssh-auth`, key `ssh-privatekey`)
and an SSH password Secret (key `password`, named in
`inspection.passwordRef`) come from the secret manager the same way.
meshi makes no key for an account in git; it shows the public half of
yours in `status.ssh`.

[Acquisition](#acquisition) is opt-in there: the default for new
accounts is for those added in the UI or through the API only. Without
`spec.acquisition` the hosts are `Available` once their details were
read. The UI asks once whether the account's servers are to [wait in the
rescue system](#servers-that-wait-in-the-rescue-system); write
`acquisition: {rescue: {required: false}}` into the account, or `true` with
`enabled: true`, and nobody is asked. Only with `true` does meshi [move a
server back](#moved-back-after-a-restart) that restarted there. It moves [new
servers](#new-servers-by-themselves) there by itself only with `newServers: true` as well.

- Rotation is a change in the secret manager. The operator updates the
  Secret, and meshi uses it from the next sync on.
- An account that git manages is changed in git. Changes made in the UI
  or the API (pause, description, sync interval, host labels) to fields
  that git sets are undone by your GitOps tool when it next applies the
  account, and so is turning acquisition on or off there, or having the
  servers wait in the rescue system. Sync now only
  sets an annotation that git does not hold. **New key…** answers `409`
  for a key Secret of your own named `<name>-ssh` (as `robot-main-ssh`
  above); for any other name it points `sshKeyRef` at `<name>-ssh`, and
  your GitOps tool points it back. Change the key in the secret manager
  instead.
- Do not create such accounts with `credentials` in the API: the
  Secret it creates is meshi's, not your secret manager's.
- Hosts are not in git: meshi creates them. Select them by the
  account's `hostLabels` and the system labels ([hosts](hosts.md#finding-hosts)).

## See also

- [Hosts](hosts.md): the inventory, labels, operations, acquisition.
- [Security](security.md): who can read the credentials, the `url`
  setting, the SSH trust model.
- [Troubleshooting](troubleshooting.md): accounts that are not `Ready`
  or not `Synced`, rate limits, failed inspections.
- ump's [provider accounts](https://github.com/ofzhur/ump/blob/main/docs/providers.md)
  and [ISP pages](https://github.com/ofzhur/ump/blob/main/docs/isps.md):
  what each provider does in detail.
