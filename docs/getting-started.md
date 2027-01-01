<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Getting started

This tutorial takes you from an empty Kubernetes cluster to an
inventory of your Hetzner servers, and from there to a server with a
new operating system. You install meshi with Helm, sign in to its web
UI, add a Hetzner Cloud project in the UI and a Hetzner Robot account
with YAML, look at the hosts meshi finds, put one in maintenance, run a
first operation, label hosts for later and install Debian on a server.
Without a cluster you can follow most of it too, [as
below](#choose-your-way).

Steps 1 to 10 change none of your servers. meshi lists them, reads
their details and records what it finds; maintenance and labels are
kept in meshi's own objects, and the one operation you run, a refresh,
only reads. Step 11 installs a system on one server and erases what you
decide: do it only on a server you may erase.

## Choose your way

- **You want to see and operate your servers**, and you have a Kubernetes
  cluster, of any kind. Stay here: the tutorial needs nothing of Cluster
  API.
- **You want the same without Kubernetes.** Install meshi as a package on a
  Linux machine, with Docker Compose, or as a binary: the [quick
  start](../README.md#quick-start) takes you to the UI, signed in as
  `admin`. Then continue here at [3. Add a Hetzner Cloud project in the
  UI](#3-add-a-hetzner-cloud-project-in-the-ui). What the tutorial shows
  in the UI and with the API is the same for you. Leave out what it does
  with `kubectl`, and add the Robot account in the UI as you add the first
  one. Where it reads the token for the API with `kubectl`, make one first,
  as meshi has made none here: with the package that is `sudo meshi token
  rotate admin`, and then `TOKEN=$(sudo meshi token show admin)`.
  [Installation](install.md#a-token-for-a-script) has the other ways.
- **You want the servers for Cluster API.** Follow [Cluster
  API](cluster-api.md) to add meshi to a management cluster with
  `clusterctl init --infrastructure meshi`, then continue here at [2.
  Sign in to the UI](#2-sign-in-to-the-ui). With your servers in the
  inventory, [a first Talos cluster](cluster-api.md#a-first-talos-cluster)
  goes from there to a cluster on them.

All ways lead to the same meshi. With Helm, you can install Cluster API
into the same cluster later ([Helm instead of
clusterctl](cluster-api.md#helm-instead-of-clusterctl)). From a meshi
without Kubernetes nothing leads into a cluster yet, or back, but to add
the accounts again: [installation](install.md) has the choice in one
table.

> **Try it without an ISP account.** In a checkout of the repository,
> `make dev` runs meshi on your machine with a new SQLite database and
> against fake Hetzner Robot and Cloud APIs that serve made-up
> servers: no cluster, no Hetzner account, no real servers. It is the
> quickest way to see the UI and an inventory.
> [Development](development.md) says what `make dev` needs and how to
> use it.

## What you need

Without Kubernetes, only the Hetzner account.

- **A Kubernetes cluster**, version 1.31 or later (the chart's
  `kubeVersion`), and `kubectl` configured for it, with the rights to
  install CRDs and cluster-wide RBAC (cluster-admin on a cluster of
  your own). To try meshi, a local
  [kind](https://kind.sigs.k8s.io/) cluster is enough:

  ```console
  $ kind create cluster --name meshi
  ```

  To keep it, without a cluster at hand, one small machine with
  [k3s](https://docs.k3s.io/quick-start) does. The cluster needs outbound HTTPS to Hetzner's APIs
  (`robot-ws.your-server.de` for Robot, `api.hetzner.cloud` for Cloud),
  and to ump's storage (`ump.zhurko.de`) for the published [OS
  profiles](profiles.md).
- **Helm 3.8 or later**, which installs charts from OCI registries.
- **At least one Hetzner account with servers**: a Hetzner Cloud
  project, a Hetzner Robot account, or both. You create credentials for
  meshi on the way.
- `jq`, if you want to follow the API examples as shown (it only
  formats JSON).

The examples use the names of the rest of the documentation: the Helm
release `meshi` in the namespace `meshi-system`, and the accounts
`cloud-main` (Hetzner Cloud) and `robot-main` (Hetzner Robot) in the
namespace `default`. If your current namespace is another one, add `-n
default` to the `kubectl` commands that name accounts or hosts.

## 1. Install meshi

Install the chart from its OCI registry:

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

Or from a checkout of the repository:

```console
$ git clone https://github.com/ofzhur/meshi.git
$ cd meshi
$ helm install meshi charts/meshi --namespace meshi-system --create-namespace
```

The chart installs the CRDs `MeshiAccount`, `MeshiHost`,
`MeshiHostDisks` and `MeshiOSProfile`, the three CRDs for clusters of
Cluster API and the three of sign-in, meshi's Deployment with
its ServiceAccount and RBAC, the Service `meshi` (port 80 to the container's 8080), and the
ConfigMap `meshi-auth`, which says that people sign in with a password and
a code from an authenticator app. [Installation](install.md) covers the
chart's values, upgrades, uninstalling and clusterctl.

Wait until meshi runs:

```console
$ kubectl -n meshi-system rollout status deploy/meshi
deployment "meshi" successfully rolled out
$ kubectl get crd -l cluster.x-k8s.io/provider=infrastructure-meshi
NAME                                                    CREATED AT
meshiaccounts.infrastructure.cluster.x-k8s.io           2026-12-12T10:00:00Z
meshiclusters.infrastructure.cluster.x-k8s.io           2026-12-12T10:00:00Z
meshihostdisks.infrastructure.cluster.x-k8s.io          2026-12-12T10:00:00Z
meshihosts.infrastructure.cluster.x-k8s.io              2026-12-12T10:00:00Z
meshimachines.infrastructure.cluster.x-k8s.io           2026-12-12T10:00:00Z
meshimachinetemplates.infrastructure.cluster.x-k8s.io   2026-12-12T10:00:00Z
meshiosprofiles.infrastructure.cluster.x-k8s.io         2026-12-12T10:00:00Z
meshirolebindings.auth.meshi.zhurko.de                  2026-12-12T10:00:00Z
meshisessions.auth.meshi.zhurko.de                      2026-12-12T10:00:00Z
meshiusers.auth.meshi.zhurko.de                         2026-12-12T10:00:00Z
```

The inventory is empty for now: `kubectl get macct,mhost -A` finds no
resources. If the rollout does not finish, `kubectl -n meshi-system
describe pod` and `kubectl -n meshi-system logs deploy/meshi` say why.

## 2. Sign in to the UI

meshi made the first administrator, `admin`, with a one-time password. Read
it, then forward a local port to meshi's Service:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

The port-forward runs until you stop it with Ctrl-C; leave it running
in its own terminal for the rest of the tutorial.

Browse to <http://localhost:8080> and sign in as `admin` with that password.
meshi has you scan a QR code with an authenticator app on your phone, type
the code it shows, and choose a password of your own. It shows recovery
codes once: keep them, for the day the phone is gone. Then the hosts page
opens, empty for now. From now on you sign in with your password and a code
of the app.

Other people get a user of their own under **Administration → Users**, with
the role they need. [Authentication](authentication.md) explains users, roles
and sign-in with your company's identity provider;
[installation](install.md) explains how to reach the UI through an Ingress
instead of a port-forward.

## 3. Add a Hetzner Cloud project in the UI

A `hetzner-cloud` account is one Hetzner Cloud project, and its
credential is an API token of that project.

### Create the token

1. In the Hetzner Cloud Console, open the project, then **Security →
   API tokens**, and generate a token.
2. Choose the permission. **Read** is enough for this tutorial and for
   the inventory: listing, refreshes, hardware facts, reverse DNS names.
   Power operations, reverse DNS changes and registering meshi's SSH key
   in the project need **Read & Write**; with a Read token they are
   refused by Hetzner.
3. Copy the token. The Console shows it only once.

### Add the account

1. In the UI, open **Accounts → Add account**.
2. Choose **Hetzner Cloud** (`hetzner-cloud`), then **Next**.
3. Name the account `cloud-main`. It goes into the namespace
   `default`: while all accounts are in one namespace, the dialog asks
   for none ([one namespace or
   several](install.md#one-namespace-or-several)). An account name is
   lower-case letters, digits, `-` and `.`, starts and ends with a
   letter or a digit, and has at most 40 characters; it becomes the
   first part of every host name.
4. Under **Credentials**, keep **Enter them** and paste the token into
   **API token**.
5. Untick **Available means: waits in the rescue system, ready for an
   install**, and then **Acquire hosts before they are Available**, which
   appears below it. With the first, a host is `Available` only once you have
   moved its server to Hetzner's rescue system, where it waits for an install,
   and meshi moves it back there after a restart ([servers that wait in the
   rescue system](accounts.md#servers-that-wait-in-the-rescue-system)). With
   the second, each server is looked at and checked before its host is
   `Available`: those you have already when you ask for it, later ones by meshi
   itself. The account's key has to be on the servers for that. This tutorial
   does without both, and restarts none of your servers; turn them on later in
   the account's edit dialog ([acquisition](accounts.md#acquisition)).
6. Leave the other settings (description, sync interval, host labels,
   SSH inspection) as they are, and choose **Add account**. SSH
   inspection is on with a key meshi makes, and inspects nothing until
   you ask: the account's card shows the key's public half for the
   servers' `authorized_keys` ([SSH inspection](accounts.md#ssh-inspection)).
   **Register the key at Hetzner Cloud** is ticked: with a Read & Write
   token meshi adds the key to the project, and you can choose it when
   you create a server ([the key at the
   ISP](accounts.md#the-key-at-the-isp)). With a Read token the card says
   that meshi cannot; everything else in this tutorial works.

The UI stores the token in a Secret `cloud-main-credentials` and
creates the `MeshiAccount` `cloud-main` that refers to it, both in the
namespace `default`. They are ordinary Kubernetes objects; kubectl sees
them:

```console
$ kubectl get macct
NAME         TYPE            HOSTS   READY   SYNCED   LAST SYNC   AGE
cloud-main   hetzner-cloud   2       True    True     5s          8s
```

- **Ready** `True`: meshi read the Secret and built the client for the
  provider.
- **Synced** `True`: the last listing of the project's servers went
  through. **Hosts** is the number of servers it found.

If `Ready` or `Synced` is `False`, `kubectl describe macct cloud-main`
shows the conditions' messages and `status.lastSyncError`; Hetzner
answers a mistyped token with HTTP 401.
[Troubleshooting](troubleshooting.md#accounts) goes through the
causes.

## 4. Watch the hosts appear

meshi lists an account's servers as soon as the account exists. The
hosts page of the UI fills by itself; with kubectl, watch the hosts:

```console
$ kubectl get mhost -w
NAME                SERVER      ACCOUNT      IPV4           PRODUCT   LOCATION   CORES   MEMORY   POWER   PHASE       AGE
cloud-main-100001   web-01      cloud-main   203.0.113.11   cpx31     fsn1                        on      Pending     2s
cloud-main-100002   worker-01   cloud-main   203.0.113.12   ccx33     nbg1                        on      Pending     2s
cloud-main-100001   web-01      cloud-main   203.0.113.11   cpx31     fsn1       4       8Gi      on      Available   4s
cloud-main-100002   worker-01   cloud-main   203.0.113.12   ccx33     nbg1       8       32Gi     on      Available   4s
```

kubectl prints a line each time a host changes, so you may see more
lines than these; if the hosts were described before you started
watching, you see them `Available` at once. Stop watching with Ctrl-C.

What happened:

1. **The sync.** meshi's sync worker listed the project's servers and
   created one `MeshiHost` per server, named after the account and the
   server's ID at Hetzner: `cloud-main-100001` is Cloud server 100001.
   The listing gave the server's name (the SERVER column, the name the
   UI shows first), addresses, server type (the PRODUCT column),
   location and power.
2. **Pending.** A new host is `Pending`: listed, but its details not
   read yet. The sync worker asked for a `refresh` of every new host.
3. **Available.** The refresh read the server's details and its
   hardware (for a Cloud server, its server type's vCPUs, memory and
   disk). Once it went through, the host is `Available`: listed,
   described, and free to be given to a
   [cluster](cluster-api.md#a-first-talos-cluster). (With the account's acquisition on,
   it waits for that first: [from a new account to Available
   hosts](accounts.md#from-a-new-account-to-available-hosts).)

From now on meshi lists the project every 15 minutes. A server you
create appears as `Pending` and becomes `Available`; a server you
delete becomes `Missing`, and meshi keeps its host until you archive or
remove it. The seven phases (`Pending`, `Available`, `Maintenance`,
`Held`, `Claimed`, `Missing`, `Archived`) are explained in
[concepts](concepts.md#phases).

## 5. Add a Hetzner Robot account with YAML

Accounts are custom resources, so you can declare them instead of
clicking: with `kubectl apply`, or from git with a GitOps tool. This
time, add a Hetzner Robot account that way.

### Create a web service user

meshi talks to the Robot web service, so it needs the account's web
service user, not your Robot login:

1. Sign in to Robot and open **Settings → Web service and app
   settings**.
2. Create the web service user, or set a new password for the existing
   one. Its login looks like `#ws+AbCdEfGh`.

The web service can reset servers; treat its password like the Robot
account's own.

### Apply the Secret and the account

Write `robot-main.yaml`, with your web service login and password:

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
  description: Dedicated servers
```

Quote the login: in YAML an unquoted `#` starts a comment, and the
login would be empty. Apply the file, then delete it, since it holds
the password:

```console
$ kubectl apply -f robot-main.yaml
secret/robot-main-credentials created
meshiaccount.infrastructure.cluster.x-k8s.io/robot-main created
$ rm robot-main.yaml
```

To keep the password out of files altogether, create the Secret with
`kubectl create secret` as [ISP accounts](accounts.md#the-credentials-secret)
shows. In GitOps, commit the `MeshiAccount` only and let a secret
manager produce the Secret ([accounts in
GitOps](accounts.md#accounts-in-gitops)).

**Mind Robot's rate limit.** The Robot web service allows 200 requests
an hour per account, shared by everything that uses the account. A
sync costs one request plus one per ready server, and the first sync
also refreshes every new host, about three requests each. For an
account with more than a few dozen servers, add `syncInterval: 1h` to
the spec before you apply it, so that the first refreshes get the
budget; a refresh that hits the limit goes back to `Pending` and runs
again five minutes later, so the hosts get their facts, only later.
[ISP accounts](accounts.md#rate-limit-and-sync-interval) has the
numbers.

Check the account:

```console
$ kubectl get macct
NAME         TYPE            HOSTS   READY   SYNCED   LAST SYNC   AGE
cloud-main   hetzner-cloud   2       True    True     4m          6m
robot-main   hetzner-robot   2       True    True     12s         15s
```

Robot does not report a server's hardware. meshi reads it from Robot's
product catalog by the server's product: the CPU, its cores, the
memory and a disk per drive, as the product is sold. A server bought at
the server auction is not in the catalog and has no hardware facts
until it is inspected over SSH ([ISP accounts](accounts.md#ssh-inspection)).

## 6. Look at the hosts with kubectl

```console
$ kubectl get mhost
NAME                 SERVER      ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER   PHASE       AGE
cloud-main-100001    web-01      cloud-main   203.0.113.11   cpx31       fsn1        4       8Gi      on      Available   6m
cloud-main-100002    worker-01   cloud-main   203.0.113.12   ccx33       nbg1        8       32Gi     on      Available   6m
robot-main-2345678   worker-07   robot-main   192.0.2.17     AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   1m
robot-main-2345679   db-01       robot-main   192.0.2.18     AX102       nbg1-dc3    16      128Gi    on      Available   1m
```

`mhost` is the short name of `meshihosts`, `macct` of `meshiaccounts`;
`kubectl get meshi` lists both kinds together, and the [OS
profiles](profiles.md) of your own.

Every host carries **system labels** that say what the server is, so
label selectors find hosts by account, provider, server ID, kind,
location, product and architecture:

```console
$ kubectl get mhost -l meshi.zhurko.de/provider=hetzner-robot
$ kubectl get mhost -l meshi.zhurko.de/kind=cloud
$ kubectl get mhost -l 'meshi.zhurko.de/location in (fsn1,fsn1-dc14)'
$ kubectl get mhost --show-labels
```

One host in full:

```console
$ kubectl describe mhost robot-main-2345678
$ kubectl get mhost robot-main-2345678 -o yaml
```

The status holds what meshi observed: the provider's facts, the
addresses, the power, the price, the conditions, and the hardware with
its source:

```yaml
status:
  hardware:
    arch: amd64
    collectedAt: "2026-12-12T10:06:05Z"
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
  phase: Available
  power: "on"
```

[Hosts](hosts.md) explains every column and how to find hosts; the
[resource reference](reference.md#meshihost) lists every field.

## 7. Open a host in the UI

The UI's hosts page shows the same inventory with search, filters by
account, provider, location, phase and power, sorting by any column,
and summary cards above the table (hosts by phase, cores, memory and
disk, monthly cost, accounts). Each host is shown by its server's
name, with the host's object name under it. Choose `worker-07` (the
server's name; `robot-main-2345678` is under it) to open its page
(`/hosts/default/robot-main-2345678`), headed `worker-07`. It shows the
server (addresses, product, location, power, price), its hardware, the
provider's details (for a Robot server its contract, features and
reset types), its labels, its operations and its conditions.

The UI is a view of the same objects: what you change there, kubectl
sees, and the other way round. [Web UI](ui.md) is a tour of all of it.

## 8. Put a host in maintenance

Maintenance takes a host out of provisioning: the machines of a cluster do
not claim a host in maintenance. It does not switch the server off,
stop its syncs or refuse operations. Use it while you work on a server.

On the page of `db-01` (`robot-main-2345679`), switch **Maintenance**
on. Or with kubectl:

```console
$ kubectl patch mhost robot-main-2345679 --type merge -p '{"spec":{"maintenance":true}}'
meshihost.infrastructure.cluster.x-k8s.io/robot-main-2345679 patched
$ kubectl get mhost robot-main-2345679
NAME                 SERVER   ACCOUNT      IPV4         PRODUCT   LOCATION   CORES   MEMORY   POWER   PHASE         AGE
robot-main-2345679   db-01    robot-main   192.0.2.18   AX102     nbg1-dc3   16      128Gi    on      Maintenance   3m
```

Note why, for the next person, in the host's description. Type it into
**Description** under the switch and choose **Save description**, or:

```console
$ kubectl patch mhost robot-main-2345679 --type merge \
    -p '{"spec":{"description":"new memory on Friday"}}'
```

Switching maintenance off, or `{"spec":{"maintenance":false}}`, makes
the host `Available` again.

A server that is in use, such as an old database nobody may touch, is
better left alone: choose **Leave this server alone…** in the menu behind
the three dots on its page, and say why. Its host is then `Held` until
somebody releases it, with who, when and why on its page
([held hosts](hosts.md#held-hosts-and-release)).

## 9. Run a refresh and follow it

An operation is anything that reads more of a server than the listing
does, or changes it: `refresh`, `inspect`, `acquire`, the power
actions and a few more ([all of them](hosts.md#what-each-action-does)).
`refresh` reads the server's details and hardware from the provider
again; it only reads. On a Robot account it costs about three of the
hour's 200 requests.

In the UI, choose **Refresh** on the page of `worker-07`
(`robot-main-2345678`). The UI says the refresh was requested, and the
host's page shows the operation as it goes from `Pending` to `Running`
to `Succeeded`.

The same with the API, which the UI uses. A host takes one operation
at a time, and the API answers `409` while a request is not done yet,
so wait until the UI shows `Succeeded`. For the API you need a token, which
the chart makes when you turn tokens on
([a token for scripts](install.md#a-token-for-scripts)):

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system \
    --reuse-values --set api.auth.tokens.enabled=true
$ kubectl -n meshi-system rollout status deploy/meshi
```

The upgrade starts a new pod, so start the port-forward again. Then, in a
second terminal:

```console
$ TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
$ curl -sS -X POST http://localhost:8080/api/v1/hosts/default/robot-main-2345678/actions \
    -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' \
    -d '{"action": "refresh"}' | jq .
{
  "operation": {
    "id": "3b8e5d0c7a194f62",
    "action": "refresh",
    "state": "Pending",
    "message": "",
    "requestedBy": "token:admin",
    "requestedAt": "2026-12-12T10:20:00Z",
    "startedAt": null,
    "finishedAt": null
  }
}
```

The API does not run the refresh itself. It writes an operation request
into the host's `meshi.zhurko.de/operation` annotation and answers
`202`; meshi's host controller picks the request up, runs it, records
the outcome in the host's `status.lastOperation` and removes the
annotation. A moment later:

```console
$ kubectl get mhost robot-main-2345678 \
    -o jsonpath='{.status.lastOperation.action} {.status.lastOperation.state} by {.status.lastOperation.requestedBy}{"\n"}'
refresh Succeeded by token:admin
```

A failed operation ends as `Failed`, with the reason in
`status.lastOperation.message`. You can ask for operations with
`kubectl annotate` too, and follow them in scripts; [hosts](hosts.md#operations)
shows how, and what each action does at Hetzner. Power actions
(`power-on`, `power-off`, `reboot` and the hard ones) work the same
way, but they act on the server whatever runs on it: try them on a
server you can afford to restart, and remember that a Cloud token needs
Read & Write for them.

## 10. Label hosts for later

The machines of a [cluster](cluster-api.md#a-first-talos-cluster) choose hosts with
label selectors. Label your hosts now the way you will want to select them:

```console
$ kubectl label mhost robot-main-2345678 role=worker
$ kubectl label mhost cloud-main-100002 role=worker
$ kubectl label mhost robot-main-2345679 role=db
$ kubectl get mhost -l role=worker
NAME                 SERVER      ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER   PHASE       AGE
cloud-main-100002    worker-01   cloud-main   203.0.113.12   ccx33       nbg1        8       32Gi     on      Available   12m
robot-main-2345678   worker-07   robot-main   192.0.2.17     AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   7m
```

Your labels combine with the system labels:

```console
$ kubectl get mhost -l 'role=worker,meshi.zhurko.de/kind=bare-metal'
```

In the UI, the **Labels** panel of a host's page edits its labels, and
the hosts table sets or removes a label on all the hosts you select.

A label that every host of an account should have belongs in the
account's `spec.hostLabels`; meshi puts it on the account's hosts at
the next sync, which a change to the spec starts at once:

```console
$ kubectl patch macct robot-main --type merge -p '{"spec":{"hostLabels":{"env":"prod"}}}'
```

Keys under `meshi.zhurko.de/` are meshi's own: the API refuses them,
and the sync worker sets the system labels back to what it observes at
every sync.

## 11. Install a system on a server

This is the one step that changes a server: it erases what you decide
and installs a new system. Do it only on a server you may erase, such
as a new one. The example uses `worker-07` (`robot-main-2345678`), a
Robot server with two NVMe disks.

**Give the account a key.** meshi starts Hetzner's rescue system with
the account's SSH key, and the new system's administrator, the user
`ump`, logs in with it. Make a key that you keep:

```console
$ ssh-keygen -t ed25519 -N '' -C meshi:default/robot-main -f robot-main-key
```

On the card of `robot-main`, choose **Edit**, turn **SSH inspection**
on, choose **Paste a private key**, paste the content of
`robot-main-key` and save. **Register the key at Hetzner Robot** is
ticked there: meshi registers the public half at Robot at once, and the
card shows its name, `meshi-default-robot-main-` and 8 digits. From then
on you can choose the key when you order a server ([the key at the
ISP](accounts.md#the-key-at-the-isp)).
[ISP accounts](accounts.md#ssh-inspection) has the other ways to give
an account a key.

**Let meshi look at the disks.** meshi looks at what is on a server's
disks over SSH, as root, in the system that runs on it. Put the public
half into root's `authorized_keys` on `worker-07`, with the access you
have to it:

```console
$ ssh-copy-id -i robot-main-key.pub root@192.0.2.17
```

On the page of `worker-07`, choose **Inspect**, and wait until the
panel **Disks of worker-07** says what is on the disks
([what is on the disks](hosts.md#what-is-on-the-disks)).

**Ask for the install.** On the page of `worker-07`, open the menu
behind the three dots and choose **Install OS…**. Where the item is
off, the reason stands under it, such as a host that is not acquired
yet. The dialog asks three things:

1. **What happens to its disks.** Choose **Erase everything and start
   over**. Two columns say what is gone and what stays. **Next** saves
   the decision. A server whose disks look empty needs none; one that
   somebody decided about already shows that decision. Where the dialog
   says `Nobody has seen what is on its disks`, meshi could not look:
   close it, and look first as above.
2. **The system.** Choose `debian-13`, and keep `worker-07` as the host
   name, or type a full one such as `worker-07.example.com`. **Next**.
3. **The last page**, `Install Debian 13 on worker-07`, says what is
   gone, what stays and what happens now. Read it. Type
   `robot-main-2345678` and choose **Erase 2 disks and install**.

**Follow it.** The host's last operation shows where the install is:
*looked again*, *rescue system*, *checking the disks*, and after the
line `from here on the disks are written`, *installing*, *starting* and
*looking after*. Until the line nothing is written, and **Cancel: the
old system starts again…** stops it. meshi checks the disks once more
in the rescue system: if anything else would be lost, it writes nothing
and the old system starts again. With kubectl, watch the host:

```console
$ kubectl get mhost robot-main-2345678 -w
```

When it is done, the strip says `Debian 13 is installed.`, and the host
is `Held`: no cluster claims it until someone releases it.
The panel **Installs** lists the install. Log in as the administrator:

```console
$ ssh -i robot-main-key ump@192.0.2.17
```

When others may use the server, or later a cluster, choose
**Release…**. Where the install failed, the strip says why and offers
the next step; [troubleshooting](troubleshooting.md#an-install-failed)
goes through the messages. [Installing from the
UI](hosts.md#installing-a-system-from-the-ui) has the whole of it.

## Cleaning up

If you only tried meshi:

1. Delete the accounts. Their hosts go with them (archived hosts stay:
   delete them with `kubectl delete mhost ...`), and so does the
   Secret the UI created for `cloud-main`; delete the Secret you
   applied yourself. After step 11, first wait until the install has
   ended, and choose **Release…** on the page of `worker-07`: kubectl
   deletes an account with a held host without asking, and ends a
   cleanup that still runs
   ([deleting an account](accounts.md#deleting-an-account)).

   ```console
   $ kubectl delete macct cloud-main robot-main
   $ kubectl delete secret robot-main-credentials
   ```

   Nothing changes at Hetzner: the servers keep running, an installed
   one with its new system.
2. Revoke the credentials at Hetzner: delete the Cloud token in the
   project's **Security → API tokens**, and set a new password for the
   Robot web service user. Delete the keys that meshi registered:
   `meshi-default-cloud-main-...` in the project's **Security → SSH
   keys** if the token could write, and after step 11
   `meshi-default-robot-main-...` in Robot's key management.
3. Uninstall meshi with `helm uninstall meshi -n meshi-system`;
   [installation](install.md#uninstall) says what stays behind, and what to
   delete before it to remove everything. A kind cluster goes with `kind
   delete cluster --name meshi`.

## Next steps

- [Cluster API](cluster-api.md): meshi in a management cluster with
  clusterctl, and [a first Talos cluster](cluster-api.md#a-first-talos-cluster) on
  these hosts.
- [ISP accounts](accounts.md): credentials per provider, rate limits
  and sync intervals, pausing, rotating credentials, SSH inspection for
  exact hardware facts, acquisition, accounts in GitOps.
- [Hosts](hosts.md): the inventory in depth, finding hosts,
  maintenance, held hosts, every operation, deciding about the disks,
  installing a system, hosts that are not acquired, missing hosts,
  removing hosts.
- [Installation](install.md): the chart's values, exposing the UI
  through an Ingress or an authenticating proxy, upgrades, clusterctl.
- [Security](security.md): tokens and roles, Kubernetes RBAC, where the
  secrets are and who can read them, the trust model of SSH inspection.

Also: [concepts](concepts.md) for how meshi thinks,
[troubleshooting](troubleshooting.md) when something does not work, and
the [roadmap](roadmap.md) for what comes after the inventory.

For sign-in with your company's accounts, see
[Authentication](authentication.md).
