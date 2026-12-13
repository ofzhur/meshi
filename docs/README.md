<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# meshi documentation

meshi (CAPSHI) is the Cluster API infrastructure provider `meshi`. This
is the map of its documentation: what each document is for and where
it lives. Start with [getting started](getting-started.md) if you are
new, with [Cluster API](cluster-api.md) if you manage providers with
clusterctl, with [concepts](concepts.md) if you want to know how meshi
thinks.

## Using meshi

For operators who install meshi and keep its inventory.

| Document | What it covers |
|---|---|
| [Getting started](getting-started.md) | A tutorial: install the chart, sign in to the UI, add a Hetzner Cloud account in the UI and a Hetzner Robot account with YAML, see the hosts, put one in maintenance, run a refresh and follow it, label hosts, clean up. |
| [Cluster API](cluster-api.md) | A management cluster with meshi: clusterctl's configuration, `clusterctl init --infrastructure meshi`, the API tokens, accounts, preparing hosts, upgrading and removing, Helm instead, a build that is not released; what works today, and how clusters will be made from the inventory in step 2. |
| [Concepts](concepts.md) | Accounts and hosts, the sync worker and when it syncs, phases, operations and how they are requested, the requests meshi makes by itself, hardware sources and their precedence, labels, ownership and deletion, what meshi never does by itself, what step 2 will do with hosts. |
| [Installation](install.md) | Helm install, upgrade and uninstall; the values that matter; namespaces; exposing the UI (port-forward, Ingress, an authenticating proxy); clusterctl's provider configuration. |
| [ISP accounts](accounts.md) | Per provider: which credentials, how to create them, the Secret's keys, rate limits and sync intervals, hardware facts. Creating accounts (kubectl, the UI, the API), their settings, checking them, syncing now, pausing, rotating credentials, deleting; setting up SSH inspection and host keys; accounts in GitOps. |
| [Hosts](hosts.md) | The inventory with kubectl, the API and the UI: columns, finding hosts by labels and selectors, maintenance, descriptions, labels, operations (what each does at Hetzner, when one is refused, `kubectl annotate`, following and withdrawing them, events), hardware facts, missing hosts, removing a host. |
| [Web UI](ui.md) | A tour: signing in, the hosts table, filters and bulk actions, the host page, accounts, roles, themes. |
| [Security](security.md) | API tokens and roles, `--auth-mode none` behind a proxy, TLS, browser security headers, Kubernetes RBAC, where secrets are and who reads them, the `url` setting and outbound requests, SSH inspection's trust model, the safety rails of operations, network exposure. |
| [Troubleshooting](troubleshooting.md) | Where to look (status, events, logs, metrics), then symptoms and their causes: an account that is not Ready or not Synced, rate limits, hosts stuck Pending or Missing, operations that are refused or fail, inspections that fail, an API or UI that does not sign in, refuses changes or does not update live. |

## Reference

| Document | What it covers |
|---|---|
| [REST API](api.md) | Every endpoint of the inventory API, its objects, errors and the event stream. The machine-readable description is served at `/api/v1/openapi.yaml` (source: `internal/apiserver/openapi.yaml`). |
| [Resource reference](reference.md) | Every field of `MeshiAccount` and `MeshiHost`, their printer columns and conditions, labels and annotations, the events meshi records, the Secrets accounts use, owner references and names. |
| [Helm chart values](../charts/meshi/README.md) | Every value of the chart, with its default. |
| [Flags](design.md#flags-meshi) | The `meshi` binary's command line. |

## Building meshi

For contributors.

| Document | What it covers |
|---|---|
| [Design](design.md) | Architecture: principles, objects, components, the sync worker, the host controller, inspection, the API server, the UI, testing, conventions. |
| [Development](development.md) | Toolchain, `make` targets, the local dev stack (`make dev`: a Kubernetes API server, fake Hetzner APIs and meshi on your machine), tests (unit, envtest, UI, end to end, Helm), releasing. |
| [UI development](../ui/README.md) | The web UI's stack, scripts and tests. |
| [Brand](brand.md) | Benihime, meshi's mascot; the UI's pictures and where they live, colors and theme tokens, type, voice, making new pictures. |
| [Roadmap](roadmap.md) | Step 1 (the inventory, done), step 2 (provisioning), step 3 (more providers), ideas for later. |
| [Multi-cluster inventory](multi-cluster-inventory.md) | Future feature: one inventory for several management clusters; the problem, options (a hub cluster, a service on dedicated storage), claims across clusters, what steps 1 and 2 keep open. |
| [Contributing](../CONTRIBUTING.md) | Issues, building and testing, pull requests (tests and docs with every change), file headers, commits, test data. |
| [Security policy](../SECURITY.md) | How to report a vulnerability, supported versions, what is in scope. |

## Elsewhere

- [ump](https://github.com/ofzhur/ump): the provisioner whose provider
  layer meshi uses; [its library](https://github.com/ofzhur/ump/blob/main/docs/library.md)
  documents `pkg/provider`, and [its ISP pages](https://github.com/ofzhur/ump/blob/main/docs/isps.md)
  what each provider can do.
- [Cluster API book](https://cluster-api.sigs.k8s.io/): clusterctl,
  providers, the infrastructure provider contract.

## Where documentation lives

- `README.md`: what meshi is, a quick start, this map in short.
- `docs/*.md`: everything else, one topic per file, flat. Pictures in
  `docs/images/` (screenshots of the UI are taken from the local dev
  stack, never from a real account).
- `charts/meshi/README.md`: the chart's values, next to the chart.
- `ui/README.md`: working on the UI, next to its code.
- `internal/apiserver/openapi.yaml`: the API's machine-readable
  description; [api.md](api.md) is its readable form and the two change
  together.
- Go doc comments: the code's own reference (`go doc`).

A change that users see changes its documentation in the same pull
request: a new field in `reference.md`, a new endpoint in `api.md` and
`openapi.yaml`, a new value in the chart's README, a new flag in
`design.md`. Examples use made-up names and the documentation address
ranges (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32),
never real accounts, servers or addresses.
