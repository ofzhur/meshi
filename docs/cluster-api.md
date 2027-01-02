<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Cluster API

meshi is a [Cluster API](https://cluster-api.sigs.k8s.io/)
infrastructure provider. This page sets up a Cluster API management
cluster with meshi in it, says what that management cluster can do with
meshi today, and what the rest of step 2 is to add. To make a cluster, start with
[a first Talos cluster](#a-first-talos-cluster): it goes through everything in order.

> **What works today.** clusterctl installs, upgrades and deletes meshi
> like any other provider, and meshi keeps the inventory of your ISP
> accounts' servers and operates them. In the namespaces that you list,
> the [machines of a cluster take servers of the
> inventory](#7-clusters-on-your-servers): meshi claims a free host for each
> machine, has Talos installed on it, and erases its disks when the machine
> goes. [A first Talos cluster](#a-first-talos-cluster) is the way there, and says what was
> tried: two servers of Hetzner Cloud, and **no dedicated server yet**. Only Talos goes on
> the servers so far. Cluster templates come with the rest of step 2
> ([roadmap](roadmap.md#step-2-provisioning)): until then
> `clusterctl generate cluster --infrastructure meshi` has none to render,
> and you write the files yourself.

| | Today | With the rest of step 2 |
|---|---|---|
| `clusterctl init --infrastructure meshi`, `upgrade`, `delete` | yes | yes |
| Accounts, hosts, the UI, the API, operations | yes | yes |
| Labels, maintenance and holds to prepare hosts for clusters | yes | yes |
| A `Cluster` with Talos on inventory hosts | yes, [tried on Hetzner Cloud](#a-first-talos-cluster) | yes |
| A `Cluster` with another system, or with its control plane in pods | no | yes |
| `clusterctl generate cluster --infrastructure meshi` | no | yes |
| `clusterctl move` of a cluster on inventory hosts | no, [meshi refuses it](#pause-move-and-restore) | open |

## What you need

- **A management cluster**: a Kubernetes cluster for Cluster API's
  controllers and meshi, with `kubectl` configured for it and
  cluster-admin rights. To try meshi, a local
  [kind](https://kind.sigs.k8s.io/) cluster is enough:

  ```console
  $ kind create cluster --name mgmt
  ```

  The clusters you make are managed from here for their whole
  life, so for real clusters keep the management cluster somewhere
  that lasts, and back it up. With Kamaji it is also where those clusters' control
  planes run, as pods with their datastores: the hosts must reach it,
  and it should be highly available and backed up, as Kamaji's
  [backup
  guide](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/guides/backup-and-restore.md#L3-L5)
  does with Velero. Kamaji can also run the control planes in a
  cluster of their own, behind an alpha feature gate of its provider
  ([external
  cluster](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/cluster-api/external-cluster.md#L9-L14)).
  Cluster API's `clusterctl move` cannot move a cluster on meshi's
  hosts to another management cluster: it moves the
  objects that belong to a cluster, and meshi's accounts and hosts do not
  ([clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/clusterctl.md#L490-L512)).
  So [meshi refuses it](#pause-move-and-restore).
- **clusterctl 1.11 or later.** meshi's release series v0.1 implements
  the Cluster API contract `v1beta2`, which Cluster API implements from
  v1.11 on. [Install clusterctl](https://cluster-api.sigs.k8s.io/user/quick-start#install-clusterctl)
  in the version of the Cluster API you want.
- **Outbound HTTPS** from your machine to github.com (clusterctl
  downloads the providers' components), and from the management
  cluster to the ISP APIs (`robot-ws.your-server.de`,
  `api.hetzner.cloud`), ump's storage (`ump.zhurko.de`, for the published
  [OS profiles](profiles.md)) and the image registry (`ghcr.io`).
- **A Hetzner account with servers**: a Hetzner Cloud project, a
  Hetzner Robot account, or both.

## 1. Tell clusterctl where meshi is

meshi is not in clusterctl's built-in list of providers. Add it to
clusterctl's configuration, `~/.cluster-api/clusterctl.yaml` (or any
file you pass with `--config`):

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Check that clusterctl sees it:

```console
$ clusterctl config repositories | grep meshi
meshi            InfrastructureProvider   https://github.com/ofzhur/meshi/releases/latest/   infrastructure-components.yaml
```

clusterctl reads releases through GitHub's API, which limits
unauthenticated requests to 60 an hour. If you run clusterctl often,
or the repository is private to you, export a token that can read it:
`export GITHUB_TOKEN=<token>`.

## 2. Initialise the management cluster

```console
$ clusterctl init --infrastructure meshi
```

On a cluster without Cluster API this installs:

| Namespace | What |
|---|---|
| `cert-manager` | cert-manager, which Cluster API's webhooks need |
| `capi-system` | Cluster API's core controllers |
| `capi-kubeadm-bootstrap-system` | the kubeadm bootstrap provider |
| `capi-kubeadm-control-plane-system` | the kubeadm control plane provider |
| `meshi-system` | meshi: its CRDs, RBAC, the Service `meshi` and the Deployment `meshi` |

On a management cluster that already runs Cluster API, the same command
adds meshi and leaves the rest alone. Pick a version with
`--infrastructure meshi:v0.1.0`; install meshi next to other
infrastructure providers with a list, `--infrastructure meshi,<other>`;
put it into another namespace with `--target-namespace`.

The kubeadm providers come because the first `clusterctl init` on a
cluster adds kubeadm's bootstrap provider when you name no bootstrap
provider, and kubeadm's control plane provider when you name no
control plane provider ([clusterctl
init](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/reference/clusterctl/commands/init.md),
[code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/init.go#L275-L297)).
For clusters on your servers you need Talos's in their place, with
`--bootstrap talos --control-plane talos` ([a first Talos
cluster](#prepare-the-management-cluster)). For the inventory alone they do
not matter.

Check what is installed:

```console
$ kubectl get providers -A
NAMESPACE                           NAME                    AGE   TYPE                     PROVIDER      VERSION
capi-kubeadm-bootstrap-system       bootstrap-kubeadm       2m    BootstrapProvider        kubeadm       v1.15.0
capi-kubeadm-control-plane-system   control-plane-kubeadm   2m    ControlPlaneProvider     kubeadm       v1.15.0
capi-system                         cluster-api             2m    CoreProvider             cluster-api   v1.15.0
meshi-system                        infrastructure-meshi    2m    InfrastructureProvider   meshi         v0.1.0
$ kubectl -n meshi-system rollout status deploy/meshi
deployment "meshi" successfully rolled out
```

## 3. Say how people sign in

The components clusterctl applies say nothing of that: a file everyone can
download must not hold a password or a token of your installation, and does
not know its address. meshi refuses every API request until the ConfigMap
`meshi-auth` exists. Create it once, for people with a password and a code
from an authenticator app, through a port-forward:

```console
$ kubectl apply -f - <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: meshi-auth
  namespace: meshi-system
data:
  auth.yaml: |
    apiVersion: auth.meshi.zhurko.de/v1alpha1
    kind: AuthConfig
    publicURL: http://localhost:8080
    local:
      enabled: true
      bootstrap:
        username: admin
EOF
```

meshi picks it up within a minute or two, without a restart, and makes the
first administrator, `admin`, with a one-time password.

## 4. Open the UI

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and sign in as `admin` with that password.
meshi has you set up an authenticator app and choose a password of your own.
[Installation](install.md#exposing-the-ui) has an Ingress and an
authenticating proxy for more than a port-forward.

## 5. Add your ISP accounts

Add an account in the UI under **Accounts → Add account**, or declare
it: a Secret with the credentials and a `MeshiAccount` that names it.
A Hetzner Cloud project, with an API token made in the project's
**Security → API tokens**:

```console
$ kubectl create secret generic cloud-main-credentials --from-literal=token='<Hetzner Cloud API token>'
$ kubectl apply -f - <<'EOF'
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiAccount
metadata:
  name: cloud-main
spec:
  type: hetzner-cloud
  credentialsRef:
    name: cloud-main-credentials
EOF
```

A Hetzner Robot account works the same way with a web service user's
`login` and `password`; [ISP accounts](accounts.md) has both, and SSH
inspection for exact hardware facts. A minute later the servers are in
the inventory:

```console
$ kubectl get macct,mhost
```

The hosts of an account added in the UI stay `Pending` until meshi checked their
servers and somebody moved each one to the ISP's rescue system, ready for an install
([from a new account to Available
hosts](accounts.md#from-a-new-account-to-available-hosts)).
An account you declare has that off unless its `spec.acquisition` turns
it on.

## 6. Get hosts ready for clusters

The machines of a cluster pick their hosts with label selectors, and never
take a held host or one in maintenance. So do this before you make one:

- **Have the servers checked** before their hosts are `Available`: turn
  the accounts' [acquisition](accounts.md#acquisition) on. Only
  `Available` hosts are for machines.

- **Label hosts** the way you will select them. Every host already has
  meshi's labels (`meshi.zhurko.de/location`, `/product`, `/arch`,
  `/provider`, ...); add your own, and give an account's hosts common
  labels with the account's `hostLabels`:

  ```console
  $ kubectl label mhost robot-main-2345678 role=control-plane
  $ kubectl label mhost -l meshi.zhurko.de/product=AX41-NVMe role=worker
  $ kubectl get mhost -l role=worker
  ```

  A cluster whose control plane runs elsewhere, such as Kamaji's in the
  management cluster, has no control plane hosts: all its hosts are
  workers.

- **Leave the servers alone that must never become machines**: the
  ones that the management cluster with meshi runs on, the
  database server, anything you run by hand. Their hosts are `Held`
  until somebody releases them
  ([held hosts](hosts.md#held-hosts-and-release)). In the UI, or:

  ```console
  $ kubectl patch mhost robot-main-2345678 --type merge \
      -p '{"spec":{"hold":{"reason":"InUse","by":"kubectl:jane","note":"the database server"}}}'
  ```

[Hosts](hosts.md) has selectors, held hosts, maintenance and operations
in depth.

## 7. Clusters on your servers

A cluster on your servers needs three kinds of meshi beside Cluster API's
own: a `MeshiCluster` has the address of its control plane, a
`MeshiMachineTemplate` says which servers its machines take and with which
system, and Cluster API makes a `MeshiMachine` from that for every machine.
meshi does the rest for each of them, one after the other:

1. It **checks** the machine configuration and the OS profile. What is wrong
   stands in the machine's [conditions](#read-the-conditions), and no server is
   asked for anything.
2. It **claims** a free host that the template's selector finds.
3. It has Talos **installed** there, as [a person's
   install](hosts.md#talos) does.
4. It **reports** the server to Cluster API: its provider ID, its address and
   its location.
5. Once the machine is deleted, it orders the host to be [given
   back](hosts.md#giving-a-claimed-host-back): the server is stopped and its
   disks are erased.

> **This erases disks, twice.** An install writes over the disks of a server
> that is free, and the end of a machine erases what the cluster had on them.
> meshi takes no server whose disks nobody freed
> ([which](#which-server-a-machine-gets)), and gives back only what an
> order of Cluster API covers ([when a machine goes](#when-a-machine-goes)).

**Only Talos** goes on these servers so far, so the management cluster needs
Talos's providers as well. This adds them to the ones of
[step 2](#2-initialise-the-management-cluster):

```console
$ clusterctl init --bootstrap talos --control-plane talos
```

Cluster API v1.15 asks for Kubernetes 1.34 or later in the management
cluster ([versions](https://cluster-api.sigs.k8s.io/reference/versions));
meshi alone runs from 1.31 on. meshi looks once a minute whether Cluster
API is there, so it does not matter which of the two you install first.

### List a namespace

meshi looks after clusters only in the namespaces that its own
configuration lists. Without a list it does nothing for clusters.

> **Whoever may create a `MeshiMachine` in a listed namespace may take every
> free server that a selector finds.** That is what
> "listed" means. So list namespaces that hold clusters and nothing else, and
> let in only people who may have the servers
> ([security](security.md#clusters-and-who-may-take-servers)).

A namespace of the inventory, where your accounts are, cannot be listed:
meshi does not start then. Give clusters one of their own:

```console
$ kubectl create namespace clusters
```

With the chart, set `clusters.namespaces`:

```yaml
clusters:
  namespaces: [clusters]
```

With clusterctl, the components take the variable
`MESHI_CLUSTER_NAMESPACES`, namespaces separated by commas. Write it into
`~/.cluster-api/clusterctl.yaml`, since clusterctl reads it again at
every upgrade, and an upgrade without it empties the list:

```yaml
MESHI_CLUSTER_NAMESPACES: "clusters"
```

`clusterctl init` and `clusterctl upgrade apply` put it in. To change the
list of a meshi that runs already:

```console
$ kubectl -n meshi-system set env deploy/meshi MESHI_CLUSTER_NAMESPACES=clusters
```

**Before you delete a listed namespace, delete its `Cluster`**, and wait until that is gone,
as this command does. Then the servers are on their way back:

```console
$ kubectl -n clusters delete cluster first
$ kubectl delete namespace clusters
```

The namespace alone [gives no server back](#when-a-machine-goes): Kubernetes deletes
everything in it, and meshi does not take that for an order. Then the servers run on, and the
namespace [stays `Terminating`](troubleshooting.md#a-namespace-with-clusters-stays-terminating)
until you have decided about each.

**Take a namespace off the list while it has machines**, and nothing happens to
their servers: they stay claimed and run on. meshi no longer looks at anything
in the namespace. The objects there keep the conditions they had, new ones get
none, and a machine that is deleted waits for its finalizer until the namespace
is listed again. An install or a give-back that is under way goes on. As meshi
starts it says so once in its log, for every such namespace and with the number
of its servers. To get one back without listing the namespace again, [order it
on the host](hosts.md#giving-a-claimed-host-back).

### The files

A cluster with one control plane server and one worker. The hosts carry
the labels of [step 6](#6-get-hosts-ready-for-clusters), and `talos-1.15`
is one of [ump's published profiles](profiles.md#talos):

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: first
  namespace: clusters
spec:
  clusterNetwork:
    pods:
      cidrBlocks: [10.244.0.0/16]
    services:
      cidrBlocks: [10.96.0.0/12]
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: first
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: TalosControlPlane
    name: first
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: first
  namespace: clusters
spec:
  controlPlaneEndpoint:         # a name or an address that leads to the control plane
    host: first.k8s.example.com
    port: 6443
---
apiVersion: controlplane.cluster.x-k8s.io/v1beta1
kind: TalosControlPlane
metadata:
  name: first
  namespace: clusters
spec:
  replicas: 1
  version: v1.38.0              # one that this Talos supports
  machineTemplate:
    spec:
      infrastructureRef:
        apiGroup: infrastructure.cluster.x-k8s.io
        kind: MeshiMachineTemplate
        name: first-control-plane
  controlPlaneConfig:
    controlplane:
      generateType: controlplane
      talosVersion: v1.15       # the same as the profile's
      hostname:
        source: MachineName
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachineTemplate
metadata:
  name: first-control-plane
  namespace: clusters
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: control-plane
      osProfile:
        name: talos-1.15
---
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
---
apiVersion: bootstrap.cluster.x-k8s.io/v1beta1
kind: TalosConfigTemplate
metadata:
  name: first-workers
  namespace: clusters
spec:
  template:
    spec:
      generateType: worker
      talosVersion: v1.15
      hostname:
        source: MachineName
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: MachineDeployment
metadata:
  name: first-workers
  namespace: clusters
spec:
  clusterName: first
  replicas: 1
  template:
    spec:
      clusterName: first
      version: v1.38.0
      infrastructureRef:
        apiGroup: infrastructure.cluster.x-k8s.io
        kind: MeshiMachineTemplate
        name: first-workers
      bootstrap:
        configRef:
          apiGroup: bootstrap.cluster.x-k8s.io
          kind: TalosConfigTemplate
          name: first-workers
```

Every field of meshi's kinds is in the
[reference](reference.md#meshicluster). `disksOnReturn` in a template says
what happens to a server's disks when its machine goes: `Erase`, the default, or
`Keep` ([when a machine goes](#when-a-machine-goes)).

[A first Talos cluster](#a-first-talos-cluster) says what to change in them, and how to go on.

meshi takes a template as it is. Cluster API changes no machine that runs, so
another selector, profile or `disksOnReturn` goes into a new
`MeshiMachineTemplate`, and the machines are replaced one after the other.

### Read the conditions

```console
$ kubectl -n clusters get mcluster,mmachine
NAME                                                 CLUSTER   ENDPOINT                READY   AGE
meshicluster.infrastructure.cluster.x-k8s.io/first   first     first.k8s.example.com   True    40m

NAME                                                                     CLUSTER   HOST                 PROVIDER ID                     READY   AGE
meshimachine.infrastructure.cluster.x-k8s.io/first-64qwm                 first     robot-main-2345678   meshi://hetzner-robot/2345678   True    39m
meshimachine.infrastructure.cluster.x-k8s.io/first-workers-rhgnw-llcrv   first     robot-main-2345679                                   False   39m
$ kubectl -n clusters get mmachine \
    -o custom-columns='NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].reason,WHY:.status.conditions[?(@.type=="Ready")].message'
NAME                        READY        WHY
first-64qwm                 Installed
first-workers-rhgnw-llcrv   Installing   install 1 of 3 on the host robot-main-2345679 is at the step run-installer (operation machine-4f1c2d3e-5a6b-4c7d-8e9f-0a1b2c3d4e5f-1)
```

A machine has up to four conditions. `HostClaimed` says whether it has a host,
`Installed` how far the install is, `Ready` has the reason of whichever of the two
is missing, and `Paused` says whether meshi [leaves it
alone](#pause-move-and-restore). They name the host and the operation, and say
nothing else of the server: who reads the machine may not be allowed to see the
inventory. What went wrong on a server stands on the host's page.

While `HostClaimed` is `False` the machine has no server. meshi asks in this
order, and a machine shows the first thing that is missing:

| `HostClaimed` is `False` with | It waits for |
|---|---|
| `WaitingForCluster` | Cluster API: no `Machine` owns it yet, or the `MeshiCluster` has no endpoint |
| `WaitingForBootstrapData` | the bootstrap provider, which has not written the machine configuration yet; or the right to read it, which the message says |
| `WaitingForControlPlane` | the cluster's control plane; only workers wait for it |
| `WrongConfig` | a machine configuration that is right. The message says what is wrong, with the keys and the line numbers of the file, and never with a value of it |
| `WrongProfile` | an OS profile that is right: one that exists, is Talos, and whose version of Talos ump's storage has |
| `WaitingForStorage` | ump's storage, which has the published profiles and cannot be read now |
| `ForeignProviderID` | nothing: somebody else wrote its `spec.providerID`. [Delete its `Machine`](troubleshooting.md#a-machine-has-a-provider-id-that-meshi-did-not-write) |
| `EarlierMachine` | the host of an earlier machine of its name: until that is given back, or until a person says whose server it is ([below](#when-a-machine-goes)) |
| `NoHost` | a host. The message counts why those with the labels do not fit: "5 hosts have these labels: 3 claimed, 2 pending". That is no error: the machine takes the next one that gets free |

With a host, `Installed` is `False` until Talos runs there
([below](#the-install)). Every reason that comes later is in the
[reference](reference.md#meshimachine), and
[troubleshooting](troubleshooting.md#a-machine-of-a-cluster-waits-for-a-host)
says what to do.

### Which server a machine gets

One that the install would take without a question. All of this has to be so:

- The host is in the inventory's namespace (`--default-namespace`), has the
  labels of the `hostSelector`, and is `Available`. Where Cluster API asks for a
  failure domain, its location is the same.
- Its disks are free, and not by its phase alone: they look empty, or somebody
  decided that [others may erase them](concepts.md#what-happens-to-the-disks).
  That may be the account's rule for new servers, as long as the server waits in
  the rescue system.
- Every disk that the install would leave alone looks empty: a volume of the
  provider, a disk on USB, a read-only disk, and those that the decision does not
  erase. What nobody can read counts as data.
- Nothing else is under way on it, its account is not paused, and meshi may
  restart servers there.
- No other host stands for the same server, as with an account that is in the
  inventory twice.

Of several, a machine takes first one that waits in the rescue system, as it is
installed minutes sooner, and then the first by name. Two machines never get the
same server: one of them is faster, and the other one looks again.

**A machine has one server for its whole life.** It never changes to another
one: a machine whose server fails is deleted, and another machine takes another
server.

### The install

meshi asks for the install in the machine's name, `machine:clusters/first-64qwm`.
It goes as [one that a person asks for](hosts.md#installing-a-claimed-host), and
the host's page shows it with every step. Three things are different:

- meshi writes the **provider ID** into the machine configuration, such as
  `meshi://hetzner-robot/2345678`. Cluster API finds the node by it, and meshi
  needs no access to the new cluster ([provider IDs](#provider-ids)).
- The server gets the machine's **name**, unless the machine configuration has
  another one.
- **Talos's own check** of the configuration comes on the server, in ump's rescue
  system before anything is written. So a mistake that only Talos knows, such as a
  document of a kind that it does not have, does not show before.

**Where an install fails, meshi tries again on the same server**, after one
minute and then after five, three times in all. Most failures pass. It never goes
on to another server by itself: a wrong template would write over one server after
the other. After the third time the machine says `GaveUp` and does nothing more.
Delete the `Machine` then: its host is given back and ends `Held`, with what went
wrong in the note, and the new machine takes another host.

What only a person can change is no failed attempt. The machine says `HostRefuses`
with the reason, and goes on once that is over: a host in maintenance, a paused
account, a server that the ISP does not list. One thing is never over by itself:
where the decision about the disks does not hold any more, nobody can make another
one while the host is claimed. Delete the `Machine` then.

An install takes its turn: meshi starts ump's rescue system on one server at a
time, and the others wait for that. Three attempts can take five hours.

> **A `MachineHealthCheck` must wait that long.** It deletes a machine whose node
> does not come up, 10 minutes after the `Machine` was made unless you tell it
> otherwise, and the time without a free host counts. Set
> `checks.nodeStartupTimeoutSeconds: 18000`. And know what it does here: it deletes
> the machine of a server that does not answer, and the disks of a deleted machine
> are erased.

Once Talos answered with a certificate of this cluster, the machine is `Ready`,
and Cluster API is told everything at once: `status.initialization.provisioned`,
the provider ID, the server's main address and its location. Talos's control plane
starts only then, so meshi does not wait for the node. A worker whose Talos cannot
be asked counts as installed too, as with a person's install.

**After that meshi changes nothing on the server.** It says `Ready=False` where the
ISP does not list the server any more (`ServerMissing`), where its host is deleted
in the inventory (`HostDeleted`), or where the host is not claimed for this machine
any more (`NotClaimed`). It deletes no `Machine` for that.

### When a machine goes

Delete a `Machine`, scale a `MachineDeployment` down, or delete the `Cluster`:

```console
$ kubectl -n clusters delete cluster first
```

Cluster API drains the node and waits for the volumes. Then it deletes the
`MeshiMachine` and waits for that. Now meshi orders the host to be [given
back](hosts.md#giving-a-claimed-host-back): the server is restarted into the
ISP's rescue system, its partition tables are overwritten, and **from then on
nothing of the cluster starts there again**. The `MeshiMachine` and the `Machine`
go at that moment. The rest of the erase runs on, for hours with hard disks, and
the host is `Available` again after it. With `disksOnReturn: Keep` the server is
switched off, its disks stay as they are, and the host ends `Held`.

Where the rescue system does not start, meshi has the server switched off, and they go
at that moment too. Its disks are not erased yet then, and a later try may start the
cluster's system [for some
minutes](hosts.md#when-a-give-back-does-not-get-through). Cluster API has deleted the
node by then, or you do that by hand.

**An object that is gone is no permission to erase.** meshi orders it only while
the `Machine` is there, is being deleted, and waits for nothing but its server.
Everything else leaves the server as it is, and a person decides:

| What happened | What meshi does | What you do |
|---|---|---|
| Somebody deleted the `MeshiMachine`, and not its `Machine` | It waits: `MachineNotDeleted` | Drain the node by hand, as Cluster API does not any more. Then delete the `Machine` |
| The `Machine` or the `Cluster` is gone, as somebody removed its finalizer, or after a restore | The `MeshiMachine` waits: `MachineGone` | To give the server back, [order it on the host](hosts.md#giving-a-claimed-host-back); the message has the command. The `MeshiMachine` goes after that |
| The `Machine` is being deleted, and nothing that owns it is there: no `MachineSet`, no control plane, no `Cluster` | The same. Kubernetes deletes such an object by itself, as [after a restore](#pause-move-and-restore) | The same |
| The `MachineSet` of the `Machine` is being deleted too, and nothing that owns that is there | The same: Kubernetes deletes that one as well, and it takes its machines along | The same |
| The `TalosControlPlane` is being deleted, and its `Cluster` is not | The same. Kubernetes does that after a restore, and meshi cannot tell it from a person | If the cluster is to go, delete the `Cluster`, and meshi goes on. Else the same |
| The host is gone from the inventory, or is claimed for somebody else | The `MeshiMachine` waits, and says that its server may still run | Look at the server. Then remove the finalizer `meshi.zhurko.de/machine` of the `MeshiMachine` |
| The `MeshiMachine` itself is gone, as somebody removed its finalizer | The host stays claimed. Its condition `ConsumerFound` and its page say that the machine is gone | Order it on the host |
| The namespace was deleted, and with it everything in it | The `MeshiMachine`s wait: `NamespaceDeleted`. Their servers run on and stay claimed, and the namespace stays `Terminating`. Where meshi's rights are Roles (`watchNamespaces` in the chart, unless `rbac.scope` is `cluster`), they go with the namespace: then meshi orders and says nothing more there | [Decide for each server](troubleshooting.md#a-namespace-with-clusters-stays-terminating). The message has the command that gives it back |
| The `Cluster` was deleted, or a `Machine`, its `MachineSet` or its `MachineDeployment`, and the namespace after that | That was an order: meshi gives back the servers of what was deleted first, and no others. The same second does not count as before, and neither does a `TalosControlPlane` without its `Cluster`. Where meshi's rights are Roles, it gives back only what it came to before they went | For the others the row above. To be sure, [wait until the `Cluster` is gone](#list-a-namespace) |
| The `MeshiCluster` was deleted | That is no order: for each machine the rows above hold | |
| A CRD of Cluster API was deleted, as with `kubectl delete -f` on its components: that of the `Cluster`s, the `Machine`s, the `MachineSet`s, the `MachineDeployment`s or the `TalosControlPlane`s. Kubernetes deletes every object of the kind with it, in all namespaces | The `MeshiMachine`s wait: `CRDDeleted`. Their servers run on and stay claimed, and the CRD stays until its objects are gone. That holds also where somebody had deleted the `Cluster` before: meshi sees that the CRD goes, and not since when | [Decide for each server](troubleshooting.md#the-crds-of-cluster-api-were-deleted). The message has the command that gives it back |

A host that is not given back for hours has the reason in `status.giveBack`
([when a give-back does not get
through](hosts.md#when-a-give-back-does-not-get-through)). Where it waits before
the cluster's system was stopped, the `Machine` waits too.

**Replacing machines needs a spare server.** With the default `maxSurge: 1` Cluster
API makes the new machine first. Without a spare one:

- a `MachineDeployment` needs `maxSurge: 0` and, with it, `maxUnavailable: 1`. Every
  server is erased before the next machine can have it.
- a `TalosControlPlane` goes on with `maxSurge: 0` only where it has three machines or
  more. With one it stands still, as it does not take its only machine away. That one
  needs a spare server.

**A new machine with the name of an earlier one** takes no host while one is still
claimed for that name. Cluster API makes up a new name for each machine, but a person, or
another program, may not. It says `EarlierMachine`, and what comes then depends on the
server of the earlier machine:

- It is being given back: the new machine waits for the end of that, and then takes a free
  host. It does not take one before, also where there is one.
- It is being installed: the new machine waits for the end of that too. If the install
  fails, it goes on with this server.
- It was installed, and nobody ordered it back: a cluster may run there, and a person
  decides. The message has both commands: the one that gives the
  server back, and the one for an object that [is that machine](#pause-move-and-restore).

**The same server again in the same cluster** has the same provider ID. Cluster API
deletes the old node as its machine goes. Where it could not, since the cluster did
not answer, there are two nodes with one provider ID, and the new machine never gets
its node: [delete the old
one](troubleshooting.md#two-nodes-have-one-provider-id).

### Pause, move and restore

**Pause.** `cluster.x-k8s.io/paused` on an object, or `paused: true` on its
`Cluster`, stops all of this: meshi then writes nothing but the condition `Paused`.
It claims no host and orders none back. An install or a give-back that runs on a
server already goes on, as half of one is worse than either end.

**Move.** `clusterctl move` would take the cluster's objects to another management
cluster, and leave the hosts, the accounts and their Secrets here. meshi refuses it:
every `MeshiMachine` has the annotation `clusterctl.cluster.x-k8s.io/block-move`.
clusterctl gives up after more than six minutes, **and leaves the `Cluster` paused**,
also where you stop it before. [Unpause
it](troubleshooting.md#a-cluster-stays-paused-after-clusterctl-move).

**Restore.** After a restore of the management cluster from a backup the objects
have other UIDs, and some have no status. meshi finds the machines of its hosts
again, and installs none a second time:

- A host names a machine of this namespace and name, and has the server of the
  machine's `spec.providerID`: it is that machine's again, and the machine is reported
  as it was. Before the first sync of the account nobody knows which server a host is, so
  the machine waits for that: `EarlierMachine`.
- A host names a machine of this name, Talos was installed there, and the machine has no
  provider ID, as in a backup from before the install. meshi cannot know whether it is the
  machine that ran there or a new one with its name. It does nothing, and a person decides:
  `EarlierMachine`, with the command for either.
- No host names a machine that meshi had reported, as with a host that was deleted
  and found again by the next sync. meshi claims the host of its server again, where
  nobody else has it, and where nobody installed anything on it or gave it back since. A
  hold, or a decision about its disks, has to go first: `HostDeleted` says so. A machine that
  said `NotClaimed` before, or whose host was being given back, gets it no more.
- A host is being given back, and the backup is from before that: the machine comes back with
  the provider ID of a server that is being erased. meshi does not report it, and it says
  `GivingBack`. Delete its `Machine`.
- No host names it, and only its `spec.providerID` is left. That proves nothing, as
  anybody can write it: `ForeignProviderID`. If you know that it is right, [write
  the claim on the host](troubleshooting.md#after-a-restore) yourself.

**Pause the clusters before meshi starts**, and go through [what to look
at](troubleshooting.md#after-a-restore) before you let them go on. A server may have
been given to somebody else since the backup. And Kubernetes deletes every object whose
`metadata.ownerReferences` name owners by UIDs that are not there any more: a `Machine`, and
also the `MachineDeployment`, the `MachineSet` and the `TalosControlPlane` above it, which
have all their machines deleted once the cluster goes on. meshi gives no
server back for that, but nobody can take the deletion itself back. Never let two meshis
work on the same servers: they do not see each other.

## A first Talos cluster

From a management cluster with nothing in it to a Talos cluster whose nodes are
`Ready`, and back to free servers. Each step has its commands, what one sees, and where
to look if it goes another way. Why things are as they are stands in [clusters on your
servers](#7-clusters-on-your-servers).

> **What was tried, and what was not.** In January 2027 somebody went this way with the files of
> this page and two small servers of Hetzner Cloud, four times over. Each time both nodes were `Ready`
> within five minutes of `kubectl apply`, and the pods of a workload reached each other across the servers.
> Tried as well: a worker replaced without a spare server, the cluster deleted, a server that kept its disks,
> a namespace and a CRD deleted while the cluster ran, and an erase that was cut off twice, by a hard
> reset and with meshi killed at the same moment. Two of meshi's checks go this way too: one with
> both ways of installing meshi, on servers that it only plays (`hack/cluster-test.sh`), and one with
> real Talos on [virtual machines](development.md#clusters-in-qemu).
> **Nobody has gone it with a dedicated server yet**, as those of Hetzner Robot, nor with more than one
> control plane server. So begin with servers that hold nothing you need.

> **Every machine that goes has its server erased**: all its disks, with everything that the
> pods kept there. That is so when you take a worker away, replace a server, install a new
> version or delete the cluster. So keep what has to stay somewhere else as well. Talos has one
> disk, without a mirror: when that one breaks, the server's part of the cluster is gone too. With
> `disksOnReturn: Keep` in a [template](#the-files) meshi erases nothing: it switches the server
> off, and holds it until you [release it](hosts.md#held-hosts-and-release).

### What the first cluster needs

- **Two servers whose disks may be erased**: one for the control plane, one for a worker.
  With a third one you can [add a worker](#more-workers-and-fewer) and [replace a
  server](#replace-a-server). meshi orders no server and cancels none: a spare one, and one that
  a cluster gave back, cost at the ISP what they did before.
- **A management cluster** with Kubernetes 1.34 or later ([what you need](#what-you-need)). A local
  [kind](https://kind.sigs.k8s.io/) cluster will do, if it lasts as long as the cluster
  that you make: that one is changed and deleted from there.
- **On your machine** `kubectl`, [clusterctl
  1.15](https://cluster-api.sigs.k8s.io/user/quick-start#install-clusterctl), and `talosctl` 1.15
  ([its releases](https://github.com/siderolabs/talos/releases)) to ask Talos itself.
- **A meshi newer than v0.1.0-rc.7**: that release, and the ones before it, take no servers
  for clusters.
- **An address for the control plane**: [the address of the one
  server](#the-address-of-the-control-plane), or a name.
- **These connections.** Open them where a firewall is in the way, such as Hetzner's. No
  server connects to the management cluster.

  | From | To | Port | For |
  |---|---|---|---|
  | the management cluster | every server | 22 | the rescue systems: to install and to erase |
  | the management cluster | every server | 50000 | Talos's API: meshi looks whether the cluster's Talos runs there, and Talos's provider starts the control plane |
  | you | the control plane servers | 50000 | the same, for [`talosctl`](#get-into-the-cluster) |
  | the management cluster, you | the control plane's address | 6443 | the API of the new cluster |
  | the servers | the control plane's address | 6443 | the same |
  | the control plane servers | every server | 50000 | Talos's API: they pass on what you ask of another server |
  | the workers | the control plane servers | 50001 | their certificates |
  | the servers | each other | 10250, 4789/UDP | the kubelet, and the pods' network ([Flannel](#the-network-plug-in)) |
  | the control plane servers | each other | 2379, 2380 | etcd, with more than one of them |
  | the servers | the internet | 443 | ump's storage, the images of Talos and Kubernetes, `discovery.talos.dev` |
  | the servers | the internet | 53 and 53/UDP | names |
  | the servers | the internet | 4460, 123/UDP | the time, from `time.cloudflare.com`. Talos starts neither the kubelet nor etcd before it has that |
  | the management cluster | the internet | 443 | the ISP's API, ump's storage |

  **The firewall of Hetzner Robot is stateless**: what a server asked for comes back only where a
  rule lets the answer in. For TCP that is a rule for packets with the flag `ack`, and for UDP one
  for the source ports 53 and 123 ([ump on Hetzner
  Robot](https://github.com/ofzhur/ump/blob/main/docs/isps.md#hetzner-robot-hetzner-robot)).

  **Without a firewall 6443 and 50000 are open to everybody**, on the servers' public addresses.
  Both let in only who has a certificate of the cluster. Talos has a [firewall of its
  own](https://github.com/ofzhur/ump/blob/main/docs/talos.md#the-open-ports); its documents go
  into `strategicPatches` of the [files](#the-files), and have to let the management cluster in as
  well.

### Prepare the management cluster

Two things go into `~/.cluster-api/clusterctl.yaml`: [where meshi
is](#1-tell-clusterctl-where-meshi-is), and the [namespace whose clusters may take
servers](#list-a-namespace):

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
MESHI_CLUSTER_NAMESPACES: "clusters"
```

Make the namespace, and install Cluster API, Talos's providers and meshi:

```console
$ kubectl create namespace clusters
$ clusterctl init --bootstrap talos --control-plane talos --infrastructure meshi
```

**With Helm** in place of clusterctl, leave meshi out there and name the namespace to the
chart. Either may come first:

```console
$ clusterctl init --bootstrap talos --control-plane talos
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi --version <version> \
    --namespace meshi-system --create-namespace --set 'clusters.namespaces={clusters}'
```

`<version>` is one of the [releases](https://github.com/ofzhur/meshi/releases), without its `v`.
Helm takes a pre-release only by its version.

clusterctl takes the newest Cluster API and the newest providers of Talos. The check went through
with Cluster API v1.15.1, and with Talos's bootstrap provider v0.7.0 and control plane provider
v0.6.0. To have the same, put this in the place of `--bootstrap talos --control-plane talos`:

```text
--core cluster-api:v1.15.1 --bootstrap talos:v0.7.0 --control-plane talos:v0.6.0
```

Either way, look whether this meshi knows clusters:

```console
$ kubectl get crd meshimachines.infrastructure.cluster.x-k8s.io
NAME                                            CREATED AT
meshimachines.infrastructure.cluster.x-k8s.io   2027-01-01T12:00:00Z
```

**If it says `NotFound`, stop here**: this meshi is [too old](#what-the-first-cluster-needs), and
with it the next steps would free the disks of your servers for nothing.

Then [say how people sign in](#3-say-how-people-sign-in) (the chart does that itself), [open
the UI](#4-open-the-ui) and [add your ISP account](#5-add-your-isp-accounts) there. A
minute later the servers are in the inventory.

| If | Look at |
|---|---|
| meshi does not start, or Helm refuses the install: the namespace `is a namespace of the inventory` | [List a namespace](#list-a-namespace): your accounts are in there |
| no servers come | [Accounts](troubleshooting.md#accounts) |

### Make the servers ready

These are your servers:

```console
$ kubectl get mhost
```

They have other names than the ones on this page. Put yours into the commands from here on.

**Does the management cluster itself run on servers of this account?** Then they are in this list
too, and **Make ready for an install…** would shut them down like any other. So [hold
them](#6-get-hosts-ready-for-clusters) before you go on. Nobody can move, install or claim a held
host.

Say with labels what each server is for. **Give `role=control-plane` to one server
only**: the one whose address you take in the next step.

```console
$ kubectl label mhost robot-main-2345678 role=control-plane
$ kubectl label mhost robot-main-2345679 robot-main-2345680 role=worker
```

Then make them ready in the UI. On the hosts page select the servers, and choose **Make
ready for an install…**. meshi shuts their systems down and starts the ISP's rescue
system, in which they wait. Once it has looked at their disks, each host's page asks
**What happens to its disks**: have everything erased, and tick **Others may use this server
without asking again**. Without that no machine takes it ([from a new account to
`Available` hosts](accounts.md#from-a-new-account-to-available-hosts)).

They are ready when they are `Available`:

```console
$ kubectl wait mhost -l 'role in (control-plane, worker)' --for=jsonpath='{.status.phase}'=Available --timeout=30m
$ kubectl get mhost -L role
NAME                 SERVER    ACCOUNT      IPV4           PRODUCT     LOCATION    CORES   MEMORY   POWER   PHASE       AGE   ROLE
robot-main-2345678   rack-01   robot-main   203.0.113.11   AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   20m   control-plane
robot-main-2345679   rack-02   robot-main   203.0.113.12   AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   20m   worker
robot-main-2345680   rack-03   robot-main   203.0.113.13   AX41-NVMe   fsn1-dc14   6       64Gi     on      Available   20m   worker
```

| If | Look at |
|---|---|
| a host stays `Pending` | [Hosts stay Pending](troubleshooting.md#hosts-stay-pending) |
| a host is `Held` | [Releasing a host](hosts.md#held-hosts-and-release) |

### The address of the control plane

`controlPlaneEndpoint` is where you, the nodes and Cluster API find the API of the new
cluster. Everything in the cluster is made for this address, so nobody can change it later.

- **One control plane server**: take its own address. This prints it:

  ```console
  $ kubectl get mhost -l role=control-plane -o jsonpath='{.items[*].status.addresses.ipv4}{"\n"}'
  203.0.113.11
  ```

  The cluster stays with this server for its whole life then. It cannot move to another
  one, and a [new version](#a-new-version) cannot replace it.
- **A cluster that is to last**: three control plane servers, and a name or an address that
  always leads to one that runs ([ways to have one](#the-control-plane-endpoint)). Nobody
  has tried that with meshi.

### Make the cluster

Save [the files](#the-files) as `first.yaml`. Change in them:

- `first.k8s.example.com`, to the address from the last step,
- `v1.38.0`, in two places, if you want another version of Kubernetes. It has to be one
  that Talos 1.15 supports ([support
  matrix](https://docs.siderolabs.com/talos/v1.15/getting-started/support-matrix)).

```console
$ sed -i.bak 's/first\.k8s\.example\.com/203.0.113.11/' first.yaml
$ kubectl apply -f first.yaml
```

| If it says | Look at |
|---|---|
| `no matches for kind "MeshiCluster"` | This meshi is [too old](#what-the-first-cluster-needs) |
| `failed calling webhook` | Cluster API or a provider of Talos still starts. Run the second command again in a minute |

### Watch it

Ask as often as you like. At the end it says this:

```console
$ kubectl -n clusters get machines,mmachine
NAME                                                 CLUSTER   NODE NAME                   FAILURE DOMAIN   READY   AVAILABLE   UP-TO-DATE   PHASE     AGE   VERSION
machine.cluster.x-k8s.io/first-64qwm                 first     first-64qwm                 fsn1-dc14        True    True        True         Running   21m   v1.38.0
machine.cluster.x-k8s.io/first-workers-rhgnw-llcrv   first     first-workers-rhgnw-llcrv   fsn1-dc14        True    True        True         Running   21m   v1.38.0

NAME                                                                     CLUSTER   HOST                 PROVIDER ID                     READY   AGE
meshimachine.infrastructure.cluster.x-k8s.io/first-64qwm                 first     robot-main-2345678   meshi://hetzner-robot/2345678   True    21m
meshimachine.infrastructure.cluster.x-k8s.io/first-workers-rhgnw-llcrv   first     robot-main-2345679   meshi://hetzner-robot/2345679   True    21m
```

This is what comes before, one after the other:

1. Cluster API makes a `Machine` and a `MeshiMachine` for the control plane, and for the
   worker. The worker's waits: `WaitingForControlPlane`.
2. The control plane's `MeshiMachine` has a host: `HOST` has its name. meshi installs Talos
   there, and the host's page shows each step.
3. Talos runs with the cluster's certificate. The `MeshiMachine` is `READY`, and has its
   provider ID.
4. Talos's provider starts the control plane, and the API answers. Then the worker takes its
   host, and goes the same way.

These two wait for it. The first one ends when the API of the new cluster has answered,
the second one when both machines have a node that is `Ready`:

```console
$ kubectl -n clusters wait cluster first --for=condition=ControlPlaneInitialized --timeout=60m
$ kubectl -n clusters wait machines --all --for=condition=Ready --timeout=60m
```

`clusterctl` shows the same as a tree, with what each part waits for:

```console
$ clusterctl -n clusters describe cluster first
```

| If | Look at |
|---|---|
| a `MeshiMachine` has no conditions | [Its namespace is not listed, or Cluster API is not there](troubleshooting.md#a-meshicluster-or-meshimachine-has-no-conditions) |
| it has no host | [A machine of a cluster waits](troubleshooting.md#a-machine-of-a-cluster-waits), and [for a host](troubleshooting.md#a-machine-of-a-cluster-waits-for-a-host) |
| it has one and is not `READY` | [A machine of a cluster is not installed](troubleshooting.md#a-machine-of-a-cluster-is-not-installed) |
| it is `READY`, and no node comes | The address of the control plane, and the [connections](#what-the-first-cluster-needs), those to the internet too. Ask [Talos itself](#get-into-the-cluster) |

### Get into the cluster

```console
$ clusterctl -n clusters get kubeconfig first > first.kubeconfig
$ kubectl --kubeconfig first.kubeconfig get nodes
NAME                        STATUS   ROLES           AGE   VERSION
first-64qwm                 Ready    control-plane   12m   v1.38.0
first-workers-rhgnw-llcrv   Ready    <none>          2m    v1.38.0
```

The file is the key to the whole cluster. Keep it as you keep a password.

**The management cluster has that key too.** The namespace `clusters` has the Secrets
`first-kubeconfig` and `first-talosconfig`, and with `first-ca` and `first-talos` the authorities
that every key of the cluster comes from. So whoever may read Secrets there is an administrator of
the new cluster, and so is whoever has a backup of the management cluster
([security](security.md#clusters-and-who-may-take-servers)).

Talos has no SSH. `talosctl` asks it, with a key of its own, and says more than Kubernetes
where a node does not come up:

```console
$ kubectl -n clusters get secret first-talosconfig -o jsonpath='{.data.talosconfig}' | base64 -d > first.talosconfig
$ talosctl --talosconfig first.talosconfig -n 203.0.113.11 dmesg
```

| If | Look at |
|---|---|
| clusterctl finds no Secret `first-kubeconfig` | The control plane has not begun yet: [Watch it](#watch-it) |
| `kubectl` or `talosctl` gets no answer | The [connections](#what-the-first-cluster-needs) from you, to 6443 and 50000 |
| a node is there and not `Ready` | [The network plug-in](#the-network-plug-in) |

### The network plug-in

Talos brings Flannel, and the files leave it at that: there is nothing to do, and the nodes
get `Ready` by themselves. Flannel enforces no network policies unless you [turn that
on](https://docs.siderolabs.com/kubernetes-guides/cni/flannel).

For another one, such as Cilium, take Flannel out **before** you apply the files, in the
`TalosControlPlane`:

```yaml
spec:
  controlPlaneConfig:
    controlplane:
      strategicPatches:
        - |
          apiVersion: v1alpha1
          kind: KubeFlannelCNIConfig
          $patch: delete
```

Then the nodes stay `NotReady` until you install the other one into the new cluster, with
`first.kubeconfig` ([Cilium on
Talos](https://docs.siderolabs.com/kubernetes-guides/cni/deploying-cilium)).

| If | Look at |
|---|---|
| the nodes stay `NotReady` | The pods of the plug-in, with `kubectl --kubeconfig first.kubeconfig get pods -A`. Their images come from the internet |
| pods on one server do not reach those on another | The plug-in's port [between the servers](#what-the-first-cluster-needs). Flannel's is 4789/UDP; another plug-in has others |

### More workers, and fewer

```console
$ kubectl -n clusters scale machinedeployment first-workers --replicas=2
```

Cluster API makes another `Machine`, and that takes another free server with
`role=worker`. Where there is none it waits, without an error, and takes the next one that
is ready: `NoHost`.

With fewer replicas a `Machine` goes, and its server is [given back](#delete-the-cluster): **all
its disks are erased**, with what the pods kept there. Cluster API chooses which. To choose
yourself, mark the machine first:

```console
$ kubectl -n clusters annotate machine first-workers-rhgnw-llcrv cluster.x-k8s.io/delete-machine=yes
$ kubectl -n clusters scale machinedeployment first-workers --replicas=1
```

| If | Look at |
|---|---|
| a server is free, and the new machine says `NoHost` | [A machine of a cluster waits for a host](troubleshooting.md#a-machine-of-a-cluster-waits-for-a-host) |
| no new machine comes | `kubectl -n clusters describe machinesets`. `Scale up on hold` means that the control plane is being changed: [A new version](#a-new-version) |
| the machine that is to go stays | [A machine of a cluster does not go](troubleshooting.md#a-machine-of-a-cluster-does-not-go) |

### Replace a server

Delete the `Machine`, and never the `MeshiMachine` or the host:

```console
$ kubectl -n clusters delete machine first-workers-rhgnw-llcrv --wait=false
```

Cluster API drains the node, and makes a new `Machine` at once. With another free server
with `role=worker` that is installed right away. Without one the new machine waits, and
takes the same server after that. **The disks of the old server are erased** either way.

Delete the old machine also where its server broke. meshi cannot erase a server that does not
answer: it tries again, and the host stays `Claimed` until you [give
up](hosts.md#when-a-give-back-does-not-get-through).

> **Not the only control plane server.** The cluster's data is on it and nowhere else.
> Delete its `Machine`, and the cluster is gone.

| If | Look at |
|---|---|
| the old machine stays | [A machine of a cluster does not go](troubleshooting.md#a-machine-of-a-cluster-does-not-go) |
| the new machine waits, and no server gets free | [A claimed host is not given back](troubleshooting.md#a-claimed-host-is-not-given-back) |
| the new machine is `Ready`, and gets no node | [Two nodes have one provider ID](troubleshooting.md#two-nodes-have-one-provider-id) |

### A new version

Cluster API changes no machine that runs: a new version means new machines, one after the other.
Each new one needs a free server before the old one goes ([why](#when-a-machine-goes)), and **the
server of the old one is erased**, as when you [replace it](#replace-a-server).

> **With one control plane server, as here, leave the `TalosControlPlane` as it is.** Its new
> machine would be another server, with another address than the one that the cluster was made
> for. For a new minor version of Kubernetes or of Talos make a new cluster, and move to it what
> runs in the old one.

**The workers** can have a newer patch release of Kubernetes than the control plane, and no newer
minor version:

```console
$ kubectl -n clusters patch machinedeployment first-workers --type merge \
    -p '{"spec":{"template":{"spec":{"version":"v1.38.1"}}}}'
```

**Talos**: a new minor version is another profile, such as `talos-1.16`, and a template
cannot be changed. So make new ones, with new names: a `MeshiMachineTemplate` with the
profile, and a `TalosConfigTemplate` with the `talosVersion`. Then name both in the
`MachineDeployment`. Nobody has tried that yet.

**With three control plane servers** and a fourth one that is free, all with `role=control-plane`,
the control plane goes first, and the workers after it. Nobody has tried that yet either:

```console
$ kubectl -n clusters patch taloscontrolplane first --type merge -p '{"spec":{"version":"v1.38.1"}}'
```

A new minor version of Talos is a new `MeshiMachineTemplate` there, and the `talosVersion` in the
`TalosControlPlane` itself.

**If you changed a control plane that has one server**, take it back at once. The control plane
has a second machine now, which waits for a server: `NoHost`. As soon as it gets one, the first
server goes, and with it the address that everything in the cluster uses. Set the version back
first, or Talos's provider makes another machine. Then delete the one that has no `HOST`:

```console
$ kubectl -n clusters patch taloscontrolplane first --type merge -p '{"spec":{"version":"v1.38.0"}}'
$ kubectl -n clusters get mmachine
$ kubectl -n clusters delete machine first-vj8jd
```

| If | Look at |
|---|---|
| the new machine says `NoHost` | It needs a free server with the same label. Without a spare one, [let the old machine go first](#when-a-machine-goes) |
| the workers stay as they are | `kubectl -n clusters describe machinesets`. `Scale up on hold` means that the control plane is being changed: see above |

### Delete the cluster

```console
$ kubectl -n clusters delete cluster first
```

The command waits until everything is gone, and **all servers of the cluster are erased**. Delete
the `Cluster` and nothing else: that says that the servers may go. Where somebody deletes the
whole namespace, the `MeshiCluster` or a `MeshiMachine`, [meshi erases
none](#when-a-machine-goes), and somebody has to [decide about each
server](troubleshooting.md#a-namespace-with-clusters-stays-terminating).

What comes back when:

1. First the workers, then the control plane. Each server is restarted into the ISP's rescue
   system, and its partition tables are overwritten. Nothing of the cluster starts there any
   more, and the `Machine` goes. That takes minutes for each.
2. The rest of the disks is erased. The host stays `Claimed` meanwhile, and its page says how
   far it is: seconds with most SSDs, hours with hard disks ([how long it
   takes](hosts.md#how-long-it-takes)).
3. The host is `Available`, waits in the rescue system, and can go into the next cluster. It
   keeps your labels.

```console
$ kubectl wait mhost -l 'role in (control-plane, worker)' --for=jsonpath='{.status.phase}'=Available --timeout=24h
```

| If | Look at |
|---|---|
| a `Machine` does not go | [A machine of a cluster does not go](troubleshooting.md#a-machine-of-a-cluster-does-not-go) |
| a host stays `Claimed` | [A claimed host is not given back](troubleshooting.md#a-claimed-host-is-not-given-back) |
| nothing goes, and the `Cluster` is paused | [After clusterctl move](troubleshooting.md#a-cluster-stays-paused-after-clusterctl-move) |
| somebody deleted the namespace first, and it stays `Terminating` | [A namespace with clusters stays Terminating](troubleshooting.md#a-namespace-with-clusters-stays-terminating) |

Nothing of the cluster is left on the servers then, and nothing in the management cluster:

```console
$ kubectl -n clusters get cluster-api,secrets
No resources found
```

Delete `first.kubeconfig` and `first.talosconfig` yourself. If you need the namespace no more,
take it [off the list](#list-a-namespace) now, and then delete it. **Not before the `Cluster` is
gone**: its servers would stay claimed, and run on.

```console
$ kubectl delete namespace clusters
```

## Sign-in with clusterctl

meshi reads `auth.yaml` from the ConfigMap `meshi-auth` in
`meshi-system`, which you made in [step 3](#3-say-how-people-sign-in). The
components mount it as optional, and carry the Role
`meshi-auth`, which gives meshi its rights there for users, role
bindings, sessions and sign-in Secrets. clusterctl takes no variables
for it, and `clusterctl upgrade apply` leaves it as you made it. After a
change the kubelet fills the mounted file within a minute or two, without a
restart, and meshi reads it within 10 seconds of that.

- **A token for scripts.** meshi also takes shared tokens, once their Secret
  is there. `admin` may do everything but manage users, `viewer` may only
  look; a token has no name and no second factor
  ([security](security.md#api-tokens)):

  ```console
  $ kubectl -n meshi-system create secret generic meshi-api-tokens \
      --from-literal=admin="$(openssl rand -hex 32)" \
      --from-literal=viewer="$(openssl rand -hex 32)"
  ```

  The Secret alone, without the ConfigMap, gives an installation with shared
  tokens and no people. One that has it from before goes on with it; for
  people beside the tokens, make the ConfigMap.
- Behind an Ingress, `publicURL` is its `https://` address, and the
  file also holds what the chart would pass as flags: `allowedHosts`
  (further host names meshi answers; the Service's names, the loopback
  names and publicURL's host it answers anyway) and `trustedProxies`
  (the Ingress controller's pod range).
- An identity provider's client secret goes into a Secret in
  `meshi-system`, as with the chart.
- [auth.yaml without the chart's
  values](authentication.md#authyaml-without-the-charts-values) has
  the whole file, [Authentication](authentication.md) the providers
  and the roles.
- Auth mode `none`, `--proxy-user-header` and the CA bundle of a
  provider with a private CA need flags or volumes the components do
  not set: install with Helm for those.

## Upgrading and removing meshi

clusterctl manages meshi like its other providers:

```console
$ clusterctl upgrade plan
$ clusterctl upgrade apply --infrastructure meshi-system/meshi:v0.2.0
```

`upgrade plan` leaves out pre-releases, such as v0.1.0-rc.7, and says `You are
already up to date!`. `upgrade apply` takes one that you name:
`--infrastructure meshi-system/meshi:v0.1.0-rc.7`.

`clusterctl delete --infrastructure meshi` removes meshi's controllers
and RBAC, and keeps its namespace and CRDs, so your accounts, hosts and
OS profiles stay and come back with the next `clusterctl init --infrastructure
meshi`. `--include-crd` deletes the CRDs and with them every account
and host, and the sign-in CRDs with every user, role binding and
session; `--include-namespace` deletes `meshi-system` and with it the
tokens, the ConfigMap `meshi-auth` and the sign-in Secrets. Before either of
them delete the users while meshi still runs, or the deletion waits for them
([uninstall](install.md#uninstall)):

```console
$ kubectl -n meshi-system delete muser,mrb --all
```

Your servers are not touched either way: meshi never deletes or
powers off a server because its object is gone. Deleting the CRDs of Cluster API
[gives no server back either](#when-a-machine-goes): every cluster is lost with them, and its
servers run on. So delete your clusters first, while
meshi and Cluster API run, if their servers are to be erased. Without meshi the
`MeshiMachine`s wait for it, and nobody gives their servers back.

## Helm instead of clusterctl

A provider is installed one way, not both. If you want the chart's
options (an Ingress, namespaces, resources, accounts from values),
install Cluster API without meshi and meshi with Helm:

```console
$ clusterctl init
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

clusterctl then does not know meshi: `clusterctl upgrade` and
`clusterctl delete` leave it alone, and you upgrade it with Helm. The
chart sets sign-in up itself. [Installation](install.md#sign-in) has the
rest.

## A build that is not released

To try a build of your own with clusterctl, put its components into a
local repository, a directory laid out the way clusterctl expects
(`<provider>/<version>/`). From a checkout, with the image pushed to
your registry:

```console
$ make release-manifests VERSION=v0.1.99 IMAGE_REPOSITORY=registry.example.com/meshi
$ mkdir -p ~/meshi-repo/infrastructure-meshi/v0.1.99
$ cp out/infrastructure-components.yaml out/metadata.yaml ~/meshi-repo/infrastructure-meshi/v0.1.99/
```

and point the provider's `url` at it:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: /home/you/meshi-repo/infrastructure-meshi/v0.1.99/infrastructure-components.yaml
```

`VERSION` becomes the components' version and the image tag.
`IMAGE_TAG` sets another tag, such as a commit's, while the version
stays a release series' (`IMAGE_TAG=dev-1a2b3c4`).
`clusterctl generate provider --infrastructure meshi:v0.1.99` prints
what `clusterctl init` would apply. The version must belong to a
release series in `metadata.yaml`. [Development](development.md) has
the image and the release steps.

## Step 2: a cluster from the inventory (planned)

> **Not there yet**: cluster templates, kubeadm, and Kamaji. This is how
> clusters on meshi's hosts are meant to work once step 2 is done. The flavor
> names are a draft and will change. A cluster with Talos on meshi's hosts
> [works today](#7-clusters-on-your-servers), with files that you write.

meshi gives a cluster its machines. Cluster API's control plane and
bootstrap providers decide how the control plane runs and how a server
becomes a node, so step 2 is meant to work with several of them
([support matrix](roadmap.md#support-matrix)). Each combination gets a
cluster template of its own, a flavor, which `clusterctl generate
cluster --flavor` picks
([clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/clusterctl.md#L355-L357)).
The first ones:

| Flavor | Control plane | Workers |
|---|---|---|
| `kamaji-talos` | Kamaji: pods in the management cluster, no control plane hosts | Talos |
| `talos` | Talos on meshi hosts | Talos |
| the default | kubeadm on meshi hosts | kubeadm on Ubuntu or Debian with cloud-init |
| `kamaji` | Kamaji | kubeadm on Ubuntu or Debian with cloud-init |

The flow is Cluster API's usual one; what is meshi's is where the
machines come from:

1. Install the providers of the combination next to meshi. The first
   `clusterctl init` on a management cluster brings kubeadm's when you
   name no others ([above](#2-initialise-the-management-cluster)). For
   the others, name them with their versions:

   ```console
   $ clusterctl init --infrastructure meshi \
       --control-plane talos:<version> --bootstrap talos:<version>
   ```

   Without a version, clusterctl takes a provider's latest final
   release over newer pre-releases
   ([clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/repository/repository_versions.go#L86-L127)).
   For Talos's providers that is the series for the contract `v1beta2`,
   0.7 of the bootstrap provider and 0.6 of the control plane provider,
   final since 28 December 2026
   ([metadata](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/92063a3d219472350017f7ab01e1186660fcbf3a/config/metadata/metadata.yaml#L19-L21),
   [bootstrap](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/releases/tag/v0.7.0),
   [control plane](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/releases/tag/v0.6.0)).
   clusterctl knows
   the providers of the [support matrix](roadmap.md#support-matrix) by
   name: `kamaji`, `talos`, `rke2`, `k0sproject-k0smotron`, `microk8s`
   and `canonical-kubernetes`, but not k3s-io's K3s provider; its K3s
   name, `kubekey-k3s`, is KubeKey's ([the
   list](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/config/providers_client.go#L84-L110),
   [URLs](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/config/providers_client.go#L385-L389)).
   Kamaji's provider needs Kamaji itself in the management cluster,
   and more: see [below](#kamaji-control-plane-and-talos-workers).
2. Label the hosts, and choose the **control plane endpoint**, the
   address at which the cluster's API server is reached. Where the
   control plane runs on meshi hosts, you give it: a DNS name or an
   address in front of the control plane hosts, or a virtual IP that
   kube-vip or Talos moves between them. With Kamaji you give none:
   Kamaji's provider writes the address of its Service into the
   `MeshiCluster`, once it is set up for it as
   [below](#kamaji-control-plane-and-talos-workers). [The control plane endpoint](#the-control-plane-endpoint) has the details.
3. Render a cluster from meshi's template for the combination and
   apply it:

   ```console
   $ clusterctl generate cluster example-cluster --infrastructure meshi \
       --flavor talos --kubernetes-version v1.34.1 \
       --control-plane-machine-count 3 --worker-machine-count 2 > example-cluster.yaml
   $ kubectl apply -f example-cluster.yaml
   ```

   `--control-plane-machine-count` is the number of control plane
   hosts in the default and `talos` flavors. The Kamaji flavors take no
   control plane hosts; their templates are meant to use the count for
   the `KamajiControlPlane`'s replicas, pods in the management cluster.

   For `kamaji-talos` the workers' `TalosConfigTemplate` comes in a
   second step, once Kamaji has made the tenant control plane: its CA,
   its address and a bootstrap token registered in the tenant cluster
   go into the template ([below](#kamaji-control-plane-and-talos-workers)).
4. Each `MeshiMachine` waits until the cluster's infrastructure is
   ready and its bootstrap provider has written the machine's bootstrap
   data, then claims an `Available` host that matches its template's
   host selector (the host becomes `Claimed`). ump installs the
   operating system of the template's OS profile on the server and puts
   the bootstrap data next to it, whichever provider wrote it:
   cloud-config for kubeadm, a machine configuration for Talos. The
   first boot reads it and joins the server to the cluster. Where
   nothing else sets the node's provider ID, meshi sets it
   ([provider IDs](#provider-ids)).
5. Follow it and fetch the kubeconfig:

   ```console
   $ clusterctl describe cluster example-cluster
   $ clusterctl get kubeconfig example-cluster > example-cluster.kubeconfig
   ```

   Then install a CNI into the new cluster, as with every Cluster API
   provider. Kamaji's add-ons are CoreDNS, kube-proxy and
   konnectivity, no CNI
   ([addons](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/tenantcontrolplane_types.go#L506-L516)).

Deleting a machine, or scaling down, gives its host back to the
inventory, once what the cluster left on its disks is erased ([when a machine
goes](#when-a-machine-goes)).

### kubeadm on meshi hosts

The objects meshi adds, next to Cluster API's own `Cluster`,
`KubeadmControlPlane` and `MachineDeployment` (a sketch):

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: example-cluster
spec:
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: example-cluster
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: KubeadmControlPlane
    name: example-cluster-control-plane
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: example-cluster
spec:
  controlPlaneEndpoint:
    host: k8s.example.com
    port: 6443
---
# Referenced by the KubeadmControlPlane's
# spec.machineTemplate.spec.infrastructureRef; the workers' template
# is referenced by the MachineDeployment the same way.
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachineTemplate
metadata:
  name: example-cluster-control-plane
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: control-plane
          meshi.zhurko.de/location: fsn1-dc14   # one location: no failure domains
      osProfile:
        name: ubuntu-24.04-cloud-init   # planned: ump has no cloud-init profile yet
```

### Kamaji control plane and Talos workers

Planned as the first combination. Kamaji runs the control plane as
pods in the management cluster; Kamaji calls it a tenant control plane,
and the cluster it serves a tenant cluster
([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/concepts/tenant-control-plane.md)).
The cluster has no control plane hosts: every meshi host in it is a
Talos worker.

The sketch uses fields these kinds have today:

| Kinds | From | API version |
|---|---|---|
| `Cluster`, `MachineDeployment` | Cluster API v1.11 or later ([Cluster](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/cluster_types.go), [MachineDeployment](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinedeployment_types.go)) | `cluster.x-k8s.io/v1beta2` |
| `KamajiControlPlane` | Kamaji's provider, release v0.22.0 ([KamajiControlPlane](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/api/v1alpha2/kamajicontrolplane_types.go#L107-L246)) | `controlplane.cluster.x-k8s.io/v1alpha2` |
| `TalosConfigTemplate` | Talos's bootstrap provider, release v0.7.0, the version for contract `v1beta2` ([TalosConfigTemplate](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/92063a3d219472350017f7ab01e1186660fcbf3a/api/v1beta1/talosconfig_types.go#L17-L40)) | `bootstrap.cluster.x-k8s.io/v1beta1` |
| `MeshiCluster`, `MeshiMachineTemplate` | meshi ([reference](reference.md#meshicluster)) | `infrastructure.cluster.x-k8s.io/v1alpha1` |

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: example-cluster
spec:
  clusterNetwork:
    pods:
      cidrBlocks: ["10.244.0.0/16"]
    services:
      cidrBlocks: ["10.96.0.0/12"]
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: KamajiControlPlane
    name: example-cluster
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: example-cluster
---
apiVersion: controlplane.cluster.x-k8s.io/v1alpha2
kind: KamajiControlPlane
metadata:
  name: example-cluster
spec:
  version: v1.34.1
  replicas: 2
  dataStoreName: default
  addons:
    coreDNS: {}
    kubeProxy: {}
    konnectivity: {}
  network:
    serviceType: LoadBalancer
    additionalServicePorts:         # Talos workers reach the signer here
      - name: talos-csr-signer
        port: 50001
        targetPort: 50001
  deployment:
    extraContainers:                # in place of Talos's trustd
      - name: talos-csr-signer
        image: ghcr.io/clastix/talos-csr-signer@sha256:<digest>   # only "latest" is published
        ports:
          - containerPort: 50001
        env:
          - name: TALOS_TOKEN
            valueFrom:
              secretKeyRef:
                name: example-cluster-talos-ca
                key: token
        volumeMounts:
          - name: talos-ca
            mountPath: /etc/talos-ca
            readOnly: true
          - name: tls-cert
            mountPath: /etc/talos-server-crt
            readOnly: true
    extraVolumes:
      - name: talos-ca
        secret:
          secretName: example-cluster-talos-ca
      - name: tls-cert
        secret:
          secretName: example-cluster-talos-tls-cert
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: example-cluster
spec: {}                            # no endpoint: Kamaji's provider writes it
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: MachineDeployment
metadata:
  name: example-cluster-workers
spec:
  clusterName: example-cluster
  replicas: 2
  selector:
    matchLabels:
  template:
    spec:
      clusterName: example-cluster
      version: v1.34.1
      bootstrap:
        configRef:
          apiGroup: bootstrap.cluster.x-k8s.io
          kind: TalosConfigTemplate
          name: example-cluster-workers
      infrastructureRef:
        apiGroup: infrastructure.cluster.x-k8s.io
        kind: MeshiMachineTemplate
        name: example-cluster-workers
---
apiVersion: bootstrap.cluster.x-k8s.io/v1beta1
kind: TalosConfigTemplate
metadata:
  name: example-cluster-workers
spec:
  template:
    spec:
      generateType: none
      # Applied once Kamaji has made the tenant control plane: a whole
      # Talos worker configuration, built from Kamaji's cluster CA, the
      # tenant control plane's address and a bootstrap token registered
      # in the tenant cluster.
      data: "<Talos worker configuration>"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachineTemplate
metadata:
  name: example-cluster-workers
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: worker
      osProfile:
        name: talos-1.15          # ump's profile of Talos
```

What the YAML does not show, and the template and its docs will carry:

- **Kamaji in the management cluster.** Kamaji is installed with its
  Helm chart, which needs cert-manager (`clusterctl init` installs it
  when it is missing:
  [clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/reference/clusterctl/commands/init.md#cert-manager))
  and a StorageClass for the tenants' datastores, which hold each
  tenant cluster's state
  ([datastore](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/concepts/datastore.md)).
  Its authors publish no version-pinned releases of Kamaji itself,
  only the latest edge release; pinned stable releases come with a
  CLASTIX subscription
  ([install](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/getting-started/kamaji-generic.md#install-kamaji-controller)).
  The tenant control planes need an address the hosts reach
  ([addresses and ports](#addresses-and-ports)).
- **Kamaji's provider must know `MeshiCluster`.** The provider handles
  only the infrastructure kinds its code names, such as
  `HetznerCluster` or `KubevirtCluster`: it writes the endpoint into
  most of them and checks it in the others. For any other kind it
  fails with "unsupported infrastructure provider"
  ([code](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller_cluster_patch.go#L105-L152)),
  unless the alpha feature gate `DynamicInfrastructureClusterPatch` is
  on
  ([gate](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/main.go#L77-L102))
  and the flag `--dynamic-infrastructure-clusters` names the kind
  ([flag](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/main.go#L57-L58)).
  The provider's manifests set both from two variables
  ([the
  flags](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/manager/manager.yaml#L73-L74));
  set them before `clusterctl init`:

  ```console
  $ export CACPPK_DYNAMIC_INFRASTRUCTURE_CLUSTER_PATCH=true
  $ export CACPPK_INFRASTRUCTURE_CLUSTERS=MeshiCluster
  $ clusterctl init --infrastructure meshi --control-plane kamaji --bootstrap talos:<version>
  ```

  `talos:<version>` names a release of Talos's bootstrap provider for
  contract `v1beta2`, as in item 1 of the [flow above](#step-2-a-cluster-from-the-inventory-planned).
  clusterctl skips a provider that is already installed in the same
  version
  ([code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/init.go#L329-L337)),
  so set the variables before Kamaji's provider is first installed.
  The provider's ClusterRole names its own infrastructure kinds one by
  one and does not cover kinds added this way
  ([RBAC](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/rbac/role.yaml#L52-L89)).
  meshi is to ship a ClusterRole that lets Kamaji's provider get, list,
  watch and patch `meshiclusters`, bound to the provider's
  ServiceAccount, `capi-kamaji-controller-manager` in `kamaji-system`
  ([components](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/control-plane-components.yaml#L17731-L17732)).
  The provider writes the endpoint on every pass, whatever the
  `MeshiCluster` holds
  ([code](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller_cluster_patch.go#L173-L202)).

  Another way, behind another alpha gate: with
  `CACPPK_SKIP_INFRA_CLUSTER_PATCH=true` Kamaji's provider writes
  nothing into the `MeshiCluster`
  ([code](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller.go#L231-L247)),
  and you give the `MeshiCluster` an address you fixed for the tenant
  control plane in the `KamajiControlPlane`'s `network`
  ([fields](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/api/v1alpha2/kamajicontrolplane_types.go#L127-L136)).
  That needs no rights on `meshiclusters`, but nothing checks that the
  two addresses match.
- **The Talos worker configuration.** Talos's bootstrap provider
  generates a cluster CA of its own unless the cluster's Talos secrets
  already exist
  ([source](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L44-L108));
  under Kamaji the workers must trust Kamaji's. Whether Talos secrets
  made beforehand with Kamaji's CA would let the provider generate the
  workers' configuration itself is to be checked. A generated
  configuration also makes the provider write the cluster's
  `<cluster>-ca` Secret, controlled by the `Cluster`, where none exists
  yet, and Kamaji's provider fails on such a Secret, so the order in
  which the two run matters
  ([bootstrap provider](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/talosconfig_controller.go#L599-L603),
  [Secret](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L132-L166),
  [Kamaji](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller_resources.go#L65-L127);
  read from the code, not tried). Until that is checked, the template
  sets `generateType: none`, as Cozystack does, which makes the
  provider pass on the configuration in `data` instead of generating
  one
  ([types](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/api/v1beta1/talosconfig_types.go#L24-L27)).
  The provider then reads neither `talosVersion` nor `hostname`; it
  loads the data with the Talos version it is built with, v1.15.0 in
  v0.7.0, and writes it back without comments
  ([source](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/92063a3d219472350017f7ab01e1186660fcbf3a/controllers/talosconfig_controller.go#L495-L520),
  [go.mod](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/92063a3d219472350017f7ab01e1186660fcbf3a/go.mod#L12)).
  The configuration is built from Talos's own secrets, Kamaji's
  cluster CA, the tenant control plane's address and a bootstrap token
  registered in the tenant cluster, as
  [Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes-nodes/templates/_talosconfigtemplate.tpl)
  does. It turns off KubePrism, a load balancer that Talos runs on
  every node in front of the Kubernetes API, and that picks among the
  cluster's endpoint and the Talos control plane nodes it learns of
  through Talos's cluster discovery
  ([KubePrism](https://docs.siderolabs.com/talos/v1.14/configure-your-talos-cluster/system-configuration/kubeprism)).
  And the tenant cluster gets RBAC that lets nodes read
  EndpointSlices, which a Talos control plane would grant itself
  ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/internal/app/machined/pkg/controllers/k8s/internal/k8stemplates/talos.go),
  [Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/templates/talos/bootstrap-token-tenant-job.yaml)).
- **A second step for the workers.** Kamaji's CA, the tenant control
  plane's address and the bootstrap token exist only once Kamaji has
  made the tenant control plane
  ([Kamaji](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller.go#L183-L201)),
  so `clusterctl generate cluster` cannot fill them in: the workers'
  `TalosConfigTemplate` is applied in a second step. It cannot be
  changed afterwards
  ([webhook](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/api/v1beta1/talosconfigtemplate_webhook.go#L44)):
  a new one under a new name, for a new CA or token too, rolls the
  workers. Cozystack applies its template from a Job and names it by a
  hash of its content, leaving the CAs and tokens out of the hash
  ([Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes-nodes/templates/_talosconfigtemplate.tpl#L1-L34)),
  and puts the token into the tenant cluster from another Job
  ([token](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/templates/talos/bootstrap-token-tenant-job.yaml#L1-L25)).
  The token must stay valid as long as machines are made from the
  template, and it is on every worker's disk. Whether the cluster can
  be applied in one step instead, with a CA made beforehand, which
  Kamaji keeps
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/internal/resources/ca_certificate.go#L97-L121)),
  a fixed address and the token applied by a ClusterResourceSet, is to
  be checked.
- **The certificate signer.** Every Talos node serves Talos's API, and
  a worker gets the certificate for it from trustd, a Talos service on
  the control plane nodes
  ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/internal/app/machined/pkg/controllers/secrets/api.go#L355-L420)).
  Kamaji runs no trustd. Without one, the worker joins the cluster,
  but its boot sequence does not complete, and it reboots after
  Talos's 70-minute boot timeout, again and again
  ([timeout](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/pkg/machinery/constants/constants.go#L1045-L1046),
  [boot](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/internal/app/machined/pkg/runtime/v1alpha1/v1alpha1_sequencer_tasks.go#L337-L418),
  [Kamaji guide](https://github.com/clastix/kamaji/blob/71434957f64606832018f7d0d90265c702913a0c/docs/content/guides/talos-workers.md)).
  A signer answers in trustd's place, as a sidecar of the tenant
  control plane. Two exist. The YAML above runs the experimental
  [talos-csr-signer](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/README.md)
  of Kamaji's authors
  ([sidecar](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md)).
  Kamaji's own guide for Talos workers, still an open [pull
  request](https://github.com/clastix/kamaji/pull/1444), uses another,
  kamaji-trustd, in the same place. talos-csr-signer's Secrets hold the
  Talos CA, the token, and the signer's certificate, made with
  cert-manager from the Talos CA; whoever can read them can mint
  certificates for the workers' Talos API. The signer's certificate
  must name the address at which the workers reach it, the tenant
  control plane's IP, because a worker checks the certificate against
  the address it dials
  ([Talos](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/pkg/machinery/client/resolver/roundrobin.go#L72-L84)).
  So the template either fixes that address before the cluster is
  made, as the signer's guide does with a MetalLB address
  ([certificate](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md#L106-L108),
  [address](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md#L164-L173)),
  or has the certificate issued once the Service has its address.
  talos-csr-signer publishes its image only under the tag `latest`
  ([workflow](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/.github/workflows/latest.yml)),
  so the template pins the image by digest, or builds it from a pinned
  commit, as Cozystack does
  ([Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/images/talos-csr-signer/Dockerfile)).

[Cozystack](https://github.com/cozystack/cozystack) runs Kamaji with
Talos workers on KubeVirt or Proxmox virtual machines, with a
hand-built worker configuration and talos-csr-signer
([cluster](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/templates/cluster.yaml),
[workers](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes-nodes/templates/_talosconfigtemplate.tpl)).
Its infrastructure kinds are among those Kamaji's provider names, so it
needs no feature gate.

### The control plane endpoint

A `MeshiCluster`'s endpoint comes from one of three places:

- **You give it**: a DNS name or an address in front of the control
  plane hosts, a virtual IP that kube-vip or Talos moves between them,
  or a load balancer you run. Talos can also move a Hetzner Cloud
  floating IP
  ([Talos](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/pkg/machinery/config/types/network/hcloud_vip.go#L20-L21)).
  Which of these work between Hetzner servers is to be tested.
- **The control plane provider writes it.** Kamaji writes the address
  of the Service in front of the tenant control plane
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/tenantcontrolplane_funcs.go#L59-L90)).
- **meshi makes it**, later. CAPH, for example, puts a Hetzner Cloud
  load balancer in front of the control plane servers
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/05-baremetal/05-load-balancer-targets.md));
  meshi could do the same through ump. Whether and how is open.

A `MeshiCluster` accepts an empty endpoint, writes none it did not
make, and is ready once host and port are set; another party may set
them after the object is created. It does not wait for the
`Cluster`'s endpoint, although the contract advises that for providers
that do not make the endpoint
([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-cluster.md#L251-L252)):
with Kamaji that wait would never end. Kamaji's provider waits for the
`Cluster`'s endpoint, and then for the cluster's infrastructure,
before it initializes the control plane
([Kamaji](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller.go#L248-L262)).
Until the control plane is initialized, Cluster API takes the
`Cluster`'s endpoint only from a ready infrastructure cluster
([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/reconcilers/cluster/cluster_controller_phases.go#L210-L228));
from the control plane provider it takes it only afterwards
([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/reconcilers/cluster/cluster_controller_phases.go#L318-L341)).
CAPH's `HetznerCluster` without a load balancer is ready the same way,
once host and port are set
([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/controllers/hetznercluster_controller.go#L347-L357)).

A `MeshiCluster` that another system manages is left alone. Cluster
API marks such an object with `cluster.x-k8s.io/managed-by`: its
[contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-cluster)
calls it a label, its
[code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/util/annotations/helpers.go#L38-L41)
checks an annotation.

### Bootstrap data

The bootstrap provider writes each machine's bootstrap data into a
Secret: cloud-config for kubeadm, RKE2 or K3s, Ignition for kubeadm on
Flatcar, a Talos machine configuration for Talos. meshi does not guess
its kind. The Secret's `format` key says it where the provider writes one.
Talos's provider writes only the data itself
([source](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L168-L204)),
and there the machine's OS profile says it. So far a profile that is not
Talos is refused. meshi changes no bootstrap data; it reads a Talos
configuration to check it before a server is taken.

For cloud-init, ump writes it next to the new system as a NoCloud
seed. NoCloud is how cloud-init reads its data from the machine itself:
from a small vfat or ISO 9660 filesystem labeled `cidata`, or from a
seed directory in the installed system
([cloud-init](https://github.com/canonical/cloud-init/blob/72073b0b1d7c65a16a016f9d75d123df1425dde0/cloudinit/sources/DataSourceNoCloud.py#L27-L59)).
ump writes either.

For Talos, ump writes it to the STATE partition of the new system,
where Talos looks for its machine configuration before it looks
anywhere else
([configuration](https://docs.siderolabs.com/talos/v1.14/configure-your-talos-cluster/system-configuration/acquire.md)).
Talos's `nocloud` platform could read a volume labeled `cidata`
instead, but it takes any volume of the server with that label
([code](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/internal/app/machined/pkg/runtime/v1alpha1/platform/internal/blockutils/blockutils.go#L31-L60)).
On a server that keeps some of its disks, that can be the cloud-init
volume of a virtual machine, and the new system would start with that
machine's configuration. Talos does not document STATE as a way to
hand over a configuration. ump does it since v0.14.0, and it works on a
real Hetzner Cloud server; on a dedicated one it is still to be tested.
meshi installs Talos so on [a server outside any
cluster](hosts.md#talos) today.

Flatcar's Ignition file comes later.

Next to the data, cloud-init's seed carries meta-data that meshi writes
for the machine: an instance ID, a hostname of its own and its provider
ID.
cloud-init renders kubeadm's cloud-config as a template, so a kubeadm
configuration can take the node's name or the kubelet's provider ID
from that meta-data
([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/bootstrap/kubeadm/pkg/cloudinit/cloudinit.go#L35),
[Metal3](https://github.com/metal3-io/cluster-api-provider-metal3/blob/38d25da3dd0d7f49f60a5e661704642166212518/docs/api.md#L146-L172)).
Talos gets no meta-data: ump adds the hostname to the machine
configuration it writes, and on a dedicated server its address. A
configuration that names the host otherwise is refused.

The bootstrap data holds the cluster's secrets. meshi never logs it.
A later step may serve it once per machine from a short-lived address
instead of leaving it on the disk, once Talos and cloud-init have been
shown to fetch it that way.

On Hetzner Robot and Hetzner Cloud, servers are installed from the
rescue system at first. Hetzner Cloud servers may later be rebuilt
from an image with user data instead: Hetzner's Go client can pass
user data to a rebuild
([changelog](https://github.com/hetznercloud/hcloud-go/blob/5aa96c837ce5cd8517420eb6a7430d31ebd01c51/CHANGELOG.md#L256-L266)),
and CAPH's server recycling rebuilds servers that way
([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/06-advanced/05-server-recycling.md#L38-L41)).
Either way the last check of an installation needs no SSH into the new
system: Talos has no shell and is managed through its API only
([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/README.md)).

### Provider IDs

Cluster API matches a node to its machine only by the provider ID: the
node's `spec.providerID` must equal the machine's
([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/reconcilers/machine/machine_controller_noderef.go#L227-L245)).
Until it does, the machine has no node. meshi's is
`meshi://<type>/<server-id>`, such as `meshi://hetzner-robot/2345678`,
on every host. Who sets it on the node:

- **The kubelet**, where the bootstrap data gives each machine its own
  value: a kubeadm configuration can take it from the seed's meta-data
  ([bootstrap data](#bootstrap-data)).
- **A cloud controller manager**, where one runs, such as Hetzner's.
- **meshi**, otherwise: it is meant to set the provider ID on the Node
  in the workload cluster once the node has registered, finding the
  node by the hostname the machine was installed with, as the Metal3
  provider does
  ([Metal3](https://github.com/metal3-io/cluster-api-provider-metal3/blob/38d25da3dd0d7f49f60a5e661704642166212518/baremetal/metal3machine_manager.go#L2383-L2454)).
  A node's provider ID can be set once, from empty, and not changed
  afterwards
  ([Kubernetes](https://github.com/kubernetes/kubernetes/blob/b63bb470f728d1215ebf2aa9c11c91ca3cdcd210/pkg/apis/core/validation/validation.go#L8235-L8239)).

Talos needs none of these. An [install for the machine that claimed a
host](hosts.md#installing-a-claimed-host) writes the ID into the kubelet's part of
the machine configuration, before the server starts. Without that a Talos worker
under Kamaji would have none. Its configuration is
the same for every machine, so it carries no provider ID; Talos's
kubelet does not take the one its `nocloud` platform reads
([kubelet](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/internal/app/machined/pkg/controllers/k8s/kubelet_spec.go#L145-L148));
and Talos's own cloud controller manager needs access to Talos's API
on control plane nodes, which a Kamaji cluster does not have
([Talos CCM](https://github.com/siderolabs/talos-cloud-controller-manager/blob/a768fee07d7ea5fcffc418db1e70b5a6316c60dc/docs/install.md#L17-L33)).

Hetzner's cloud controller manager accepts only `hcloud://` and
`hrobot://` provider IDs ([provider
IDs](https://github.com/hetznercloud/hcloud-cloud-controller-manager/blob/4d4cc1dd6ee98d0cc23b7ad42745e59b73da87d6/docs/explanation/provider-id.md)),
and finds a node without one by its name, which must then equal the
server's name at Hetzner
([instances](https://github.com/hetznercloud/hcloud-cloud-controller-manager/blob/4d4cc1dd6ee98d0cc23b7ad42745e59b73da87d6/internal/instance/instances.go#L130-L171));
CAPH renames Robot servers after their nodes for that
([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/pkg/services/baremetal/host/host.go#L2134-L2135)).
So it cannot run in a cluster whose nodes have meshi's IDs. Whether a
cluster may choose Hetzner's own as it is made is open ([open
questions](roadmap.md#open-questions)).

### Failure domains

Failure domains spread a cluster's control plane machines. The kubeadm
and Talos control plane providers pick them from the `Cluster`'s list
([kubeadm](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/controlplane/kubeadm/pkg/control_plane.go#L189-L203),
[Talos](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/blob/d0a543f08d50374496c46fca6eedf702de037af3/controllers/controlplane.go#L119-L160)),
which Cluster API copies from the infrastructure cluster
([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/reconcilers/cluster/cluster_controller_phases.go#L230-L239)).
So a `MeshiCluster` lists the locations its control planes may use as
failure domains, in `spec.failureDomains`
([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-cluster.md#L280-L306)).
A `MeshiMachine` must be placed in the failure domain its `Machine`
names
([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-machine.md#L230-L246)):
it adds the location to its template's host selector, and waits while
no such host is `Available`. A template whose selector names one
location, as the kubeadm sketch above does, suits only a cluster
without failure domains.

### Addresses and ports

A machine reports one address, the main public one of its server. Where the
server has more, or a failover address, meshi does not name them: such an address
may be the cluster's endpoint, and lead to another server. Talos's control plane
provider reaches the control plane hosts at them
([source](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/blob/d0a543f08d50374496c46fca6eedf702de037af3/controllers/taloscontrolplane_controller.go#L963-L1041)).

| From | To | Port | With |
|---|---|---|---|
| the hosts | the control plane endpoint | the endpoint's | every combination |
| the hosts | Kamaji's konnectivity server | 8132 ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/concepts/konnectivity.md)) | Kamaji |
| Talos workers | the signer in trustd's place | 50001 ([signer](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md)) | Kamaji with Talos workers |
| the management cluster | Talos's API on the control plane hosts | 50000 ([ports](https://github.com/siderolabs/talos/blob/e3d06c54ff647f9d532478881b710e6d02f25853/pkg/machinery/constants/constants.go#L544-L559)) | Talos control planes |

Konnectivity is a tunnel that an agent on each node opens to the
control plane. Through it the API server reaches the nodes for `exec`,
logs and port forwards where it cannot reach them directly, for
example across networks
([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/concepts/konnectivity.md)).

With Kamaji the management cluster gives the tenant control planes an
address the hosts reach: a Service of type LoadBalancer (a cloud load
balancer, or MetalLB with addresses the hosts can reach) or node ports
([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/types.go#L37-L38)).
Which of these work with Hetzner's networks is to be tested, and the
docs will say which setups were.

The [roadmap](roadmap.md#step-2-provisioning) has the plan: the
targets, the support matrix, what meshi provides and the open
questions.

## See also

- [Getting started](getting-started.md): the inventory step by step,
  installed with Helm.
- [Installation](install.md): Helm, clusterctl, exposing the UI,
  upgrades.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for hosts today.
- The [Cluster API book](https://cluster-api.sigs.k8s.io/): clusterctl,
  management clusters, providers.
