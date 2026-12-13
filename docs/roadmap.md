<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Roadmap

meshi is built in steps, each usable on its own: first an inventory of
the servers you rent, then provisioning those servers into Cluster API
clusters, then more ISPs. This page says what is done and what is
planned.

Plans are plans: nothing here has a date, and an item on this page is
not a promise that it will ship in this form. The order within a step
can change, and so can the details as the work shows what is needed.
If you want to move an item forward, open an issue first
([contributing](../CONTRIBUTING.md)).

## Step 1: the inventory (this version)

Done. meshi finds the servers in your ISP accounts, knows their
hardware, keeps them in the management cluster and lets you operate
them. [Design](design.md) describes how.

- **Two custom resources.** `MeshiAccount` (`macct`), one per ISP
  account, and `MeshiHost` (`mhost`), one per server, in
  `infrastructure.cluster.x-k8s.io/v1alpha1`, namespaced and labeled
  for clusterctl. Kubernetes is the database: RBAC, audit logs and
  GitOps apply.
- **Two providers.** Hetzner Robot (`hetzner-robot`, dedicated
  servers) and Hetzner Cloud (`hetzner-cloud`, the servers of a
  project), through [ump](https://github.com/ofzhur/ump)'s provider
  layer.
- **The sync worker.** Lists every account each `syncInterval` (15
  minutes by default), at once on request (Sync now, the
  `sync-requested` annotation) or after a change to the account; backs
  off after errors and for 5 minutes after a rate limit; at most two
  ISP calls of one account at a time; accounts can be paused. New
  servers appear as `Pending` and become `Available` once their details
  are read; servers that are gone become `Missing` and are never
  deleted by meshi.
- **Hardware facts.** From Hetzner Robot's product catalog, from
  Hetzner Cloud's server types, and from an SSH inspection with a key
  you provide, on request or, where the account turns `auto` on, by
  itself for running hosts not inspected yet: it runs read-only
  commands, records the server's host key at the first inspection and
  refuses a different key later. Facts from an
  inspection rank above the API's, the API's above the catalog's.
- **Operations.** `refresh`, `inspect`, `power-on`, `power-off`,
  `power-off-hard`, `reboot` and `reset`, asked for by an annotation on
  the host (from the UI, the API or `kubectl annotate`), run by the
  host controller one per host and several hosts at a time, and
  recorded in the host's status with who asked, when, and how it went.
- **Labels and intent.** System labels that describe each server
  (account, provider, server ID, kind, location, product,
  architecture), labels an account puts on all its hosts, your own
  labels, a maintenance flag and a description per host.
- **A REST API.** `/api/v1` with an `admin` and a `viewer` token,
  `--auth-mode none` for use behind an authenticating proxy, a live
  event stream, and an OpenAPI description ([REST API](api.md)).
- **Sign-in and roles.** People sign in as themselves once
  `publicURL` is set: through an identity provider (Google, GitHub,
  Microsoft Entra ID, GitLab, Okta, Keycloak, Auth0 or any OpenID
  Connect provider), or as local users with a password and TOTP. Four
  roles (`viewer`, `operator`, `admin`, `user-admin`) are given per
  namespace by role bindings; sessions, lockout, throttles and an audit
  log of sign-ins and changes come with it. Without `publicURL` meshi
  works with the two shared tokens as before
  ([authentication](authentication.md), [security](security.md)).
- **A web UI.** The hosts table with search, filters, sorting and bulk
  actions; the host page with hardware, addresses, provider details,
  labels, operations and conditions; accounts; summary cards of hosts
  by phase, cores, memory and monthly cost; the sign-in page and the
  administration of users, role bindings and sessions; light and dark
  ([web UI](ui.md)).
- **One binary, one chart.** The controllers, the API and the UI in one
  process, installed with Helm or clusterctl
  ([installation](install.md)).

Step 1 does not provision anything. The fields step 2 needs are in the
types already: a host's `spec.consumerRef` and the phase `Claimed`.
Nothing sets them yet, but the API refuses to delete a claimed host
and power actions on one need `force`.

## Next: secrets in Vault

Planned, as the next piece of work. meshi keeps ISP credentials, SSH
keys and its sign-in secrets in Kubernetes Secrets today. Vault (HashiCorp
Vault or OpenBao) becomes a second place for them, in phases:

1. **The Vault backend.** An account names a secret in Vault
   (`credentialsRef: {vault: {path: ...}}`) or a Secret, as today; meshi
   writes only below a `managed/` part of the namespace's tree, with
   check-and-set; it logs in with its ServiceAccount token, with no
   static Vault token; `meshi vault-config` prints the policy it needs.
   Vault runs in the management cluster as a release of its own, or by
   side. The chart's default stays Kubernetes Secrets.
2. **Vault by default.** Vault in the cluster becomes the default of the
   chart and the clusterctl components together; the sign-in secrets and
   the shared API tokens move there.
3. **Vault enforces namespaces**, with a Vault identity per namespace,
   for installations whose namespaces belong to different teams.
4. **SSH certificates** from Vault instead of stored keys, and the
   secrets of step 2.

Until then: encryption at rest for Secrets with a KMS provider, few
people with `get` and `list` on Secrets, meshi's rights narrowed with
`watchNamespaces` and `rbac.scope`, and `sha256:` verifiers in the token
files ([security](security.md#secrets)).

## Step 2: provisioning

Planned. The aim: `clusterctl init --infrastructure meshi` together
with the control plane and bootstrap providers you choose, then a
Cluster API cluster whose machines are servers from the inventory.

meshi becomes an infrastructure provider in Cluster API's sense (see
the [Cluster API book](https://cluster-api.sigs.k8s.io/)): it gives a
cluster its machines. Two other providers do the rest. The control
plane provider decides how the control plane runs, the bootstrap
provider how a server becomes a node ([Cluster API
concepts](https://cluster-api.sigs.k8s.io/user/concepts)). The
infrastructure providers for Hetzner (CAPH), AWS (CAPA) and Google
Cloud (CAPG) split the work the same way. So step 2 is built for
several control plane and bootstrap providers from the start: nothing
in meshi may assume kubeadm, cloud-init or control plane machines.
meshi itself creates no servers: a cluster's machines are servers you
already rent.

### Targets

In this order:

1. **A Kamaji control plane with Talos workers.**
   [Kamaji](https://github.com/clastix/kamaji) runs the control plane
   as pods in the management cluster, a hosted control plane, through
   its [Cluster API
   provider](https://github.com/clastix/cluster-api-control-plane-provider-kamaji).
   The cluster has no control plane machines: every meshi host in it is
   a worker. The workers run [Talos
   Linux](https://github.com/siderolabs/talos), an operating system for
   Kubernetes without a shell, managed through its own API, and get
   their configuration through Talos's [bootstrap
   provider](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos).
2. **Talos control planes on meshi hosts**, with Talos's [control
   plane
   provider](https://github.com/siderolabs/cluster-api-control-plane-provider-talos)
   and its bootstrap provider.
3. **kubeadm on Ubuntu or Debian with cloud-init**: control planes on
   meshi hosts with Cluster API's kubeadm control plane provider, and
   kubeadm workers under it or under Kamaji. These are the providers
   that the first `clusterctl init` on a management cluster installs
   when you name no others.

Later: kubeadm on Flatcar with Ignition, RKE2, K3s, and k0s, hosted
by k0smotron or on meshi hosts.

Kamaji with Talos workers comes first because it asks the most of
meshi: the cluster has no control plane hosts, the control plane
provider writes the endpoint, the bootstrap data is not cloud-init,
and nothing on the workers sets their provider IDs, so meshi is meant
to set them ([provider IDs](#what-meshi-provides)). Neither Kamaji nor Talos
supports the combination out of the box, so it needs three
workarounds:

- Kamaji's provider must be told about `MeshiCluster`, with an alpha
  feature gate and rights its ClusterRole does not give.
- The workers' configuration is built from Kamaji's cluster CA and a
  bootstrap token of the new cluster, once Kamaji has made its control
  plane, and handed to Talos's bootstrap provider whole.
- A small signer stands in for trustd, the service on Talos control
  plane nodes that gives each worker the certificate for Talos's API.

meshi's cluster template for the combination is meant to carry them;
[Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers) explains each, with its sources.
[Cozystack](https://github.com/cozystack/cozystack) runs the
combination on virtual machines, with a hand-built worker
configuration and a signer.

Upstream, three things matter for the plan. Sidero Labs no longer
develops Talos's Cluster API providers actively and points to Omni,
its own system for running Talos clusters; without a support
contract, support for the providers comes from the community
([README](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/README.md)).
Their versions for Cluster API's contract `v1beta2`, 0.7 of the
bootstrap provider and 0.6 of the control plane provider, are release
candidates so far
([bootstrap](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/tags),
[control plane](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/tags)).
Kamaji's authors publish only edge releases of Kamaji itself
([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).

### Support matrix

**First target**: what step 2 aims at first, in the order of the
targets above. **Later**: planned after those, in no promised order.
**Not planned**: no work is planned. **Hosted**: the control plane
runs as pods in the management cluster, and the cluster has no
control plane hosts.

| Control plane | Workers (bootstrap data) | Status |
|---|---|---|
| Kamaji, hosted | Talos (Talos configuration) | first target |
| Talos on meshi hosts | Talos (Talos configuration) | first target |
| kubeadm on meshi hosts | kubeadm on Ubuntu or Debian (cloud-config) | first target |
| Kamaji, hosted | kubeadm on Ubuntu or Debian (cloud-config) | first target |
| kubeadm on meshi hosts, or Kamaji | kubeadm on Flatcar (Ignition) | later |
| RKE2 on meshi hosts | RKE2 (cloud-config) | later |
| K3s on meshi hosts | K3s (cloud-config) | later |
| k0s, hosted by k0smotron or on meshi hosts | k0s (cloud-config) | later |
| Kamaji, hosted | RKE2 or K3s | not planned |
| kubeadm on meshi hosts | Talos (Talos configuration) | not planned |
| Talos on meshi hosts | kubeadm on Ubuntu or Debian (cloud-config) | not planned |
| MicroK8s or Canonical Kubernetes | their own (cloud-config: [MicroK8s](https://github.com/canonical/cluster-api-bootstrap-provider-microk8s/blob/b5bdcb2386191c988eef5056840cf4002b8e1364/controllers/microk8sconfig_controller.go#L629), [Canonical Kubernetes](https://github.com/canonical/cluster-api-k8s/blob/25b67ac55cbc75d149f69bff5aa33ca1963ba53b/pkg/cloudinit/scripts/cloud-config-template)) | not planned |

The status is for Hetzner Robot and Hetzner Cloud. The ISPs of
[step 3](#step-3-more-providers) follow wherever ump can install their
servers. Kamaji with RKE2 or K3s workers is not planned because RKE2
and K3s agents join an RKE2 or K3s server
([RKE2](https://github.com/rancher/cluster-api-provider-rke2/blob/4b2b4b42dc423fab5dbb65a02edcfd8412f3e647/pkg/rke2/config.go#L47-L48),
[K3s](https://github.com/k3s-io/cluster-api-k3s/blob/f7ea2e2f01836d83ee96aec25511d434dee9a6ca/pkg/cloudinit/worker_join.go#L26)),
which Kamaji is not. Talos workers under a kubeadm control plane would
need the same stand-in for trustd as under Kamaji, since neither runs
one ([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).
meshi installs none of these providers; you install them with
clusterctl next to meshi ([Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned)).

### What meshi provides

- **`MeshiCluster`**: the cluster's control plane endpoint, the host
  and port of its API server. You give it, or the control plane
  provider writes it, as Kamaji's does; later meshi may make one. A
  `MeshiCluster` writes no endpoint it did not make, and is ready once
  host and port are set ([the endpoint](cluster-api.md#the-control-plane-endpoint)).
- **`MeshiMachineTemplate`**, for the machines of a control plane or a
  MachineDeployment: a **host selector** over the hosts' labels, an
  **OS profile** that says what ump installs (the operating system and
  the disk layout, in terms of ump's
  [profiles](https://github.com/ofzhur/ump/blob/main/docs/profiles.md)),
  and, where the bootstrap provider does not say it, the kind of
  bootstrap data.
- **One machine kind for every ISP.** CAPH has a machine kind for
  Hetzner Cloud and one for Robot servers, and flavors that mix them,
  such as Cloud control planes with Robot workers
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/05-baremetal/01-introduction.md#L22-L26)).
  meshi has one, `MeshiMachine`: the template's host selector decides
  whether a machine gets a Robot or a Cloud server, and later one of
  step 3's (`meshi.zhurko.de/provider`, `/location`, your labels). So
  one cluster can take its control plane hosts from Hetzner Cloud and
  its workers from Robot. Its nodes then talk over the servers' public
  addresses unless a private network joins them, such as a Robot
  vSwitch joined to a Cloud Network or the WireGuard mesh ump plans
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/roadmap.md#L95-L109)).
- **`MeshiMachine`**: one machine. Once the cluster's infrastructure is
  ready and the machine's bootstrap data is written, as the contract's
  reference workflow describes
  ([contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine)),
  it **claims** an `Available` host that matches the selector by
  setting the host's `spec.consumerRef`, with the API server's
  optimistic concurrency, so that two machines never get the same
  host. Hosts in `Maintenance`, `Pending`, `Missing` or already
  `Claimed` are not claimed; when no host matches, the machine waits
  and says why.
- **Servers you already rent.** meshi creates and orders no servers,
  on Hetzner Cloud either: a machine that finds no free host waits.
  CAPH creates a Hetzner Cloud server for each machine and deletes it
  with the machine
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/03-reference/03-hcloud-machine-template.md#L7)),
  and reuses existing servers only as an option
  ([server
  recycling](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/06-advanced/05-server-recycling.md#L8-L11)).
  With meshi you create Hetzner Cloud servers yourself, by hand or
  with Terraform; they are in the inventory after the next sync or a
  Sync now.
- **Installation by ump**, from the rescue system, as `ump server
  reinstall` does today, with the bootstrap data next to the new
  system for its first boot. meshi reports the progress on the
  machine, goes on where it stopped after a restart, and needs no SSH
  into the new system, which Talos does not offer ([bootstrap data](cluster-api.md#bootstrap-data)).
- **Bootstrap data of any kind**: cloud-config, Ignition or a Talos
  machine configuration, passed on unread and unchanged, and never
  logged. Next to it ump writes meta-data that meshi makes for the
  machine: an instance ID, its hostname and its provider ID.
- **What ump adds for it**: an installation library meshi can call;
  whole-disk images for Talos from Talos's Image Factory, with a
  schematic you choose (system extensions, kernel arguments: [Image
  Factory](https://github.com/siderolabs/image-factory/blob/3877f98c9b4f8bb613f6d6071ddbc33afe38eb54/docs/api.md#L267-L331)),
  later Flatcar; the seed that carries the bootstrap data; Ubuntu and
  Debian images with cloud-init for kubeadm (ump's come without it
  today: [operating
  systems](https://github.com/ofzhur/ump/blob/main/docs/oses.md#ubuntu)),
  with containerd, kubelet and kubeadm in the cluster's Kubernetes
  version, in the image as in CAPA's machine images, or installed at
  the first boot as in CAPH's quick start
  ([CAPA](https://github.com/kubernetes-sigs/cluster-api-provider-aws/blob/69821afbad1f7203401021b819948bc9398bca8d/docs/book/src/topics/images/amis.md#L3-L16),
  [CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/03-node-image.md#L17-L30));
  firewall profiles for the ports a cluster needs; and a check that
  the new system is up that needs no SSH. Images you build yourself
  become OS profiles of your own.
- **Provider IDs** that name the server, not the Kubernetes object, so
  that they stay the same when a host object is created again. Cluster
  API matches a node to its machine by the node's `spec.providerID`.
  The kubelet sets it where the bootstrap data can give each machine
  its own value, as kubeadm's can through cloud-init's meta-data; a
  cloud controller manager sets it where one runs; otherwise meshi is
  meant to set it on the Node in the workload cluster once the node
  has registered, as the Metal3 provider does. Talos workers under
  Kamaji need meshi for it: their configuration is the same for every
  machine ([provider IDs](cluster-api.md#provider-ids)).
- **Failure domains**: a `MeshiCluster` lists the locations its
  control planes may use as failure domains, and a `MeshiMachine`
  claims only a host in the failure domain Cluster API gives it, so
  that control planes spread over locations ([failure domains](cluster-api.md#failure-domains)).
  A machine also reports its server's addresses and its location.
- **Networking**: the docs say which ports each combination needs
  ([addresses and ports](cluster-api.md#addresses-and-ports)) and which
  setups on Hetzner's networks were tested.
- **Cluster templates**, one per combination for `clusterctl generate
  cluster --flavor`, starting with Kamaji and Talos workers. The
  default template, used without `--flavor`, comes with kubeadm.
- **Upgrades and replacements.** Cluster API upgrades a cluster by
  replacing machines, and by default makes a new machine before it
  deletes an old one
  ([MachineDeployment](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinedeployment_types.go#L348-L377),
  [kubeadm](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/controlplane/kubeadm/v1beta2/kubeadm_control_plane_types.go#L630-L637),
  [Talos](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/blob/d0a543f08d50374496c46fca6eedf702de037af3/api/v1beta1/taloscontrolplane_types.go#L115-L153)).
  On meshi a new machine is a free host that ump installs anew, so a
  rolling upgrade needs a free host that matches the selector, unless
  the template frees an old host first: `maxSurge: 0` for a
  MachineDeployment (with `maxUnavailable: 1`) or a kubeadm control
  plane of three or more machines
  ([webhook](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/controlplane/kubeadm/webhooks/admission/kubeadmcontrolplane.go#L359-L370)),
  `OnDelete` for a Talos control plane. With Kamaji only the
  workers are replaced; the control plane is upgraded as pods
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/guides/upgrade.md#L3-L13)).
  The cluster templates are meant to say which they use.
- **Releasing hosts**: deleting a machine clears the host's
  `consumerRef` and gives the host back to the inventory: `Available`
  again, or `Maintenance` if it was flagged. A machine releases
  nothing while its cluster is paused, or while `clusterctl move`
  deletes it from the old management cluster (it marks such objects
  with `clusterctl.cluster.x-k8s.io/delete-for-move`:
  [clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/api/v1alpha3/annotations.go#L29-L33)),
  and a host whose machine has gone is not released by itself.

### Later in step 2

Once the first targets work:

- **ClusterClass.** Each combination also as a ClusterClass, which
  Cluster API turns on by default
  ([features](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/pkg/features/features.go#L115))
  and CAPH ships
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/templates/cluster-templates/v1beta1/cluster-class.yaml)).
  meshi then adds the `MeshiClusterTemplate` the contract asks for
  ([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-cluster.md#L54)).
- **Health checks and remediation.** A failed machine is otherwise
  deleted and replaced, which on meshi means another free host and a
  new installation. A `MeshiRemediationTemplate` for Cluster API's
  MachineHealthChecks
  ([MachineHealthCheck](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinehealthcheck_types.go#L150-L155))
  is meant to reboot or reset the server with meshi's operations
  first, as CAPH's remediation templates reboot it
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/06-advanced/04-custom-templates-mhc.md#L7-L13)).
- **Autoscaling.** Cluster API's cluster autoscaler scales
  MachineDeployments, which on meshi claims and releases free hosts.
  Scaling from zero needs a `MeshiMachineTemplate` that reports the
  capacity of the hosts it selects
  ([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-machine.md#L534-L536)).
  Kamaji runs the autoscaler beside a tenant control plane
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/cluster-api/cluster-autoscaler.md#L1-L13)).
  Machine pools, which CAPA maps to AWS's Auto Scaling groups
  ([CAPA](https://github.com/kubernetes-sigs/cluster-api-provider-aws/blob/69821afbad1f7203401021b819948bc9398bca8d/docs/book/src/topics/machinepools.md)),
  are not planned: an inventory has no such group.

### Open questions

- **The provider ID format**: `meshi://<type>/<server-id>`
  (`meshi://hetzner-robot/2345678`) everywhere, or Hetzner's own on
  Hetzner hosts, which Hetzner's cloud controller manager needs,
  together with node names equal to the servers' names ([provider IDs](cluster-api.md#provider-ids)).
- **An endpoint meshi makes itself**, for example a Hetzner Cloud load
  balancer through ump: whether, and how.
- **What a release does to the server first**: nothing, a power-off,
  or erasing the disks. Today the inventory never erases anything; a
  released disk still holds the machine's bootstrap data with the
  cluster's secrets, which speaks for erasing it.
- **Upgrades without a spare host.** Should a host released during an
  upgrade go back to the same MachineDeployment or control plane
  first, as the Metal3 provider's `nodeReuse` does
  ([Metal3](https://github.com/metal3-io/cluster-api-provider-metal3/blob/38d25da3dd0d7f49f60a5e661704642166212518/docs/api.md#L592-L615)),
  and may it keep its data then, against an erase on release? Are
  Cluster API's in-place updates (alpha:
  [features](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/pkg/features/features.go#L121))
  or Talos's own upgrade worth supporting instead of a reinstall?
- **Servers on demand.** Should a machine that finds no free host
  create a Hetzner Cloud server through ump, and delete it with the
  machine, as CAPH does, and later on step 3's clouds? ump plans to
  create and delete cloud instances
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/roadmap.md#L155-L156)).
  This also decides whether the cluster autoscaler can add nodes
  beyond the inventory.
- **Claims across namespaces.** A host lives in its account's
  namespace, a `MeshiMachine` in its cluster's: a `Machine`'s
  reference to it names no namespace
  ([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/common_types.go#L375-L401)).
  May a machine claim a host in another namespace, and who allows it?
- **`clusterctl move`.** It moves a cluster's `MeshiMachine`s but not
  the hosts they hold, nor the accounts. Refuse the move for clusters
  on meshi hosts, or let the new management cluster claim the hosts
  again by provider ID ([Cluster API](cluster-api.md#what-you-need))?
- **Kubernetes for kubeadm**: containerd, kubelet and kubeadm in ump's
  images, one image per Kubernetes minor version, or installed by the
  cluster template at the first boot?
- **OS profiles of your own**: where you keep them for meshi, in a
  ConfigMap, inline in the machine template, or in a kind of their
  own.
- **Bootstrap data that does not stay on the disk**, served once per
  machine from a short-lived address, once Talos and cloud-init have
  been shown to fetch it that way.
- **Versions**: ship the Talos combinations on the release candidates
  of Talos's providers or wait for their final releases, and which of
  Kamaji's edge releases the templates pin.
- **The certificate signer** for Talos workers under Kamaji:
  talos-csr-signer or kamaji-trustd. The template is meant to ship one
  only after a review of its code.
- **Upstream**: propose `MeshiCluster` to Kamaji's provider, so that it
  needs no alpha feature gate, or stay on the gate.
- **A helper for Talos workers under Kamaji**, in meshi or upstream,
  that builds their configuration and runs the signer, if the template
  and the documented steps prove too much to do by hand; whether
  Talos's bootstrap provider can generate that configuration from
  Talos secrets made with Kamaji's CA; and whether such a cluster can
  be applied in one step
  ([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).
- **Omni.** Omni, which Sidero Labs points Talos users to, connects
  machines through infrastructure providers of its own; its static
  providers manage servers you own and create none
  ([Omni](https://github.com/siderolabs/docs/blob/eb7bcd9146a1c1c295047b8cb8ce3626236d35bd/public/omni/infrastructure-and-extensions/infrastructure-providers.mdx#L21-L55)),
  as meshi does. Is an Omni provider backed by meshi and ump worth a
  look, as a way to Talos besides Cluster API?
- **Hetzner's networks**: which endpoints, which ways of giving
  Kamaji's control planes an address the hosts reach, and which
  private network between Robot and Cloud hosts work; and whether
  Talos reads its bootstrap data from a disk partition on real
  servers. All of it is to be tested.

What you can do now to be ready: label your hosts the way you will
want to select them, put the servers that must never become cluster
machines in maintenance ([hosts](hosts.md)), and, until claims across
namespaces are decided, keep each account in the namespace where its
hosts' clusters will live. [Cluster API](cluster-api.md) sets up the
management cluster today and sketches the step 2 flow and objects,
for kubeadm and for Kamaji with Talos workers.

## Step 3: more providers

Planned. ump supports more ISPs than meshi does, and meshi's sync
worker, operations and API are not specific to Hetzner. Each provider
comes into meshi with its type in meshi's list of supported types, a
fake of its API for the tests, and its page in [ISP
accounts](accounts.md):

| Provider | ump type | What it is |
|---|---|---|
| OVHcloud | `ovh` | dedicated servers, VPS and Public Cloud instances |
| DigitalOcean | `digitalocean` | droplets |
| Linode (Akamai Cloud Computing) | `linode` | instances |
| Vultr | `vultr` | instances and bare metal |
| PXE | `pxe` | machines that boot over the network from ump's PXE server: your own hardware, or servers on an ISP's private network |

The inventory comes first for each; provisioning follows wherever ump
can install the provider's servers. The providers differ in what they
allow: DigitalOcean has no rescue system ump can use, so an
installation needs SSH access to the droplet beforehand, and a Vultr
server that does not let ump in is first reinstalled by Vultr with
ump's key. PXE machines have no power control in ump yet
(Wake-on-LAN, Redfish and IPMI are on [ump's
roadmap](https://github.com/ofzhur/ump/blob/main/docs/roadmap.md)), so
meshi cannot switch them either until ump can.
ump's [ISP pages](https://github.com/ofzhur/ump/blob/main/docs/isps.md)
say what each provider can do.

## Later

Ideas beyond step 3, in no particular order. Each needs a design before
it is planned.

- **Hardware requirements in selectors.** "At least 16 cores, 64Gi of
  memory and two NVMe disks" in a machine template. Label selectors
  match strings only, so this needs fields of its own that compare
  against the hosts' hardware facts.
- **Cost reporting.** Every host's price is in its status, and the UI
  sums them per month today. Reports over time, per cluster, per
  account or per label, need a history that the custom resources do
  not keep.
- **Multi-tenancy.** Roles per namespace exist: a person sees and
  changes only the namespaces their bindings name. What is left: pools
  of hosts per team or tenant across namespaces, and Vault enforcing
  the namespace boundary as well (phase 3 above). The shared tokens
  still see the whole inventory ([security](security.md)).
- **Passkeys and WebAuthn** for local users, next to TOTP.
- **Personal API tokens** for automation, so that scripts act as a
  person or a named service with their own roles, instead of the shared
  tokens or a proxy.
- **SCIM provisioning**, and group lookups through Microsoft Graph or
  the Google Directory API, so that users and groups follow the
  identity provider between sign-ins.
- **Webhooks.** Admission webhooks, so that kubectl and GitOps get the
  checks the API makes today (deleting a claimed host, changing system
  labels, a malformed operation request); and perhaps notifications to
  other systems when a host goes `Missing` or an operation fails, which
  the API's event stream offers to clients that stay connected.
- **One inventory for several management clusters.** Proposed in
  [multi-cluster inventory](multi-cluster-inventory.md): a hub cluster
  or an inventory service with its own storage, with claims that hold
  across clusters.
- **A cloud controller manager of meshi's own**, for clusters whose
  hosts come from more than one ISP: Hetzner's accepts only its own
  provider IDs.
- **An installer of your own**, for an operating system or a bootstrap
  format meshi does not know: a script that ump runs in the rescue
  system with the bootstrap data as a file, as CAPH's custom
  provisioner does
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/04-developers/06-custom-provisioner.md)).

## See also

- [Design](design.md): how step 1 is built.
- [Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned):
  the step 2 flow, the sketches of a cluster, and the details and
  sources behind this plan.
- [Authentication](authentication.md) and [security](security.md):
  sign-in, roles, and what protects them.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for the inventory today.
- [Multi-cluster inventory](multi-cluster-inventory.md): the problem,
  the options and what steps 1 and 2 keep open.
- [ump](https://github.com/ofzhur/ump): the library meshi uses for
  every ISP, and its own roadmap.
