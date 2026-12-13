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

Planned. The aim: `clusterctl init --infrastructure meshi`, then a
Cluster API cluster whose machines are servers from the inventory.
meshi becomes an infrastructure provider in Cluster API's sense, with
the three kinds Cluster API's infrastructure provider contract asks
for (see the [Cluster API book](https://cluster-api.sigs.k8s.io/)).

- **`MeshiCluster`**: the infrastructure of one cluster. Its main field
  is the control plane endpoint, the host and port at which the
  cluster's API server is reached. With rented servers there is no
  cloud load balancer to create it from, so at first you give the
  endpoint (an address or a DNS name in front of the control plane
  hosts); whether meshi can provide one itself, and how, is open.
- **`MeshiMachineTemplate`**: what the machines of a control plane or
  a MachineDeployment get. It holds a **host selector**, a label
  selector over the hosts' labels (the system labels, the accounts'
  host labels and yours), and an **OS profile**: what ump installs on
  the server (the operating system, the disk layout), in terms of ump's
  [profiles](https://github.com/ofzhur/ump/blob/main/docs/profiles.md).
- **`MeshiMachine`**: one machine. It **claims** an `Available` host
  that matches the selector by setting the host's `spec.consumerRef`,
  with the API server's optimistic concurrency, so that two machines
  never get the same host; the host becomes `Claimed`. Hosts in
  `Maintenance`, `Pending`, `Missing` or already `Claimed` are not
  claimed. When no host matches, the machine waits and says why.
- **Installation by ump.** ump brings the claimed server into a rescue
  system and installs the operating system from there, as `ump server
  reinstall` does today; meshi follows the installation and reports
  its progress on the machine.
- **Bootstrap data.** Cluster API's bootstrap provider (kubeadm's, for
  example) writes the machine's bootstrap data, usually cloud-init,
  into a Secret. meshi hands it to the installed system for its first
  boot, and that boot joins the server to the cluster.
- **Provider ID.** Every machine gets a provider ID of the form
  `meshi://<type>/<id>`, the provider type and the server's ID at the
  provider (`meshi://hetzner-robot/2345678`). It names the server, not
  the Kubernetes object, so it stays the same when a host object is
  created again. The node registers with the same ID, which is how
  Cluster API matches the node to its machine.
- **Releasing hosts.** Deleting a machine clears the host's
  `consumerRef` and gives the host back to the inventory: `Available`
  again, or `Maintenance` if it was flagged. What a release does to the
  server first (nothing, a power-off, erasing the disks) is still to be
  decided; today the inventory never erases anything.

What you can do now to be ready: label your hosts the way you will
want to select them, and put the servers that must never become
cluster machines in maintenance ([hosts](hosts.md)).
[Cluster API](cluster-api.md) sets up the management cluster today and
sketches the step 2 flow and objects.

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

## See also

- [Design](design.md): how step 1 is built.
- [Authentication](authentication.md) and [security](security.md):
  sign-in, roles, and what protects them.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for the inventory today.
- [Multi-cluster inventory](multi-cluster-inventory.md): the problem,
  the options and what steps 1 and 2 keep open.
- [ump](https://github.com/ofzhur/ump): the library meshi uses for
  every ISP, and its own roadmap.
