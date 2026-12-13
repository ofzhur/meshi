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
meshi becomes an infrastructure provider in Cluster API's sense, with
the kinds Cluster API's infrastructure provider contract asks for (see
the [Cluster API book](https://cluster-api.sigs.k8s.io/)): it gives a
cluster its machines and their network. How the control plane runs,
and how a machine becomes a node, is the work of the control plane and
bootstrap providers ([Cluster API
concepts](https://cluster-api.sigs.k8s.io/user/concepts)), as with
the infrastructure providers for Hetzner (CAPH), AWS (CAPA) or Google
Cloud (CAPG). So step 2 is built for several of them from the start:
nothing in meshi may assume kubeadm, cloud-init or control plane
machines.

### Targets

In this order:

1. **A Kamaji control plane with Talos workers.**
   [Kamaji](https://github.com/clastix/kamaji) runs a cluster's control
   plane as pods in the management cluster, through its [Cluster API
   control plane
   provider](https://github.com/clastix/cluster-api-control-plane-provider-kamaji).
   The cluster has no control plane machines: every meshi host in it
   is a worker, runs [Talos Linux](https://github.com/siderolabs/talos)
   and gets its configuration from Talos's [bootstrap
   provider](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos).
2. **Talos control planes on meshi hosts**, with Talos's [control
   plane
   provider](https://github.com/siderolabs/cluster-api-control-plane-provider-talos)
   and its bootstrap provider.
3. **kubeadm** on Ubuntu or Debian with cloud-init: control planes on
   meshi hosts with Cluster API's kubeadm control plane provider, and
   kubeadm workers under it or under Kamaji. These are the providers a
   bare `clusterctl init` installs.

Later: RKE2, K3s, Flatcar with Ignition, and k0smotron's hosted
control planes. The [support matrix](#support-matrix) below has every
combination.

Kamaji with Talos workers comes first because it asks the most of
meshi, and neither Kamaji nor Talos supports it out of the box. Three
pieces are missing upstream:

- Kamaji's provider writes or checks the control plane endpoint only
  in the infrastructure kinds named in [its
  code](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller_cluster_patch.go#L105-L152);
  it writes it into other kinds only behind the alpha feature gate
  `DynamicInfrastructureClusterPatch`
  ([flags](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/manager/manager.yaml#L73-L74),
  [gate](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/main.go#L77-L102)),
  and its ClusterRole names only its own kinds
  ([RBAC](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/rbac/role.yaml#L52-L89)),
  so the rights on other kinds are yours to add.
- Talos's bootstrap provider generates a cluster CA of [its
  own](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L44-L108)
  unless the cluster's Talos secrets already exist, but workers under
  Kamaji must trust Kamaji's. Their configuration is built from
  Kamaji's CA and a bootstrap token instead, and handed to the
  bootstrap provider whole.
- A Talos worker's API service gets its certificate from trustd on
  the Talos control plane nodes
  ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/internal/app/machined/pkg/controllers/secrets/api.go#L355-L420)),
  and Kamaji runs none. Two small services do trustd's part beside the
  tenant control plane: the experimental
  [talos-csr-signer](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/README.md)
  of Kamaji's authors, and kamaji-trustd, which the guide for Talos
  workers in an open Kamaji [pull
  request](https://github.com/clastix/kamaji/pull/1444) uses
  ([guide](https://github.com/clastix/kamaji/blob/71434957f64606832018f7d0d90265c702913a0c/docs/content/guides/talos-workers.md)).

[Cozystack](https://github.com/cozystack/cozystack) runs Kamaji with
Talos workers on KubeVirt or Proxmox virtual machines, with a
hand-built worker configuration and talos-csr-signer
([cluster](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/templates/cluster.yaml),
[workers](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes-nodes/templates/_talosconfigtemplate.tpl));
its infrastructure kinds are among those Kamaji's provider knows.
meshi's cluster template for this combination is meant to carry the
three workarounds, and the docs to explain each one. Sidero Labs no
longer develops Talos's Cluster API providers actively; without a
support contract, support comes from the community
([README](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/README.md)).
Their versions for Cluster API's contract `v1beta2`, 0.7 of the
bootstrap provider and 0.6 of the control plane provider, are release
candidates so far
([bootstrap](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/tags),
[control plane](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/tags)).

### What meshi provides

- **`MeshiCluster`**: the infrastructure of one cluster. Its main field
  is the control plane endpoint, the host and port at which the
  cluster's API server is reached. It comes from one of three places.
  You give it: a DNS name or an address in front of the control plane
  hosts, a virtual IP that kube-vip or Talos moves between them (Talos
  can also move a Hetzner Cloud floating IP:
  [Talos](https://github.com/siderolabs/talos/blob/v1.14.8/pkg/machinery/config/types/network/hcloud_vip.go#L20-L21)),
  or a load balancer you run; which of these work between Hetzner
  servers is to be tested. The control plane provider writes it:
  Kamaji writes the address of the Service in front of the tenant
  control plane
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/tenantcontrolplane_funcs.go#L59-L90)).
  Or, later, meshi makes it, for example with a Hetzner Cloud load
  balancer through ump; whether and how is open. A `MeshiCluster`
  accepts an empty endpoint, never overwrites one somebody else wrote,
  and is ready once the endpoint is there. It does not wait for the
  `Cluster`'s endpoint: Cluster API copies the control plane
  provider's endpoint into the `Cluster` only once the control plane
  is initialized
  ([source](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/reconcilers/cluster/cluster_controller_phases.go#L318-L341)),
  and Kamaji reports its control plane initialized only after the
  cluster's infrastructure is ready
  ([source](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/controllers/kamajicontrolplane_controller.go#L248-L262)),
  so that wait would never end. A `MeshiCluster` that another system
  manages, marked with Cluster API's `cluster.x-k8s.io/managed-by`
  annotation, is left alone (the
  [contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-cluster)
  calls it a label, Cluster API's
  [code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/util/annotations/helpers.go#L38-L41)
  checks an annotation).
- **`MeshiMachineTemplate`**: what the machines of a control plane or
  a MachineDeployment get. It holds a **host selector**, a label
  selector over the hosts' labels (the system labels, the accounts'
  host labels and yours), an **OS profile**: what ump installs on the
  server (the operating system, the disk layout), in terms of ump's
  [profiles](https://github.com/ofzhur/ump/blob/main/docs/profiles.md),
  and the kind of bootstrap data the system reads where the bootstrap
  provider does not say it.
- **`MeshiMachine`**: one machine. It **claims** an `Available` host
  that matches the selector by setting the host's `spec.consumerRef`,
  with the API server's optimistic concurrency, so that two machines
  never get the same host; the host becomes `Claimed`. Hosts in
  `Maintenance`, `Pending`, `Missing` or already `Claimed` are not
  claimed. When no host matches, the machine waits and says why. As
  the [contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine)
  asks, it claims nothing before the bootstrap provider has written the
  machine's bootstrap data.
- **Installation by ump.** ump brings the claimed server into a rescue
  system and installs the operating system from there, as `ump server
  reinstall` does today; meshi follows the installation and reports
  its progress on the machine. An installation goes on where it
  stopped when meshi restarts, and its last check needs no SSH into
  the new system: Talos has no shell and is managed through its API
  only ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/README.md)).
- **Bootstrap data.** The bootstrap provider writes each machine's
  bootstrap data into a Secret: cloud-config for kubeadm, RKE2 or K3s,
  Ignition for kubeadm on Flatcar, a Talos machine configuration for
  Talos. meshi does not read or change it, and does not guess its
  kind: the Secret's `format` key says it where the provider writes
  one, the machine template where it does not (Talos's provider
  writes only the data:
  [source](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L168-L204)).
  ump writes the data next to the new system in a NoCloud seed: for
  Talos a small partition labeled `cidata`, which Talos's `nocloud`
  platform reads at the first boot
  ([nocloud](https://docs.siderolabs.com/talos/v1.14/platform-specific-installations/cloud-platforms/nocloud)
  documents a CD-ROM or USB volume with that label; Talos's
  [code](https://github.com/siderolabs/talos/blob/v1.14.8/internal/app/machined/pkg/runtime/v1alpha1/platform/internal/blockutils/blockutils.go#L31-L60)
  also matches a partition, which is to be tested on real servers),
  and for cloud-init the same label or its seed directory in the new
  system
  ([NoCloud](https://github.com/canonical/cloud-init/blob/72073b0b1d7c65a16a016f9d75d123df1425dde0/cloudinit/sources/DataSourceNoCloud.py#L27-L59)).
  Flatcar's Ignition file comes later. The data hold the cluster's
  secrets: meshi never logs them, and a later step may serve them once
  per machine from a short-lived address instead of leaving them on
  the disk, once Talos and cloud-init have been shown to fetch them
  that way.
- **OS profiles through ump.** ump installs Ubuntu, Debian and other
  systems today; its Ubuntu and Debian images come without cloud-init
  ([operating
  systems](https://github.com/ofzhur/ump/blob/main/docs/oses.md#ubuntu)).
  Step 2 needs from ump: an installation library meshi can call;
  whole-disk images for Talos, later Flatcar; the `cidata` seed;
  Ubuntu and Debian images with cloud-init for kubeadm; firewall
  profiles that open the ports a cluster needs; and a check that the
  new system is up that needs no SSH.
- **Provider ID.** Every machine gets a provider ID that names the
  server, not the Kubernetes object: the provider type and the
  server's ID at the provider. It stays the same when a host object is
  created again. The node registers with the same ID, which is how
  Cluster API matches the node to its machine. The format is still to
  be decided: `meshi://<type>/<id>` (`meshi://hetzner-robot/2345678`)
  everywhere, or Hetzner's own format on Hetzner hosts. A node's
  provider ID cannot be changed once set
  ([Kubernetes](https://github.com/kubernetes/kubernetes/blob/b63bb470f728d1215ebf2aa9c11c91ca3cdcd210/pkg/apis/core/validation/validation.go#L8235-L8239)),
  and Hetzner's cloud controller manager accepts only `hcloud://` and
  `hrobot://` ([provider
  IDs](https://github.com/hetznercloud/hcloud-cloud-controller-manager/blob/4d4cc1dd6ee98d0cc23b7ad42745e59b73da87d6/docs/explanation/provider-id.md)),
  so the format decides whether it can run in the cluster. Where no
  cloud controller manager sets a node's provider ID, meshi is meant to
  set it; whether meshi may change Nodes in the workload clusters is
  still to be decided.
- **Addresses and failure domains.** A machine reports its server's
  addresses, which Talos's control plane provider uses to reach the
  control plane hosts
  ([source](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/blob/d0a543f08d50374496c46fca6eedf702de037af3/controllers/taloscontrolplane_controller.go#L963-L1041)),
  and its location as its failure domain, so that control planes can
  spread over locations.
- **Networking.** The hosts reach the control plane endpoint; with
  Kamaji also its konnectivity port, 8132
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/concepts/konnectivity.md)),
  and for Talos workers trustd's port, 50001, where the signer answers
  ([signer](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md)).
  With Talos control planes the management cluster reaches Talos's API
  on the control plane hosts, 50000
  ([ports](https://github.com/siderolabs/talos/blob/v1.14.8/pkg/machinery/constants/constants.go#L544-L559)).
  With Kamaji the management cluster gives the tenant control planes
  an address the hosts reach: a Service of type LoadBalancer (a cloud
  load balancer, or MetalLB with addresses the hosts can reach) or node
  ports
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/types.go#L37-L38)).
  Which of these work with Hetzner's networks is to be tested, and the
  docs will say which setups were.
- **Cluster templates** for `clusterctl generate cluster --flavor`, one
  per combination, starting with Kamaji and Talos workers. The default
  template, used without `--flavor`, comes with kubeadm.
- **Releasing hosts.** Deleting a machine clears the host's
  `consumerRef` and gives the host back to the inventory: `Available`
  again, or `Maintenance` if it was flagged. What a release does to the
  server first (nothing, a power-off, erasing the disks) is still to be
  decided; today the inventory never erases anything. A released disk
  still holds the machine's bootstrap data with the cluster's secrets,
  which speaks for erasing it.

### Support matrix

**First target**: what step 2 aims at first, in the order above.
**Later**: planned after those, in no promised order. **Not
planned**: no work is planned. "Hetzner" is Hetzner Robot and Hetzner
Cloud; on both, servers are installed from the rescue system at first,
and Hetzner Cloud servers may later be rebuilt from an image with user
data instead (Hetzner's Go client can pass user data to a rebuild:
[changelog](https://github.com/hetznercloud/hcloud-go/blob/5aa96c837ce5cd8517420eb6a7430d31ebd01c51/CHANGELOG.md#L256-L266)).

| Control plane | Workers (bootstrap data) | Hetzner | ISPs of step 3 |
|---|---|---|---|
| Kamaji, hosted | Talos (Talos configuration) | first target | later |
| Talos | Talos (Talos configuration) | first target | later |
| kubeadm | kubeadm on Ubuntu or Debian (cloud-config) | first target | later |
| Kamaji, hosted | kubeadm on Ubuntu or Debian (cloud-config) | first target | later |
| kubeadm or Kamaji | kubeadm on Flatcar (Ignition) | later | later |
| RKE2 | RKE2 (cloud-config) | later | later |
| K3s | K3s (cloud-config) | later | later |
| k0smotron, hosted, or k0s | k0s (cloud-config) | later | later |
| Kamaji, hosted | RKE2 or K3s | not planned | not planned |
| MicroK8s, Canonical Kubernetes | their own | not planned | not planned |

RKE2 and K3s agents join an RKE2 or K3s server
([RKE2](https://github.com/rancher/cluster-api-provider-rke2/blob/4b2b4b42dc423fab5dbb65a02edcfd8412f3e647/pkg/rke2/config.go#L47-L48),
[K3s](https://github.com/k3s-io/cluster-api-k3s/blob/f7ea2e2f01836d83ee96aec25511d434dee9a6ca/pkg/cloudinit/worker_join.go#L26)),
which Kamaji is not. clusterctl knows most of these providers by name
(`kamaji`, `talos`, `rke2`, `k0sproject-k0smotron`, `microk8s`,
`canonical-kubernetes`, not the K3s provider above: [the
list](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/config/providers_client.go#L84-L110));
meshi installs none of them.

What you can do now to be ready: label your hosts the way you will
want to select them, and put the servers that must never become
cluster machines in maintenance ([hosts](hosts.md)).
[Cluster API](cluster-api.md) sets up the management cluster today and
sketches the step 2 flow and objects, for kubeadm and for Kamaji with
Talos workers.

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
- **Talos workers under Kamaji without hand-made glue**: a helper that
  builds their configuration and runs the certificate signer, in meshi
  or upstream, if the template and the documented steps prove too much
  to do by hand.

## See also

- [Design](design.md): how step 1 is built.
- [Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned):
  the step 2 flow and the objects of a cluster, for kubeadm and for
  Kamaji with Talos workers.
- [Authentication](authentication.md) and [security](security.md):
  sign-in, roles, and what protects them.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for the inventory today.
- [Multi-cluster inventory](multi-cluster-inventory.md): the problem,
  the options and what steps 1 and 2 keep open.
- [ump](https://github.com/ofzhur/ump): the library meshi uses for
  every ISP, and its own roadmap.
