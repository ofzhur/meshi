<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# meshi documentation

meshi (CAPSHI) is the Cluster API infrastructure provider `meshi`, and a
web UI and an API for a fleet of servers without Cluster API. This is
the map of its documentation: what each document is for and where it
lives. Start with [getting started](getting-started.md) if you are
new, with [Cluster API](cluster-api.md) if you manage providers with
clusterctl, with [a first Talos cluster](cluster-api.md#a-first-talos-cluster) if you
want one on your servers, with [concepts](concepts.md) if you want to know how meshi
thinks.

## Using meshi

For operators who install meshi and keep its inventory.

| Document | What it covers |
|---|---|
| [Getting started](getting-started.md) | A tutorial: choose how to run meshi, install the chart, sign in to the UI, add a Hetzner Cloud account in the UI and a Hetzner Robot account with YAML, see the hosts, put one in maintenance, run a refresh and follow it, label hosts, install a system on a server, clean up. |
| [Cluster API](cluster-api.md) | A management cluster with meshi: clusterctl's configuration, `clusterctl init --infrastructure meshi`, how people sign in, accounts, preparing hosts, checking the files of a cluster, upgrading and removing, Helm instead, a build that is not released; what works today; [a first Talos cluster](cluster-api.md#a-first-talos-cluster) on servers of the inventory, step by step, from the empty management cluster to the nodes and back; which server a machine gets, when one is given back and erased; what the rest of step 2 is to add. |
| [Concepts](concepts.md) | Accounts and hosts, the sync worker and when it syncs, phases, operations and how they are requested, the requests meshi makes by itself, hardware sources and their precedence, acquisition, labels, ownership and deletion, what meshi never does by itself, what it does by itself, and when, how clusters take hosts. |
| [Installation](install.md) | The ways to run meshi and which one fits; Helm install, upgrade and uninstall; the values that matter; namespaces; exposing the UI (port-forward, Ingress, an authenticating proxy), what a load balancer or a monitor asks; production sign-in for people; upgrading, by the release that you have; clusterctl's provider configuration; meshi without Kubernetes: the deb and rpm packages with their service, Docker Compose with and without HTTPS, the binary, files, commands, backup and restore, update and going back, a new key and a lost one, sign-in, what is missing; several meshis on a PostgreSQL server. |
| [The Helm chart](helm.md) | What the chart renders and when, its flags, CRDs and tokens across upgrades, sign-in settings (`auth.yaml`, client secrets, private CAs) and what the chart refuses, the rights it gives, metrics, network policy, accounts from values, GitOps and static manifests, an index of every value. |
| [Authentication](authentication.md) | Who may sign in and what they may do: the shared tokens, sign-in sessions with `publicURL`, roles and permissions per namespace, role bindings, sessions and their limits, local users (passwords, two-factor authentication, lockout, resets), the first administrator, identity providers (Google, GitHub, Entra ID, GitLab, Okta, Keycloak, Auth0, generic OIDC) and test sign-in, auth mode `none` behind oauth2-proxy, runbooks, troubleshooting. |
| [ISP accounts](accounts.md) | Per provider: which credentials, how to create them, the Secret's keys, rate limits and sync intervals, hardware facts. Creating accounts (kubectl, the UI, the API), their settings, checking them, syncing now, pausing, rotating credentials, deleting; setting up SSH inspection, the key at the ISP and host keys; acquisition; from a new account to `Available` hosts; servers that wait in the rescue system before they are `Available`; accounts in GitOps. |
| [Hosts](hosts.md) | The inventory with kubectl, the API and the UI: columns, finding hosts by labels and selectors, maintenance, held hosts and their release, descriptions, labels, operations (what each does at Hetzner, when one is refused, `kubectl annotate`, following and cancelling them, events), reverse DNS, hardware facts, a server with a login of its own, what is on the disks and what may happen to them, installing an operating system (its steps, the two looks, how it ends, installing again), installing a system from the UI, acquisition (its checks, its states, through the ISP's rescue system, accepting a host), missing hosts, archiving and restoring hosts and their history, removing a host. |
| [OS profiles](profiles.md) | What a server becomes when its system is installed: the profiles ump publishes and which of them meshi offers, the storage they come from and a mirror of your own, profiles you write (the fields, named entries, keys, the check), what `Valid` means, whether a profile can be installed. |
| [Web UI](ui.md) | A tour: signing in (a token, or a provider or local user with two-factor authentication), the top bar and user menu, the hosts table, filters and bulk actions, the host page with installing a system, the archive, accounts, OS profiles, the administration of users, role bindings, sessions and identity providers, what each role may do per namespace, themes. |
| [Security](security.md) | What is at stake, sign-in and its threats, API tokens, roles and escalation, sessions and cookies, cross-site requests, the Host check, throttles and lockout, the keyring, the audit log, `--auth-mode none` behind a proxy, TLS, browser security headers, Kubernetes RBAC and rights in meshi's namespace, where secrets are and who reads them, the `url` setting and outbound requests, OS profiles, SSH inspection's trust model, the safety rails of operations, network exposure, known limits; without Kubernetes, the database's files and the service's rights. |
| [Troubleshooting](troubleshooting.md) | Where to look (status, events, logs, metrics), then symptoms and their causes: an account that is not Ready or not Synced, rate limits, hosts stuck Pending, left in the rescue system or Missing, archived hosts, operations that are refused or fail, an install that failed and an old system that started again, reverse DNS entries that do not show, inspections that fail, a server's own login that does not work, OS profiles that do not show or are not valid, an API or UI that does not sign in, refuses changes, is not ready or does not update live, sign-in with sessions and providers, a meshi with a database: a service that does not start, a port that is taken, commands that are refused. |

## Reference

| Document | What it covers |
|---|---|
| [REST API](api.md) | Every endpoint of the API: credentials, roles and permissions, errors, the inventory, OS profiles, the event stream, sign-in, the own session, and the access routes (users, role bindings, sessions, identity providers). The machine-readable description is served at `/api/v1/openapi.yaml` (source: `internal/apiserver/openapi.yaml`). |
| [Resource reference](reference.md) | Every field of `MeshiAccount`, `MeshiHost`, `MeshiHostDisks`, `MeshiOSProfile`, `MeshiUser`, `MeshiRoleBinding` and `MeshiSession` and of `auth.yaml`, their printer columns, selectable fields and conditions, labels and annotations, the events meshi records, the Secrets, owner references and names, the flags and commands, audit events, health checks, metrics, error codes and password rules. |
| [Helm chart values](../charts/meshi/README.md) | Every value of the chart, with its default; [the chart](helm.md#values) groups them and says where each is explained. |
| [Flags](reference.md#flags) and [commands](reference.md#commands) | The `meshi` binary's command line. |
| [Third-party notices](../THIRD_PARTY_NOTICES.md) | Material from others that meshi contains, with its licence. |

## Building meshi

For contributors.

| Document | What it covers |
|---|---|
| [Design](design.md) | Architecture: principles, objects, components, the sync worker, the host controller, inspection, OS profiles, the API server, the UI, authentication, flags, testing, conventions. |
| [Development](development.md) | Toolchain, `make` targets, the local dev stack (`make dev`: an SQLite database or a Kubernetes API server, fake Hetzner APIs and meshi on your machine), tests (unit, envtest and SQLite, UI, end to end, Helm, the packages, Docker Compose), the image and the packages, releasing. |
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
- `THIRD_PARTY_NOTICES.md`: material from others in meshi's tree, with
  its licence.
- Go doc comments: the code's own reference (`go doc`).

A change that users see changes its documentation in the same pull
request: a new field, flag, audit event, metric or error code in
`reference.md`, a new endpoint in `api.md` and `openapi.yaml`, a new
value in the chart's README and in `helm.md`. Examples use made-up
names and the documentation address ranges (192.0.2.0/24,
198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32), never real accounts,
servers, addresses or secrets.
