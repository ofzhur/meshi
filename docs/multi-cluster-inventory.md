<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Future: one inventory for several management clusters

> **Status: proposed, not planned for a release.** This note records the
> idea and its consequences so that the inventory (step 1) and
> provisioning (step 2) keep the door open. Dedicated storage is decided
> when this feature is.

## Today

meshi keeps its inventory in the management cluster it runs in:
`MeshiAccount` and `MeshiHost` are custom resources there, the sync
worker lists each account's servers into them, and the API and the UI
are a view of them ([design](design.md)). One management cluster, one
inventory.

## The problem

Customers with several management clusters (per region, per
environment, per tenant) would install meshi in each, and each would
add the same ISP accounts:

- **The same servers are listed several times.** Every installation
  syncs every account on its own, which multiplies the requests to the
  ISP. Hetzner Robot allows 200 requests an hour per account: three
  installations syncing 30 servers every 15 minutes need about 370.
- **Two clusters can claim the same server.** A claim (step 2's
  `consumerRef`) only protects a host within its own cluster; nothing
  stops another management cluster from installing over a server that
  is in use.
- **There is no fleet view.** Each UI shows its own copy: no single
  place answers "which servers do we have, which are free, what do they
  cost".
- **The inventory dies with its cluster.** Labels, maintenance flags,
  descriptions, inspected hardware and the knowledge of who uses which
  server are lost with the management cluster, which in Cluster API is
  meant to be replaceable.

## Goals

1. One source of truth for a fleet's hosts, their facts and their
   claims, shared by any number of management clusters.
2. A host is claimed by at most one cluster at a time, across all
   clusters, with a claim that can be proven and fenced.
3. Each ISP account is synced once, by one worker, within its rate
   limits.
4. A management cluster sees and claims only the hosts it is allowed
   to (pools by label, per cluster or tenant), and keeps operating the
   hosts it holds when the inventory is briefly unreachable.
5. The inventory outlives management clusters: a cluster can be
   rebuilt and take its claims back.
6. One UI and one API for the whole fleet, with an operator's view per
   cluster.

Non-goals: replacing Cluster API's own objects; moving machines between
management clusters (clusterctl move stays as it is).

## Options

### A. A hub cluster

One Kubernetes cluster holds the inventory (today's `MeshiAccount` and
`MeshiHost` objects, today's sync worker, API and UI). Each management
cluster's meshi runs only the provisioning controllers and reaches the
hub with a kubeconfig or the inventory API to claim and release hosts.

- For: no new storage; everything built in step 1 carries over;
  claims use the hub's optimistic concurrency.
- Against: every management cluster needs credentials to the hub; the
  hub's availability bounds provisioning; Kubernetes is a poor place
  for history (sync results, power events, prices over time) and for
  queries across thousands of hosts.

### B. An inventory service with dedicated storage

The inventory becomes a service of its own: the sync worker, the
operations, the API and the UI over a database (PostgreSQL; SQLite for
a single small installation). Management clusters' meshi talk to it
over the inventory API and keep local `MeshiHost` objects only for the
hosts they hold, mirrored from the service, because Cluster API's
controllers reconcile local objects.

- For: transactions for claims; history and reporting (what a server
  did and cost over time); fleet-wide queries; no Kubernetes needed to
  run the inventory; a natural place for multi-tenancy.
- Against: a database to run, back up and upgrade; a second deployment
  shape besides the Helm chart's single binary; the mirror between the
  service and each cluster is new code to get right.

### C. Federation between installations

Every management cluster keeps its own inventory and they agree on
claims among themselves. Rejected: a distributed claim protocol between
peers is much harder than either option above and still leaves no
single view.

## Direction

Start from what exists, keep the boundary clean, decide the storage
when the first customer needs this:

1. Today and step 2: CRDs in the management cluster, as now.
2. First multi-cluster installations: option A (a hub), which needs no
   new storage and proves the claim protocol.
3. When history, reporting or scale matter: option B, the same API and
   UI over PostgreSQL, importing the hub's objects.

## Claims across clusters

Whichever option, a claim is a lease, not a flag:

- **Holder:** the management cluster's ID (for example the UID of its
  `kube-system` namespace, recorded when meshi is installed) and the
  claiming object (the `MeshiMachine`'s namespace, name and UID).
- **Fencing token:** a number that grows with every claim of the host;
  provisioning presents it, so a stale holder cannot act after the
  host was claimed again.
- **Renewal:** the holder renews the lease while it holds the host;
  an expired lease does not free the host by itself (a server that may
  still run a node is never handed out silently) but marks it for an
  operator to release.
- **Release:** the holder orders the server back. What the cluster left on its
  disks is erased first, by default, and the claim ends after that; the
  erasing can be turned off. The host controller does this today, for whoever
  claimed the host ([giving a claimed host
  back](hosts.md#giving-a-claimed-host-back)); that deleting a machine orders it
  is not built yet ([releasing hosts](roadmap.md#what-meshi-provides)).

## What steps 1 and 2 keep open now

- The UI talks only to the inventory API ([api.md](api.md)), never to
  Kubernetes directly. The API is the contract that survives a move to
  other storage.
- ISP access stays behind `internal/ispclient` and ump; the sync
  worker and the operations do not depend on where hosts are stored
  beyond writing them through the Kubernetes client, which a store
  interface can replace.
- A host's identity is its provider type and its server ID at the
  provider, not its Kubernetes object name nor the account meshi
  reaches it through; the provider ID of a cluster's node is that identity:
  `meshi://<type>/<server-id>`, such as `meshi://hetzner-robot/2345678`
  ([provider IDs](cluster-api.md#provider-ids)).
- Step 2 claims and releases hosts through one place in the code (a
  claim function over `consumerRef`), so a hub or a service can take
  it over.
- Every installation can tell its cluster ID, so claims can name it.

## Open questions

- Tenancy: are clusters tenants, or do tenants own several clusters?
  Who may see which accounts and pools?
- Authentication between management clusters and the inventory:
  mutual TLS, OIDC workload identity, or tokens per cluster.
- Where the UI lives when the inventory is a service, and whether a
  management cluster's meshi still serves a local UI.
- Migration: importing the `MeshiHost` objects of several
  installations into one inventory, merging labels and resolving
  duplicate claims.
- High availability and backup of the store, and the mirror's
  behaviour while the inventory is unreachable.
