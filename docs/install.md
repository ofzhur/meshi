<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Installation

meshi runs in a Kubernetes cluster, or without one on a database of its
own. First the choice:

| You have | Take | You get | You do without |
|---|---|---|---|
| a Kubernetes cluster, 1.31 or later | [Helm](#install-with-helm), or [clusterctl](#clusterctl) in a Cluster API management cluster | `kubectl`, GitOps and Kubernetes' own rights for all that meshi keeps; several replicas; Cluster API in [step 2](roadmap.md#step-2-provisioning) | nothing, but the cluster is yours to run |
| one Linux machine | [the package](#with-a-package), deb or rpm | one program, one file with everything in it, and a service | `kubectl`, GitOps, Cluster API, a second replica |
| several Linux machines, and a PostgreSQL server | [the package with PostgreSQL](#with-postgresql) | several meshis on one database: when one fails, the others go on | `kubectl`, GitOps, Cluster API |
| Docker | [Docker Compose](#with-docker-compose) | one container and one volume with everything in it; HTTPS with a second file | `kubectl`, GitOps, Cluster API, a second replica |
| a laptop, to look at it | [the binary](#with-the-binary), or [`make dev`](development.md#the-local-dev-stack) with made-up servers | meshi in a terminal, gone when you delete its directory | the same, and a service that starts it |

It is the same meshi every way, with the same inventory, UI and API, and
it does the same to your servers.

- **A fleet to see and operate, without Cluster API**: the package or
  Docker Compose is the simpler choice, as there is no cluster to run for
  it. With a cluster at hand, or with the wish to keep accounts in git,
  take Helm: meshi needs nothing of Cluster API there, neither its
  controllers nor its CRDs nor cert-manager.
- **Servers for Cluster API**: the management cluster, with clusterctl or
  with Helm. [Clusters on meshi's hosts](cluster-api.md#7-clusters-on-your-servers)
  need Kubernetes.
- **Changing later**: nothing moves a meshi from a database into
  Kubernetes yet, or back
  ([roadmap](roadmap.md#soon-a-database-instead-of-kubernetes)). Who
  changes adds the accounts again; the labels, notes, prices and the
  history of the hosts, and the users, stay behind.

> **What is in a release.** The packages, the files for Docker Compose and
> the binaries are in the
> [releases](https://github.com/ofzhur/meshi/releases) from v0.1.0-rc.2
> on; v0.1.0-rc.1 runs on Kubernetes only. All are pre-releases, which
> Helm takes only by their version: add `--version 0.1.0-rc.7`, the newest, to the
> `helm` commands that name the chart `oci://ghcr.io/ofzhur/charts/meshi`.
>
> **v0.1.0-rc.7 on Hetzner Robot.** These were tried on servers of Hetzner Cloud, but on
> none of Hetzner Robot yet: servers that
> [wait in the rescue system](hosts.md#a-server-that-waits-in-the-rescue-system), [new
> servers](accounts.md#new-servers-by-themselves) that meshi moves there by itself, the [clean
> shutdown](hosts.md#the-old-system-shuts-down-first) before a move, installs, those
> that [keep the data](hosts.md#keeping-the-data) and those of [Talos](hosts.md#talos)
> among them, and the [account's key at the
> ISP](accounts.md#the-key-at-the-isp). Begin with a server that nobody needs, and
> have a backup of the data that is to stay. Several meshis [with
> PostgreSQL](#with-postgresql) ran on test machines only.

On Kubernetes, the two tools install the same objects, one Deployment
with its CRDs, RBAC and a Service. How people sign in, the chart sets up by
itself; with clusterctl you do it, once:

- **Helm**, the chart `oci://ghcr.io/ofzhur/charts/meshi` (or
  `charts/meshi` in a checkout): every option, upgrades, GitOps.
- **clusterctl**, `clusterctl init --infrastructure meshi`: rendered
  from the chart for each release, for those who manage their providers
  with clusterctl.

The sections from [Requirements](#requirements) to [Air-gapped
clusters](#air-gapped-clusters) are about Kubernetes. [Without
Kubernetes](#without-kubernetes) has the other ways.

> **This installs the inventory.** meshi keeps the inventory of
> your ISP accounts' servers and operates them (refresh, inspection,
> power, installs). It takes servers for [clusters](cluster-api.md#7-clusters-on-your-servers)
> only once you list a namespace for them, and by default none is listed.
> Installing it next to Cluster API is safe: it writes to nothing of Cluster
> API's. [Cluster API](cluster-api.md) walks through a management cluster with
> meshi, and the [roadmap](roadmap.md) has what is still to come.

The examples use the release `meshi` in the namespace `meshi-system`.
The chart's every value, with its default, is in
[its README](../charts/meshi/README.md); [the chart](helm.md) explains
what it renders and why.

## Requirements

- Kubernetes 1.31 or later, and the rights to install CRDs and RBAC
  (cluster-admin, or the namespaced rights of
  [Restricting meshi to namespaces](#restricting-meshi-to-namespaces)
  plus CRDs, which are enough for a release with shared tokens: people's
  sign-in, which a new release has, brings ClusterRoles).
- Helm 3.8 or later (OCI charts); Helm 4 works too.
- Outbound HTTPS from meshi's pod to the ISP APIs
  (`robot-ws.your-server.de`, `api.hetzner.cloud`) and to ump's storage
  (`ump.zhurko.de`, or what `ump.storage` names) for the published [OS
  profiles](profiles.md), and SSH to your servers if you use [hardware
  inspection](accounts.md) or [install](hosts.md#installing-an-operating-system)
  on them, for [Talos](hosts.md#talos) port 50000 too. Servers that are installed
  fetch from the storage themselves.
- Nodes for `linux/amd64` or `linux/arm64`.

## Install with Helm

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

A version: `--version 0.1.0`. From a checkout of the repository:

```console
$ helm install meshi charts/meshi --namespace meshi-system --create-namespace
```

With your values in a file (see [Values that matter](#values-that-matter)):

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace -f meshi-values.yaml
```

Then wait for it and check it:

```console
$ kubectl -n meshi-system rollout status deploy/meshi
$ helm test meshi -n meshi-system
```

`helm test` runs a pod that asks meshi's `/healthz` through the
Service. The notes Helm prints after the install say the same as the
next section.

## Sign in

meshi made the first administrator, `admin`, with a one-time password. Read
it, forward a port to the Service and open the UI:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and sign in as `admin`. At this first
sign-in meshi has you scan a QR code with an authenticator app and choose a
password of your own, and shows recovery codes once: keep them. The one-time
password is valid for 24 hours; after that, see [Lost bootstrap
password](authentication.md#lost-bootstrap-password). Forward to port 8080
of your machine, as above: meshi's address is `http://localhost:8080`, and
its sessions belong to it.

Then add an account: [getting started](getting-started.md) walks
through it, [ISP accounts](accounts.md) has the details per provider. Other
people get users of their own under **Administration**.

A release that Helm installs into a cluster [stays
two-factor](helm.md#how-people-sign-in) at every upgrade. In some cases a
new release has the shared token instead, and the notes after the install
say so and what to set: an Ingress without TLS, `api.allowedHosts`, a
Service that is not `ClusterIP`, accounts in meshi's own namespace, a tokens
Secret of your own, users or a role binding of an earlier release, Argo CD
and `helm template`.

### A token for scripts

A new release accepts no shared token. For a script, the
[REST API](api.md) with curl, or break-glass, turn the tokens on:

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system \
    --reuse-values --set api.auth.tokens.enabled=true
```

The chart then makes the Secret `meshi-api-tokens` with a random token for
each role: `admin` may do everything but manage users, `viewer` may only
look.

```console
$ TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
$ curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/info
```

A script that installs the chart itself sets the same value at the install,
or `api.auth.signIn: token` for the shared tokens and no people. A token
has no name and no second factor: whoever holds it is `admin`, and the audit
log says `token:admin`. [Security](security.md#api-tokens) explains rotating
tokens and turning a role off; upgrades keep whatever the Secret holds.

## Values that matter

| Value | Default | What for |
|---|---|---|
| `image.tag`, `image.digest` | the chart's appVersion | Pin the image (a digest for immutability). |
| `replicaCount` | `1` | More replicas serve the API and the UI; the controllers run in the leader only (`leaderElection.enabled`, keep it on). Add `podDisruptionBudget.enabled` with more than one. |
| `defaultNamespace` | first watched, else `default` | The namespace of meshi's accounts, hosts and OS profiles: the UI and the API put new accounts and profiles there ([below](#one-namespace-or-several)). |
| `multiNamespace` | `false` | Show namespaces in the UI even while accounts, hosts and OS profiles are in one ([below](#one-namespace-or-several)). |
| `watchNamespaces` | all | Namespaces meshi watches for accounts, hosts and OS profiles. With some, meshi's rights become Roles in them ([below](#restricting-meshi-to-namespaces)). |
| `clusters.namespaces` | none | Namespaces whose Cluster API clusters may take servers ([a listed namespace](cluster-api.md#list-a-namespace)): whoever may create machines there has free servers written over. |
| `defaultSyncInterval` | `15m` | The sync interval of accounts that set none. Hetzner Robot allows 200 requests an hour per account; a listing costs one plus one per server. |
| `maxConcurrentOperations` | `4` | Host operation steps that run at once: an operation of one step (refresh, inspect, acquire, power) is one step. |
| `acquisition.enabledForNewAccounts` | `true` | Accounts added in the UI or through the API have meshi log in to each server and check it before its host is `Available`, unless they say otherwise ([acquisition](accounts.md#acquisition)). With an SSH key they also have their servers [wait in the rescue system](accounts.md#what-a-new-account-starts-with): a host is `Available` only there, and meshi moves its server back after a restart. `false` turns both off. |
| `maxAutomaticOperationsPerAccount` | `2` | Hosts of an account meshi acquires by itself at once. |
| `ump.storage` | ump's own, `https://ump.zhurko.de/dl` | Where meshi reads the published OS profiles: a mirror of ump's storage, for example ([OS profiles](profiles.md#the-storage)). |
| `ump.rescueVersion` | the version this meshi was built with | The version of ump's rescue image an [install](hosts.md#installing-an-operating-system) loads from that storage; its installer must run detached. |
| `api.auth.signIn` | `two-factor` for a new release | How people sign in: `two-factor`, `password` or `token`. Empty, an upgrade changes nothing ([the chart](helm.md#how-people-sign-in)). Write it down for Argo CD, Flux and `helm template`. |
| `api.auth.mode` | `token` | `none` only behind an authenticating proxy ([below](#behind-an-authenticating-proxy)); the chart then wants `networkPolicy.apiFrom` or `api.auth.allowUnrestrictedNone`. |
| `api.auth.existingSecret` | | Your own Secret with the keys `admin` and `viewer`, instead of the chart's. Needed for shared tokens where the chart is rendered without the cluster (`helm template`, Argo CD). |
| `api.auth.publicURL` | the Ingress' host with TLS, else `http://localhost:8080` | meshi's address in people's browsers ([below](#production-sign-in-for-people)). In a release with shared tokens alone it is empty, and turns on sign-in sessions, identity providers and local users. |
| `api.auth.terminal.enabled` | `false` | Whoever has the role `admin` may open a shell on a server, with a second factor ([below](#terminals-on-hosts)). |
| `api.auth.tokens.enabled` | off in a new release, unless its values say themselves how people sign in | `true` accepts [shared tokens](#a-token-for-scripts), `false` turns them off. |
| `api.allowedHosts` | | Host names meshi answers besides the Service's names, `localhost`, the Ingress hosts and the host of `publicURL`; others get `421`. |
| `api.trustedProxies` | | The Ingress controller's pods (CIDRs): meshi takes the client's address from their `X-Forwarded-For`, for the throttles and the audit log. |
| `ingress.*` | off | An Ingress for the UI and the API ([below](#an-ingress)). |
| `metrics.serviceMonitor.enabled` | off | A ServiceMonitor for the Prometheus Operator; the metrics are on port 8082 either way. |
| `networkPolicy.enabled` | off | Who may reach meshi (`apiFrom`, `metricsFrom`) and, with `networkPolicy.egress.enabled`, where meshi may go. |
| `crds.install`, `crds.keep` | on, on | Install and upgrade the CRDs with the release; keep them when it is uninstalled. |
| `accounts` | none | Accounts as values, for GitOps ([the chart](helm.md#accounts-from-values)). |
| `resources`, `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`, `priorityClassName` | | Scheduling as usual. |
| `extraArgs` | | More flags, such as `--zap-log-level=debug` ([flags](reference.md#flags)). |

meshi runs as a non-root user (65532) with a read-only root file
system, no capabilities and the `RuntimeDefault` seccomp profile; the
chart's defaults pass the Pod Security Standard `restricted`.

## Exposing the UI

The UI and the API are one HTTP port (the Service's port 80, the
container's 8080). meshi serves plain HTTP; passwords, tokens, credentials
and SSH keys travel in its requests, so it is reached only through TLS:

- **port-forward**, as above: through the Kubernetes API server's TLS.
  Enough for a few operators (not in [mode
  `none`](#behind-an-authenticating-proxy)).
- **An Ingress** that terminates TLS.
- **An authenticating proxy** (single sign-on) in front.

Serve meshi at the root of a host name of its own
(`https://meshi.example.com/`), not under a path of another site.

### An Ingress

```yaml
ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: example-issuer
    # the UI's live event stream is a long-lived response
    nginx.ingress.kubernetes.io/proxy-buffering: "off"
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
  hosts:
    - host: meshi.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: meshi-tls
      hosts: [meshi.example.com]
```

A new release with these values has `https://meshi.example.com` as its
address, and people sign in there. With an upgrade of a new release that had
no Ingress the address moves there, and a port-forward no longer takes
people in. For a release that has its own `api.auth.publicURL`, change that.
Without `ingress.tls` for the host there is nowhere to send a password: a new
release has the shared tokens then, and one that is there stays at its
address; the notes say so. Where TLS ends in front of the Ingress, set
`api.auth.publicURL: https://meshi.example.com`.

Everyone who reaches the host sees the sign-in page; the role bindings, or
the tokens, decide what they may do. The
chart adds the Ingress hosts to `--allowed-hosts`; a wildcard host it
cannot add, so list the names people use in `api.allowedHosts`. Set
`api.trustedProxies` to the Ingress controller's pod range, or every
request seems to come from the controller (the notes warn). To keep
meshi's Service to the Ingress controller, add:

```yaml
networkPolicy:
  enabled: true
  apiFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: ingress-nginx
```

### A load balancer or a monitor

`GET /readyz`, on the port of the UI and the API, answers `200` with `ok`
when a meshi can serve people, and `503` with `not ready` when it cannot.
Nobody has to sign in for it, and any host name is fine:

```console
$ curl -sS https://meshi.example.com/readyz
ok
```

- **In the cluster** there is nothing to set up. The chart has Kubernetes
  ask the same on another port, and the Service leads only to pods that
  are ready.
- **A load balancer that asks the pods itself**, as those of some clouds
  do: give it the path `/readyz` and the container's port 8080, and let it
  in with `networkPolicy.apiFrom` when you use that. Each replica answers
  for itself, so one that is not ready gets nobody until it is.
- **A monitor** asks the address that people open. Behind an
  authenticating proxy, let that path through without a sign-in.

[Health checks](reference.md#health-checks) says what is behind the
answer, and what it does not say.

### Behind an authenticating proxy

`api.auth.mode: none` (`--auth-mode none`) turns token checks off:
every request is admin's, and the UI signs in by itself. Use it **only**
behind a proxy that authenticates people, such as
[oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/) with your
single sign-on, and **only** with a NetworkPolicy that lets nothing but
the proxy reach meshi; without one, every pod in the cluster can call
meshi's Service as admin:

```yaml
api:
  # The name people open: the proxy passes it on as the Host.
  allowedHosts: [meshi.example.com]
  auth:
    mode: none
networkPolicy:
  enabled: true
  apiFrom:
    - podSelector:
        matchLabels:
          app.kubernetes.io/name: oauth2-proxy
```

The chart refuses to render `mode: none` unless `networkPolicy.enabled`
is on and `networkPolicy.apiFrom` names who may reach the API port. If
something else limits who reaches meshi (a policy you manage yourself,
a service mesh), say so with `api.auth.allowUnrestrictedNone: true`.

Point the proxy's upstream at `http://meshi.meshi-system.svc.cluster.local:80/`
and your Ingress at the proxy, not at meshi (leave the chart's
`ingress.enabled` off). oauth2-proxy passes the request's `Host` on, so
`api.allowedHosts` names the Ingress's host; meshi answers any other
name with `421`. Open the UI through the proxy, not with
`kubectl port-forward`: a port-forward skips the proxy, and while it
runs every program on your machine, and any web page open in your
browser (by DNS rebinding), can act as admin. The chart's notes say the
same. Restrict the proxy to the people who may operate
servers: there is no viewer in this mode. ingress-nginx's external
authentication (`nginx.ingress.kubernetes.io/auth-url` pointing at
oauth2-proxy) works as well; then the chart's Ingress may carry those
annotations, and `apiFrom` names the Ingress controller.
[Auth mode none behind
oauth2-proxy](authentication.md#auth-mode-none-behind-oauth2-proxy)
has an oauth2-proxy example;
[Security](security.md#behind-an-authenticating-proxy) says what to
watch for (cookies, cross-site requests).

- Changes in this mode need the header `X-Meshi-CSRF: 1`. The UI sends
  it; scripts that go through the proxy add `-H 'X-Meshi-CSRF: 1'`.
- `api.auth.proxyUserHeader` names the header in which the proxy names
  the person (such as `X-Forwarded-Email`). meshi reads it only from
  `api.trustedProxies` and records the person as `proxy:<name>` in the
  audit log and in operations' `requestedBy`; it gives no role.

You can also keep token mode behind a proxy: the proxy decides who
reaches meshi, the token what they may do.

## Production: sign-in for people

In a new release `admin` makes the other users in the UI, each with a
password and an authenticator app: for a small team that is all it takes,
with [an Ingress](#an-ingress) with TLS as the address. For people to sign in
with your company's identity provider, name it in the values. Each person
signs in with their own account, role bindings give roles per namespace, and
the audit log names who did what.
[Authentication](authentication.md) has the details and the set-up of
each identity provider. In short:

1. **TLS and a host name of meshi's own**: [an Ingress](#an-ingress)
   with TLS, or a load balancer of yours. Browsers send meshi's session
   cookie over `https` only; plain `http` works only on `localhost` for
   a port-forward.
2. **`api.auth.publicURL`**, the address people open, and
   **`api.trustedProxies`**, the Ingress controller's pod range.
3. **A way to sign in**: an [identity
   provider](authentication.md#identity-providers) (Google, GitHub,
   Microsoft Entra ID, GitLab, Okta, Keycloak, Auth0 or any OpenID
   Connect provider) with its client secret in a Secret in
   `meshi-system`, or [local users](authentication.md#local-users)
   with passwords and TOTP, or both. A release that you install with
   providers in the values has local users only when `api.auth.local.enabled`
   or `api.auth.signIn: two-factor` asks for them. One that started with
   people keeps its local users when a provider comes, whatever
   `local.enabled` says ([a provider
   alone](authentication.md#a-provider-alone)).
4. **The first administrator**: a role binding in the values that
   gives a group of your provider `user-admin`, or a local bootstrap
   user ([The first administrator](authentication.md#the-first-administrator)).

For a Keycloak realm:

```console
$ kubectl -n meshi-system create secret generic meshi-idp-keycloak --from-literal=client-secret='<client secret>'
```

```yaml
ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: example-issuer
    nginx.ingress.kubernetes.io/proxy-buffering: "off"
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
  hosts:
    - host: meshi.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: meshi-tls
      hosts: [meshi.example.com]
api:
  trustedProxies: [10.244.0.0/16]
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: keycloak
        displayName: Keycloak
        keycloak:
          url: https://sso.example.com
          realm: platform
          allowedGroups: [/meshi-users]
        clientID: meshi
        clientSecretRef: {name: meshi-idp-keycloak, key: client-secret}
        maxAuthAge: 15m
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: keycloak, name: /meshi-admins}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: keycloak, name: /meshi-admins}
```

```console
$ helm upgrade --install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace -f meshi-values.yaml
```

Register the redirect URI the notes print
(`https://meshi.example.com/auth/callback/keycloak`) at the provider,
open `https://meshi.example.com` and sign in. Then:

- Give people their roles under **Administration → Role bindings**, or
  as `api.auth.roleBindings`. A person of the provider whom no binding
  names cannot sign in (`no_access`).
- `api.auth.local.bootstrap.username`, if you used it, can stay or go once
  meshi has started with it: the first administrator has role bindings of
  their own then ([what the name does
  later](authentication.md#the-first-administrator)).
- Turn off the shared tokens you no longer need. With values like these,
  which say themselves how people sign in, a new release accepts them too:
  the chart makes the Secret `meshi-api-tokens`. The viewer token goes
  first ([Turning a role off](security.md#turning-a-role-off)); both
  with `api.auth.tokens.enabled: false`. Keep the admin token for
  scripts and break-glass if you like; it never manages users or
  bindings.
- With sign-in sessions on, meshi's own namespace holds its users,
  sessions and sign-in Secrets: keep accounts in other namespaces
  (`defaultNamespace`). The chart and the API refuse new accounts
  there.

### Terminals on hosts

meshi can open a shell on a server for a person whose role is `admin`. This is
off until you turn it on. Then a host's page has the button
[Terminal](ui.md#a-terminal-on-the-server) for these people. Read [what a terminal
takes and what it is worth](security.md#the-terminal) first.

**Before you turn it on**, look that one of your user-admins has an authenticator
app, or signs in at a provider with a `maxAuthAge` of at most
`sessions.codeValidFor`. While terminals are on, nobody else changes who may sign
in and what they may do: not a local user without an app, nobody from GitHub or
Google, and nobody from another provider that has no `maxAuthAge` in `auth.yaml`
([whom that is](authentication.md#terminals-on-hosts)). If nobody is left who can,
nothing is lost: turn terminals off again, or write a role binding into the file.

**With the chart:**

```yaml
api:
  auth:
    terminal:
      enabled: true
```

It needs people who sign in, and an address: the chart refuses it without
`api.auth.publicURL` (which a new release has by itself). With an
`existingConfigMap` write it into the `auth.yaml` there, as below. The chart also
tells meshi the address of the node that it runs on, for [meshi's own
server](security.md#meshis-own-server).

**With an `auth.yaml` of your own**, on Kubernetes or without:

```yaml
terminal:
  enabled: true
```

meshi reads the file again within 10 seconds, and says in its log `terminals on
hosts are on`. In a ConfigMap that is a minute or two later, when the kubelet has
brought the file. Setting it to `false` ends the open ones too; with the chart's
value they end when the upgrade replaces the pods.

**Without Kubernetes there may be no `auth.yaml`**: a new meshi begins with people
who sign in and without that file. [Write one](#an-authyaml-of-your-own) with the
line above in it: there are the steps for the package, the binary and Docker
Compose. `admin` and everybody else go on with the same password and the
same app. With Docker, meshi does not see the addresses of its machine: if that
machine is one of meshi's hosts, add `--node-addresses=` with its address to the
flags under `command:`.

**With several meshis on [one PostgreSQL database](#with-postgresql)** each has its
own `auth.yaml` and its own flags, so do this on every machine:

- **Write the same `terminal` into each `auth.yaml`.** A balancer leads to any of
  them. Where it is off no terminal opens, and the API answers `404`. There whoever
  cannot be asked for a second factor also goes on to change who may sign in.
- **Name the machines that are hosts in meshi**, with their addresses behind
  `--node-addresses=`: each one with a meshi, the PostgreSQL server and the
  balancer. meshi sees [only the machine that it runs
  on](security.md#meshis-own-server).

**A proxy in front of meshi** has to let a WebSocket through. nginx 1.30, Caddy
2.11 and HAProxy 3.0 were tried; of the others only the documents were read:

| In front of meshi | What it needs | What it cuts |
|---|---|---|
| ingress-nginx | nothing | silence of 60 seconds. After a change of its configuration the old workers end after 240 seconds (`worker-shutdown-timeout`), and their terminals probably with them. It gets no releases and no fixes since March 2026 |
| nginx | the headers of a WebSocket, below | silence of 60 seconds (`proxy_read_timeout`). A new configuration cuts nothing, unless `worker_shutdown_timeout` is set |
| Caddy | nothing | all WebSockets when its configuration is loaded again, unless `stream_close_delay` is set |
| HAProxy, set up as [for several machines](#one-address-for-several-machines) | nothing | silence of 60 seconds (`timeout client`, `timeout server`), and all terminals of a meshi that is [not ready](#is-meshi-ready), such as while the database is away for more than some seconds. A new configuration cuts nothing, unless `hard-stop-after` is set. But the terminals that are open then stay with the old process, which asks `/readyz` no more: when the database is away, they end after one to two minutes, as without a balancer |
| Traefik | nothing | its documents name no limit for WebSockets |
| Envoy Gateway | nothing, but a route with `requestBuffer` in the mode `BufferAndLimit` passes none | silence of 5 minutes |
| Another one with the Gateway API | | without `timeouts.request` on the route it may cut after a time of its own: set `0s` when terminals end after a fixed time |

Silence is no trouble: meshi gives a sign of life every 25 seconds. For nginx:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;
}
```

with this beside the `server` block:

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
```

[No terminal opens](troubleshooting.md#no-terminal-opens) says how to look whether
the proxy is the reason.

**On the servers** nothing changes. A terminal logs in as meshi's inspections do. A
key that may only run commands (`restrict` in `authorized_keys`) opens none:
`restrict,pty` lets it. `restrict` alone is a way to have inspections and no
terminal on a server.

## One namespace or several

meshi keeps its accounts, hosts and OS profiles in one namespace unless
you want more: `defaultNamespace`, `default` unless you set it. The UI
and the API put new accounts and OS profiles there, and a host is in its
account's namespace. While everything is in that one namespace, the UI
leaves namespaces out: no namespace switcher, no namespace field when
you add an account or a profile, no namespace next to their names and
the hosts'. Host addresses keep it (`/hosts/<namespace>/<name>`).

The UI shows namespaces once you want several:

- with `multiNamespace: true` (the flag `--multi-namespace`), from the
  start;
- when `watchNamespaces` names more than one namespace;
- as soon as accounts, hosts or OS profiles are in more than one
  namespace, for example after you created an account in another
  namespace with kubectl. meshi logs it once when it notices, naming the
  namespaces.

meshi decides this for each person: what counts are the namespaces
whose accounts, hosts or OS profiles they may read, so that nobody
learns of namespaces they may not read. Being allowed to read a namespace with
nothing in it does not count. `GET /api/v1/info` says what it decided
(`multiNamespace`).

This is presentation only. It changes no permission, and the API
takes the namespace of every request as before. With one namespace,
a role binding made in the UI is for every namespace (`["*"]`), which
also covers namespaces added later
([authentication](authentication.md#bindings-when-meshi-has-one-namespace)).

## Restricting meshi to namespaces

By default meshi watches every namespace and its rights are granted
cluster-wide. To keep accounts in a few namespaces:

```yaml
watchNamespaces: [infra, team-a]
defaultNamespace: infra
```

The chart then grants meshi's rules with a Role and RoleBinding in each
of them instead of a ClusterRole (`rbac.scope: auto`; `cluster` keeps
the ClusterRole, `namespaced` insists on Roles). The namespaces must
exist before the install. Leader election's Lease and events stay in
`meshi-system`. `defaultNamespace` and every account from values must
be among `watchNamespaces`; the chart refuses values that are not.
The namespaces of clusters (`clusters.namespaces`) are not among them, and
get a Role of their own; they, too, must exist. Before you delete one, first
[delete the `Cluster`s in it](cluster-api.md#list-a-namespace) and wait until they
are gone, as the Role goes with the namespace, and then meshi can give no
server back. Then take it off the list, as the next upgrade has nowhere to put its
Role.

People's sign-in adds three ClusterRoles, with which you let people manage
meshi's users with kubectl ([Rights](helm.md#rights)), and to know whether a
release is new the chart reads the ClusterRole `cluster-admin`. Whoever
installs with rights for these namespaces, `meshi-system` and the CRDs only
sets `api.auth.signIn: token`: without it Helm ends with an error and makes
nothing. An upgrade needs no more rights than before.

The hardened variant of one namespace watches only that one:

```yaml
defaultNamespace: infra
watchNamespaces: [infra]
```

The chart then grants meshi's rules for accounts, hosts, OS profiles
and Secrets with a Role in `infra` alone, so meshi cannot read or change
them anywhere else. With sign-in sessions it also keeps
its own Secrets (the keyring, local users' credentials) in its release
namespace. The UI shows no namespaces, and an account created in
another namespace with kubectl is not served.

## Upgrade

An upgrade changes nothing about how people sign in, whatever the release
is: shared tokens, local users, providers, an `auth.yaml` of your own
([below](#shared-tokens-and-people-after-an-upgrade)).

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system --reuse-values
```

or with your values file instead of `--reuse-values`. An upgrade:

- updates the CRDs (they are templates of the chart, not in `crds/`,
  which Helm would never update);
- keeps the API tokens as the Secret holds them (rotated tokens and
  roles turned off included);
- restarts meshi; the API is back as soon as the new pod is ready. A
  refresh, inspection, acquisition, power on or power off, or reverse
  DNS change that was running when the leader stopped runs again; a
  reboot or reset is not sent twice: it ends Failed with `interrupted:
  ...`, and you ask again if it is still needed
  ([operations](hosts.md#operations)).

Read the release notes for changes to values. `helm rollback` returns to
an earlier release, CRDs included; meshi's objects stay, except fields
the older CRDs lack, which go at a host's next write ([CRDs and new
fields](#crds-and-new-fields)).

Kubernetes keeps meshi's objects, so nothing makes a copy of them before
an upgrade, and nothing keeps an older release from writing them. That is
different [without Kubernetes](#update-and-go-back). To be able to go back
to the state from before, make a backup of the cluster, as of its etcd,
before you upgrade.

**What else changes depends on the release that you have.** Find it here, read
that part, and then the ones after it:

| You have | Begin with |
|---|---|
| v0.1.0-rc.1 | [v0.1.0-rc.1](#upgrading-from-v010-rc1) |
| v0.1.0-rc.2 | [v0.1.0-rc.2 or older](#upgrading-from-v010-rc2-or-older) |
| v0.1.0-rc.3 or v0.1.0-rc.4 | [v0.1.0-rc.4 or older](#upgrading-from-v010-rc4-or-older) |
| v0.1.0-rc.5 | [v0.1.0-rc.5 or older](#upgrading-from-v010-rc5-or-older) |
| v0.1.0-rc.6 | [v0.1.0-rc.6 or older](#upgrading-from-v010-rc6-or-older) |
| v0.1.0-rc.7 | [v0.1.0-rc.7 or older](#upgrading-from-v010-rc7-or-older) |

They hold without Kubernetes too, where [the update itself](#update-and-go-back) goes
another way. [CRDs and new fields](#crds-and-new-fields) is for whoever upgrades the CRDs
or the rights by hand, and says what to do before a `helm rollback`.

### Upgrading from v0.1.0-rc.1

**[Reverse DNS](hosts.md#reverse-dns).** The hosts that exist show their
reverse DNS after their next refresh; until then the host page says `PTR not
read yet`. Refresh them from the Hosts page (select, **Refresh**). On a
Hetzner Robot account each refresh costs about 3 of the 200 requests an hour
([accounts](accounts.md#rate-limit-and-sync-interval)): refresh a large
account in batches.

**[Acquisition](accounts.md#acquisition).** The accounts that exist have it
off, and their hosts stay as they are, until somebody turns it on. Accounts added in the UI or through the API
after the upgrade have it on; scripts that add accounts and want their
hosts `Available` at once send `"acquisition": {"enabled": false}`, or
set `acquisition.enabledForNewAccounts: false`.

**[Held hosts](hosts.md#held-hosts-and-release).** No host is held until somebody
leaves its server alone. Do that for the servers that are in use. The
roles `operator` and `admin` have one more permission, `hosts.install`,
which releases held hosts
([roles](authentication.md#roles-and-permissions)).

### Upgrading from v0.1.0-rc.2 or older

**[Decisions about the disks](hosts.md#what-happens-to-a-servers-disks).** The hosts
that are there keep their phase, whatever is on their disks; the UI says `decide about
its disks` beside those with something on them. Where an account has acquisition on, a
host that is acquired after the upgrade, and has something on its disks, is `Pending`
until a person decides what may happen to it.

**[OS installs](hosts.md#installing-an-operating-system).** meshi can install a server
now, which erases what the decision about its disks lists. It does so only when somebody
asks for it. Whoever has the permission `hosts.install` may, and so all with the roles
`operator` and `admin`. Look who has them.

### Upgrading from v0.1.0-rc.4 or older

**[Servers that were there
before](concepts.md#servers-that-were-there-before) are for people.** Accounts
whose acquisition is on already go on as they did, and so do their hosts;
meshi logs in to those that wait by itself. An account that is added
after the upgrade, and one whose acquisition is turned on after it, has
its servers wait for a person: ask for `inspect` or `acquire` where
nobody did before. Its `auto` inspects them only after that.

**[Keep the data, replace the system](hosts.md#keeping-the-data).** The looks at the
servers' disks that meshi has do not say where the old system mounts its volumes.
The new choice stays grey for these hosts until meshi [looks at the
server](hosts.md#what-is-on-the-disks) again. The decisions made before
stay as they are.

**[The account's key at the ISP](accounts.md#the-key-at-the-isp).** The accounts that exist
have it off, and an upgrade changes nothing at an ISP. Turn it on with the
button on the account's card. An account added in the UI or through the
API after the upgrade has its key registered at the ISP; scripts that do
not want that send `"registerKey": false` in `inspection`.

**[Servers that wait in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system).** An account can have its
servers wait there, ready for an install:

- **Nothing restarts, and no host changes its phase.** No account that is
  there has the setting after the upgrade, and meshi sets it by itself for
  none. It logs in to no server that it left alone before, and asks the ISP
  nothing more.
- **Where a person turns it on, meshi restarts servers by itself from then on**:
  one that waits in the rescue system, restarts and runs its old system again is
  shut down and [moved
  back](hosts.md#when-a-server-that-waits-restarts), at most 3 times in 24 hours. It
  is so for no other account and for no server that was not moved to the rescue
  system before. To stop it for one server, leave that alone (`hold`); for an
  account, turn the setting off or pause the account.
- **New accounts have it**: one from the UI, unless you untick **Available means:
  waits in the rescue system, ready for an install**, and one from the API with
  acquisition and an SSH key, unless the request says otherwise. An account from
  kubectl, git or the chart's values has it only where you write it ([what a new
  account starts with](accounts.md#servers-that-wait-in-the-rescue-system)).
- **The UI shows `Available` in two forms**: green for a server that is
  ready in the rescue system, grey for any other, with `runs its own
  system` or `is off` beside it. These are the same hosts as before the
  upgrade.
- **The UI asks once for each account that has hosts** what `Available` is
  to mean there. **Leave it as it is** ends the question and changes
  nothing. Only people who may change the account are asked.
- **Scripts that add accounts through the API** and want `Available` to mean what
  it did send `"rescue": {"required": false}` in `acquisition`. Without that the
  hosts of such an account are `Pending` until somebody makes their servers ready;
  on Hetzner Cloud also until the account has `trustFirstHostKey`, which the answer
  says (`acquisition.rescue.problem`). A `PATCH` that sends `"acquisition":
  {"enabled": ...}` alone does not touch the setting. The account in the API's answers always has `acquisition`
  now, also where it was `null`.
- **An `acquire-rescue` may wait for its turn** now, in every account: at
  most three servers of one are moved at a time, on Hetzner Robot only so
  many in an hour ([one move after
  another](hosts.md#one-move-after-another)). A script that asks for many
  has them done one after the other. Where an account's syncs use up Robot's
  limit, [none starts](accounts.md#how-many-moves-an-hour) until its
  `syncInterval` is longer.
- **An `acquire-rescue` has the server's old system shut down first** now, in
  every account. v0.1.0-rc.4 reset the server at once. An operation that went
  through before may fail for that: a system that does not shut down within 15
  minutes runs on, and is not reset. A script that wants the reset all the same
  sends `"hard": "true"` in `params`. A server of which Robot does not say whether
  it is on is refused at once without that. Nobody has to ask for the reset where
  the disks may be erased, or nothing is there to shut down ([when the server does
  not shut down](hosts.md#when-the-server-does-not-shut-down)).
- **Hetzner Cloud accounts** with `passwordToNewHostKey` go on as they are.
  New ones that only need the rescue system use
  [`trustFirstHostKey`](accounts.md#a-rescue-systems-first-host-key),
  which sends no password anywhere.
- While the upgrade runs, the older meshi may still answer a request. It
  refuses the setting (`400`), and nothing is changed: send it again.

### Upgrading from v0.1.0-rc.5 or older

**[New servers](accounts.md#new-servers-by-themselves).** meshi can move an account's new
servers into the rescue system by itself now:

- **Nothing happens by itself after the upgrade that did not before.** No account that is
  there has the setting, and meshi turns it on for none. An account that the API, git, the
  chart or kubectl makes has it only where it is written there. Only the UI's dialog for a
  new account has the box ticked, for people who may install.
- **Where a person turns it on**, the servers that are there at that moment are not new, and
  never will be. A server that comes later, takes the account's key and holds nothing but
  a fresh system is restarted into the rescue system. So order no server with that key that
  meshi is not to have. To every other server that comes to such an account meshi logs in
  only when somebody asks for it.
- **Scripts** that read hosts may find `New` in `acquisition.arrival` now, the decision of
  the account's rule with the source `Policy`, and operations with the reason `new server`.

**[Local users](authentication.md#local-users)**, where there are any:

- **Everybody who can sign in goes on doing so**, with the password and the app they
  have. Shared tokens and identity providers are as they were.
- **The first administrator** that meshi made for `local.bootstrap.username` gets role
  bindings of their own at the first start, and the name in the settings does nothing
  after that. Do not change or remove the name in the same step as the upgrade: it has to
  be there once ([an administrator that an older meshi
  made](authentication.md#an-administrator-that-an-older-meshi-made)).
- **With an `http` publicURL**, as with a port-forward, local users sign in once more, and
  a page that is open has to be loaded again ([sign-in over
  http](authentication.md#sign-in-over-http)). While old and new replicas run side by
  side, a sign-in at an old one is asked for again at a new one. With `https` nothing
  changes.
- **Sessions of local users that began without a second factor** end where
  `local.mfa.required` is on, as it is unless you turned it off. The next sign-in sets up
  the app. So it is only where the setting was turned on after they signed in.
- **A user-admin with an app is asked for a code again** before they give a role, make,
  enable or reactivate a user, reset somebody's password or app, or delete a disabled or
  inactive person of an identity provider, when the last code is older than 15 minutes; one
  of an identity provider with `maxAuthAge` signs in there again
  ([asking again](authentication.md#asking-again-for-the-second-factor)). Who has no app,
  and people of GitHub and Google, go on as they did. A page that was open during the
  update has to be loaded again before it can ask. Where `maxAuthAge` is longer than 15
  minutes, the provider may answer without asking; meshi's log says so (`WARNING: the
  maxAuthAge of an identity provider is longer than sessions.codeValidFor`). Write `15m`.
- **Scripts that sign in as a local user** and make one of these changes with the
  session's cookie send the `ticket` of the sign-in's answer in `X-Meshi-Factor`, or get
  `403 second_factor_required` ([API](api.md#a-second-factor-again)). With an `http`
  publicURL every request with the cookie also sends the `X-Meshi-Page` of the sign-in's
  answer back, or gets `401 page_value_required` ([API](api.md#credentials)). Nothing
  changes for scripts with a shared token.
- **Scripts** that call `POST /api/v1/users/{name}/mfa-reset` get `200` with a temporary
  password now, and `204` no more: the old password ends with the second factor.
- **`auth.yaml` has a new setting**, `sessions.codeValidFor`, and the chart writes it. The
  replicas of the older release refuse such a file (`auth.config.rejected` in the audit
  log) and go on with the one they have until the upgrade has replaced them.

**Without Kubernetes** the copy that meshi makes of the database has a name that begins with
`meshi.db.for-v0.1.0-rc.5-` after an update from that release. The package has a new
`/etc/meshi/meshi.env`, for which apt asks when you have changed yours, and stops in a script
([update and go back](#update-and-go-back)).

**To go back to v0.1.0-rc.5:**

- **On Kubernetes**, do the three steps of *New servers and `helm rollback`*
  [below](#crds-and-new-fields) first. That release does not know a new server:
  one that waits in the rescue system would stay `Available` there, as if a person had
  decided that its disks may be erased. `helm rollback` then puts the older chart's
  `auth.yaml` back too. The older image alone, with the newer chart's file, refuses that
  file. The older chart does not know `api.auth.signIn` ([shared tokens and
  people](#shared-tokens-and-people-after-an-upgrade)).
- **Without Kubernetes** you go back to the copy of the database ([update and go
  back](#update-and-go-back)): a server that came since is listed again, and a person
  decides about it. Take `--sign-in` out of the settings, which that release does not know.
- **With an `auth.yaml` of your own** that has `sessions.codeValidFor`, take that out, or the
  older release refuses the file and lets nobody sign in but with a shared token.
- **The first administrator** has both roles again there as long as `local.bootstrap` names
  them, also when somebody has taken one away since. Then remove `local.bootstrap` before you
  go back. For the same reason only somebody who holds both roles can reset this user while the
  name is there. The new role bindings count there as those of everybody else.

### Upgrading from v0.1.0-rc.6 or older

**[Talos](hosts.md#talos)** is one of the systems that meshi installs now, when somebody
who may install asks for it. meshi has to reach port 50000 of these servers: the chart's
[network policy](helm.md#network-policy) lets it, and a policy or a firewall of your own
has to. A [storage of your own](profiles.md#the-storage) needs Talos for it, and the
installer of ump v0.14.0 or newer.

**[Terminals on hosts](#terminals-on-hosts) are off**, and the upgrade changes nothing
about how people work. The role `admin` has one permission more, `hosts.shell`, which
does nothing until you turn terminals on.

**Disks that looked empty before an install wrote to them** count as [not looked
at](hosts.md#the-condition-disksfree) now. An older meshi went on to say `its disks look
empty` when the install broke off, or when nobody could look at the disks after it.

- **Where meshi had acquired such a host, it goes from `Available` to `Pending`** with the
  first start, also when it was released with its disks free. The reason is `an install
  wrote to its disks since meshi last looked at them`.
- [Look at the server again](hosts.md#looking-again-and-through-the-rescue-system), or
  [decide without a look](hosts.md#deciding-without-a-look). Until then the API answers
  `409` to an install without a decision, to a decision made from the old look, and to a
  release with `disks=free`.

**An OS profile of your own is one YAML document** ([limits](profiles.md#limits)). One with
a second document behind it becomes `Invalid`, and nothing is installed with it. meshi never
read that text, but everybody who may see profiles sees it. So remove it, and change the
passwords and keys that are in it. A `---` alone at the end has to go too.

**Servers whose install was refused before the upgrade** stay as they are. When meshi
had installed the system that runs there, its inspections may go on to fail, as meshi logs
in as the account says. Give such a server [a login of its
own](hosts.md#a-server-with-a-login-of-its-own), with the user `ump` or the administrator of
your own profile, port 22 and the account's key. Or install it again. After an install that
is refused from now on, meshi logs in as it did before it.

**`auth.yaml` has a new setting**, `terminal`. An upgrade with a values file writes it into
the chart's. The replicas of the older release refuse such a file (`auth.config.rejected` in
the audit log) and go on with the one they have until the upgrade has replaced them.

**A service that you set up from an archive** needs the new `meshi.service` besides the
program ([as a service on another Linux](#with-the-binary)). The older unit does not let
meshi read the addresses of its machine. Once terminals are on, meshi then takes every server
for [its own](security.md#meshis-own-server), and only who is `admin` in all namespaces gets a
terminal. The packages bring the unit along.

**Without Kubernetes** the database gets a new format with the first start, and no older
release opens it any more. Where the database is a file, meshi puts a copy beside it
first, whose name begins with `meshi.db.for-v0.1.0-rc.6-` after an update from that release
([update and go back](#update-and-go-back)). With PostgreSQL there is no copy, and every
older meshi on the database ends: [make a backup, and update all of
them](#update-with-postgresql), one right after the other.

**To go back to v0.1.0-rc.6:**

- **On Kubernetes**, read *Disks that an install wrote to* and *Talos*
  [below](#crds-and-new-fields) first. `helm rollback` then puts the older chart's
  `auth.yaml` and flags back too. To install the older chart in place of that, take
  `api.auth.terminal` out of your values file, and pass the file with `--reset-values`.
- **Without Kubernetes** you go back to the [copy of the database](#update-and-go-back), or
  with PostgreSQL to [your backup](#update-with-postgresql).
- **Take out what that release does not know**, where you wrote it yourself: `terminal` in an
  `auth.yaml` of your own, or it refuses the file and lets nobody sign in but with a shared
  token; and `--node-addresses` in the flags, or it does not start.

### Upgrading from v0.1.0-rc.7 or older

**[Clusters](cluster-api.md#7-clusters-on-your-servers)** of Cluster API can take servers of the
inventory. They do so only in namespaces that you list, and none is listed after the
upgrade, so nothing changes until then. Before you list one, read [who may take
servers](security.md#clusters-and-who-may-take-servers).

**Without Kubernetes** the database gets a new format with the first start here too, and no
older release opens it any more. The copy's name begins with `meshi.db.for-v0.1.0-rc.7-`
after an update from that release ([update and go back](#update-and-go-back)). With
PostgreSQL, [make a backup, and update every meshi on the
database](#update-with-postgresql).

**To go back to v0.1.0-rc.7** on Kubernetes, read *Machines of clusters* and *Claimed hosts
that were installed* [below](#crds-and-new-fields) first. Without Kubernetes you go back to the copy or your
backup.

### Shared tokens and people after an upgrade

From v0.1.0-rc.6 on, a new release of the chart has a first administrator with a password
and an app code, and accepts no shared token. **A release that is there keeps what it has**: its
shared tokens and their Secret, its local users, its providers, its own
`auth.yaml`. That is so with Helm, Flux, Argo CD and clusterctl, with
`--reuse-values` or a values file, and after an upgrade that failed. The
notes say how the release signs people in. `helm rollback` brings back what
the release had at that revision, [the tokens of that
time](security.md#rotating-a-token) included.

- **Scripts that install the chart** and then read `meshi-api-tokens` add
  one value to the install: `--set api.auth.tokens.enabled=true`, for a token
  beside the people, or `--set api.auth.signIn=token`, for the tokens alone.
  Scripts that only upgrade need nothing.
- **To go over to people** with a release that has the tokens, set
  `api.auth.signIn: two-factor` once. meshi makes `admin` with a one-time
  password ([Sign in](#sign-in)), and the tokens go on working until you set
  `api.auth.tokens.enabled: false`; with Argo CD and `helm template` those of
  your own Secret do (`api.auth.existingSecret`). Before that, look at the
  [cases](helm.md#how-people-sign-in) in which people need an address or a
  namespace first.
- **To go back**, set `api.auth.signIn: token`. `helm rollback` does it too,
  but with the tokens as they were: rotate them again if you had.
- **An older version of the chart** (v0.1.0-rc.5) does not know
  `api.auth.signIn` and refuses it. Take it out of your values file and pass
  that file: `helm upgrade ... --version 0.1.0-rc.5 --reset-values -f
  meshi-values.yaml`. `--reuse-values` is refused in any case, as Helm brings
  this chart's defaults along. The older chart then sets up the shared
  tokens. To keep the people beside them, write `api.auth.publicURL` and
  `api.auth.local.enabled: true` down.
- **Argo CD and `helm template`** render without the cluster: an application
  without the value has the shared tokens, as before.

### CRDs and new fields

A release may add fields to the CRDs, as the one with
[your price and your date](hosts.md#your-price-and-your-date) added
`spec.price` and `spec.since` to MeshiHost, and the one with
[archived hosts](hosts.md#archiving-a-host) added `spec.archive`,
`status.history` and the phase `Archived`. The one with [held
hosts](hosts.md#held-hosts-and-release) added `spec.hold` and the phase
`Held`. meshi needs the CRDs of its own version:

- **`crds.install: false`**: apply the new `files/crds/*.yaml` before
  you upgrade the release ([the chart](helm.md#crds)). With older CRDs,
  meshi runs, but a change of a host's price or date, archiving a host,
  giving a server [a login of its
  own](hosts.md#a-server-with-a-login-of-its-own), and turning on
  `registerKey` for an account answer `500` with a message that names the
  CRD; nothing is lost. As `registerKey` is on by itself for a new account
  with a key, adding one answers that too until the CRDs are upgraded, or
  until the request says `"registerKey": false` (in the UI: **Register
  the key at ...** not ticked).
  Leaving a server alone ends `Failed` with such a message
  (`status.lastOperation`), so a host never looks held that is not. An
  account that is added with acquisition, or whose acquisition is turned
  on, does not finish its sync: its condition `Synced` is `False` with
  such a message about `status.acquisition.arrival`, and meshi logs in to
  none of its servers by itself. Setting
  [`acquisition.rescue`](accounts.md#servers-that-wait-in-the-rescue-system)
  through the API or the UI answers `500` with a message that names the CRD,
  and so does adding an account with a key: in the UI, which sends the
  setting, and through the API, which turns it on by itself unless the request says
  `"rescue": null` in `acquisition`. From the chart's values or with kubectl,
  Kubernetes drops it, and the account is as one without it. No server is [moved
  back](hosts.md#when-a-server-that-waits-restarts) after a restart: the move ends
  `Failed` with such a message about `status.waiting.returns`, before it touches the
  server. With the CRDs of v0.1.0-rc.5 it is so for
  [`acquisition.rescue.newServers`](accounts.md#new-servers-by-themselves) alone: the API and
  the UI answer `500`, and the UI also as it adds an account, unless **Take new servers with this key
  by itself** is not ticked; from the chart's values or with kubectl, Kubernetes drops
  it. With those of v0.1.0-rc.6 or older Kubernetes drops `oldSystem` from the record of an
  install that was refused, without a word, and meshi then logs in to that server as the
  account says, which it may not take. With those of v0.1.0-rc.7 or older [an install of a
  claimed host](hosts.md#installing-a-claimed-host) ends `Failed` with such a message, and
  nothing is written. An order to [give one back](hosts.md#giving-a-claimed-host-back) is
  dropped with them, and with an older CRD of `MeshiHostDisks` alone no disk is erased:
  the give-back says so and tries again. A whole CRD that is missing is different: the
  release with [OS
  profiles](profiles.md) added the kind `MeshiOSProfile`, and without
  its CRD meshi stops two minutes after each start, with `failed to wait
  for meshiosprofile caches to sync` in its log. The release that looks at
  [what is on the disks](hosts.md#what-is-on-the-disks) added the kind
  `MeshiHostDisks` (`meshihostdisks.infrastructure.cluster.x-k8s.io`),
  and needs its CRD in the same way: the log then has `failed to wait
  for meshihost caches to sync` and `*v1alpha1.MeshiHostDisks` in the
  same line. Apply them before you upgrade.
- **`rbac.create: false`**, or Roles of your own: give meshi the chart's
  rules of the new version before you upgrade the release ([the
  chart](helm.md#rights)). Rules for v0.1.0-rc.2 or newer are enough. Those for
  v0.1.0-rc.1 lack two for OS profiles,
  `meshiosprofiles` and `meshiosprofiles/status`, and three for the
  look at the disks, `meshihostdisks`,
  `meshihostdisks/status` and `meshihosts/finalizers`. Without the rule
  for `meshiosprofiles` or the one for `meshihostdisks` meshi stops two
  minutes after each start too, with the same lines in its log ([which
  of the two it
  is](troubleshooting.md#meshi-does-not-stay-up-after-an-upgrade)).
  Without `meshihostdisks/status` it runs, but keeps nothing of what it
  sees on a server's disks, and the host says that meshi [could not
  store it](troubleshooting.md#not-looked-at); the same without
  `meshihosts/finalizers` where Kubernetes asks for it (OpenShift does).
- **`helm rollback`** puts the older CRDs back, by design, and an older meshi
  takes no notice of what is new. What to do before that is below, one part for
  each change. Which parts count depends on the release that you go back to:

  | Back to | Read |
  |---|---|
  | v0.1.0-rc.7 | *Machines of clusters*, *Claimed hosts that were installed*, *Claimed hosts that are given back* |
  | v0.1.0-rc.6 | this, *An install that left the old system*, *Disks that an install wrote to*, *Talos* |
  | v0.1.0-rc.5 | these, *New servers* |
  | v0.1.0-rc.4 | these, *Servers that were there before*, *Servers that wait in the rescue system*, *The shutdown before the rescue system*, *Accounts that require the rescue system*, *The key at the ISP*, *Kept data*, *A server's own login* |
  | v0.1.0-rc.2 | these, *Decisions about the disks*, *OS installs* |
  | v0.1.0-rc.1 | all of them |

- **Your price, your date and `helm rollback`**: a release before those fields
  does not know them. Kubernetes then drops `spec.price` and
  `spec.since` from a host the next time anything writes it (a sync, a
  label, maintenance), without a word. Note them before you roll back,
  and set them again after the next upgrade:

  ```console
  $ kubectl get mhost -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,PRICE:.spec.price,SINCE:.spec.since'
  ```
- **Archived hosts and `helm rollback`**: a rollback to a release
  before the archive is a bigger step back. Kubernetes drops
  `spec.archive` the next time anything writes the host, and
  `status.history` at its next sync. Worse, the older meshi does not
  know the archive at all: it treats archived hosts as live ones,
  gives them their account as owner again (so deleting the account
  deletes them), counts them in the capacity and the monthly cost, and
  runs operations on them. Note the archive before you roll back,
  restore or delete what you would not want counted, and archive the
  hosts again after the next upgrade:

  ```console
  $ kubectl get mhost -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,ARCHIVED:.spec.archive.archivedAt,BY:.spec.archive.archivedBy,REASON:.spec.archive.reason'
  ```
- **Held hosts and `helm rollback`**: a release before [held
  hosts](hosts.md#held-hosts-and-release) does not know them, and
  Kubernetes drops `spec.hold` the next time anything writes the host (a
  sync, a label, maintenance), without a word. A server somebody left
  alone is then no longer marked: its host has the phase it would have
  without the hold, may be archived and deleted, and is acquired and
  inspected by itself again, where its account has that on. The next
  upgrade does not bring the holds back. Note them before you roll back,
  put the hosts in maintenance while the older release runs, and leave
  the servers alone again after the next upgrade:

  ```console
  $ kubectl get mhost -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,HELD:.spec.hold.at,BY:.spec.hold.by,NOTE:.spec.hold.note'
  ```

  The history keeps who left a server alone and why, as `hold` entries.
- **Reverse DNS and `helm rollback`**: the release with [reverse
  DNS](hosts.md#reverse-dns) added `status.reverseDNS` to MeshiHost, the
  action `set-rdns` and the `params` of an operation request. A
  release before it ignores `params`, does not know `set-rdns` (a
  request still waiting ends `Failed` with `unknown action`), and its
  older CRDs drop `status.reverseDNS` at a host's next status write.
  Nothing changes at the ISP: the entries stay there as they are, and
  the first refresh after the next upgrade reads them again.
- **SSH passwords and `helm rollback`**: the release with [SSH
  passwords](accounts.md#a-password-instead-of-a-key-or-as-well) made
  `spec.inspection.sshKeyRef` optional and added `passwordRef` and
  `passwordToNewHostKey` to MeshiAccount. A release before it logs in
  with a key only, its older CRDs drop the two fields at the account's
  next write, and an account without a key no longer fits them. Give
  such accounts a key, or turn their inspection off, before you roll
  back. The Secrets `<account>-ssh-password` stay until their account
  goes.
- **Acquisition and `helm rollback`**: the release with
  [acquisition](accounts.md#acquisition) added `spec.acquisition` and
  `status.acquisition` to MeshiAccount, `status.acquisition` and the
  condition `Acquired` to MeshiHost, and the actions `acquire` and
  `accept`. A release before it does not know the condition: hosts that
  wait for their acquisition, failed it or are ruled out become
  `Available`. Its older CRDs drop `spec.acquisition` and both
  `status.acquisition` at the next write of an account or a host, the
  records of the checks and of who accepted a host with them; the
  history stays. Before you roll back, turn acquisition off where its
  hosts may be `Available`, and put the hosts that must stay out in
  maintenance:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(any(.status.conditions[]?; .type == "Acquired" and .status == "False"))
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  After the next upgrade, turn acquisition on again for the accounts
  that had it: the hosts that are `Available` then stay so.
- **Servers that were there before and `helm rollback`**: the release
  that leaves [them](concepts.md#servers-that-were-there-before) to
  people added `status.acquisition.arrival` to MeshiHost. A release
  before it does not know it, and its older CRDs drop it at the next
  write of a host. It logs in to the servers that wait by itself, at the
  next sync, and inspects the others where `auto` is set. The next
  upgrade does not bring the mark back. Before you roll back, leave alone
  (`hold`) the servers that meshi must not log in to: a release that
  knows holds neither acquires nor inspects those by itself. This lists
  the servers that nobody has looked at:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(.status.acquisition.arrival == "Before" and .status.hardware.source != "ssh")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```
- **Acquisition through the rescue system and `helm rollback`**: the
  release with [it](hosts.md#acquiring-through-the-rescue-system) added
  the action `acquire-rescue`, `status.keysAtISP` to MeshiAccount and
  `via` to the record of a host's acquisition. A release before it does
  not know the action. An `acquire-rescue` that is under way when you
  roll back ends `Failed` without its cleanup: the rescue system may
  stay armed, and the server may stay in it or stay on
  ([what to do then](troubleshooting.md#a-host-left-in-the-rescue-system)).
  So let such operations end, or cancel them and wait for their cleanup,
  before you roll back. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(.status.lastOperation.action == "acquire-rescue" and .status.lastOperation.state == "Running")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  The older CRDs drop the two fields at the next write of an account or
  a host. The keys stay at the ISP ([accounts](accounts.md#the-key-at-the-isp)):
  note `status.keysAtISP` before you roll back if you want to remove
  them there.
- **Servers that wait in the rescue system, and `helm rollback`**: the
  release with [them](hosts.md#a-server-that-waits-in-the-rescue-system)
  added the parameter `then` of `acquire-rescue` and `status.waiting` to
  MeshiHost. With CRDs older than meshi an `acquire-rescue` with
  `then=wait` fails at its last step, with a message that names the CRD,
  and the server goes back to its disks. A release before it refuses a
  request with `then`, looks at no server that waits, and knows nothing of
  it: its `inspect` refuses such a server, which shows another host key than
  its own system's, and its older CRDs drop `status.waiting` at the next
  write of the host. The servers stay in the rescue system until somebody
  restarts them. Start them from their disks before you roll back, or note
  which they are. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(.status.waiting | .state == "Ready" or .state == "NoAnswer" or .runs == "Rescue" or .runs == "Unknown")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```
- **The shutdown before the rescue system, and `helm rollback`**: the
  release with [it](hosts.md#the-old-system-shuts-down-first) added the
  parameter `hard` and the steps `arm-rescue` and `shut-down` of
  `acquire-rescue`, and `ownKeys`, `clean` and `wentOff` to
  `status.waiting`. A release before it refuses a request with `hard`,
  and resets the server at once. An `acquire-rescue` that is under way
  when you roll back may stop after the server was shut down: it is off
  then, and nobody starts it. So let such operations end first (above).
  With CRDs older than meshi a `then=wait` fails at its last step, as
  above, and the server goes back to its disks.
- **Accounts that require the rescue system, and `helm rollback`**: the
  release with [that setting](accounts.md#servers-that-wait-in-the-rescue-system)
  added `spec.acquisition.rescue` to MeshiAccount and the condition
  `InRescue` to MeshiHost. A release before it knows neither. **Hosts that
  are `Pending` only because their servers do not wait there become
  `Available`** as soon as it writes them, with whatever runs on their
  servers. It [moves no server back](hosts.md#when-a-server-that-waits-restarts)
  either: one that restarts runs its old system, and its host stays `Available`. But a
  move back that still waits for its turn is a move like any other to it: withdraw it
  first (**Cancel…**) where the old system is to run on. Put
  those that nobody may use in maintenance, or leave them alone (`hold`), before you
  roll back. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.status.phase == "Pending")
      | select(any(.status.conditions[]?; .type == "InRescue" and .status == "False"))
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  The older CRDs drop the setting at the next write of the account, and the
  next upgrade does not bring it back: set it again then. This lists the
  accounts that have it:

  ```console
  $ kubectl get macct -A -o json | jq -r '.items[] | select(.spec.acquisition.rescue)
      | "\(.metadata.namespace)/\(.metadata.name) \(.spec.acquisition.rescue | tojson)"'
  ```

  With `trustFirstHostKey` goes what lets meshi use Hetzner Cloud's rescue
  system: the older release refuses `acquire-rescue` and `install` for such
  an account until it has `passwordToNewHostKey`, which also lets its
  password go to new host keys. The older release has no [queue of the
  moves](hosts.md#one-move-after-another): every `acquire-rescue` that waits
  for its turn starts at once, or, with `then`, ends `Failed` where the
  release does not know that. Withdraw them, or let them end.
- **The key at the ISP and `helm rollback`**: the release with
  [`registerKey`](accounts.md#the-key-at-the-isp) added
  `spec.inspection.registerKey` and `status.ssh.atISP` to MeshiAccount.
  The older CRDs drop both at the next write of the account. The keys stay
  at the ISP, and an older release finds them there by their fingerprint
  when it needs one for a rescue system. After the next upgrade, turn
  `registerKey` on again for the accounts that had it. This lists them:

  ```console
  $ kubectl get macct -A -o json | jq -r '.items[] | select(.spec.inspection.registerKey)
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```
- **New servers and `helm rollback`**: the release with [new servers that move by
  themselves](accounts.md#new-servers-by-themselves) added `newServers` to the account's
  `spec.acquisition.rescue`, `status.acquisition.known` to MeshiAccount, and to MeshiHost
  the value `New` of `status.acquisition.arrival`, `arrivalMessage` and
  `status.waiting.ownLogins`. A release before it
  takes a move of a new server that waits for its turn for one like any other, and the
  decision of the account's rule for one that holds whatever becomes of the server. So
  before you roll back:

  1. Turn the setting off for the accounts that have it. Every new server that is not in
     the rescue system yet is left to a person then, and its decision goes.
  2. Let moves that began end.
  3. Leave the hosts that this still lists alone (`hold`), and release them. That ends the
     rule's decision about their disks. Their servers go on waiting in the rescue system.

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.status.acquisition.arrival == "New")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  The next upgrade does not bring the setting back: turn it on again then. meshi begins its
  list of the account's servers anew, and the ones that are there are not new.
- **OS profiles and `helm rollback`**: a rollback to a release before
  them takes nothing away. The CRD `MeshiOSProfile` is kept
  (`crds.keep`), and so are your profiles; the older meshi does not look
  at them, and the next upgrade finds them again. With `crds.keep:
  false`, the rollback deletes the CRD and every profile with it.
- **What is on the disks and `helm rollback`**: a release before
  `MeshiHostDisks` leaves these objects alone. The CRD is kept
  (`crds.keep`), and the objects stay until their hosts go or you delete
  them (`kubectl delete mdisks --all -A`). The older CRDs drop
  `status.disks` at a host's next status write. Nothing is lost that the
  next `inspect` after an upgrade does not find again.
- **Decisions about the disks and `helm rollback`**: the release with
  [decisions](hosts.md#what-happens-to-a-servers-disks) added
  `spec.decision` and `status.lastCheck` to MeshiHostDisks, the
  condition `DisksFree`, and `decision`, `way`, `by`, `decidedAt` and
  `gate` to a host's `status.disks`. A release before it ignores
  decisions and the gate: hosts that wait for a decision about their
  disks (`Pending` with `DisksFree` not `True`) become `Available`, and
  its older CRDs drop the decisions and the gate at the next write. The
  next upgrade does not bring them back. Before you roll back, leave
  alone (`hold`) the hosts that must not be used, as the older release
  knows holds, or decide that their disks may be erased; note the
  decisions you want to keep:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.status.disks.gate == true)
      | select(any(.status.conditions[]?; .type == "DisksFree" and .status != "True"))
      | "\(.metadata.namespace)/\(.metadata.name)"'
  $ kubectl get mdisks -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,DECIDED:.spec.decision.at,BY:.spec.decision.by,FREE:.spec.decision.free'
  ```
- **OS installs and `helm rollback`**: the release with
  [installs](hosts.md#installing-an-operating-system) added the action
  `install`, `status.installs` to MeshiHost, and `status.written` and
  `status.afterwards` to MeshiHostDisks. A release before it does not
  know the action: an install that is under way when you roll back ends
  `Failed` without its cleanup, and the server may stay in a rescue
  system, its rescue system armed, with disks that may be half-written.
  So let installs end, or cancel them and wait for their cleanup, before
  you roll back. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(.status.lastOperation.action == "install" and .status.lastOperation.state == "Running")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  The older CRDs drop the three fields at the next write. The hosts an
  install held stay held, with the reason `Install`, as the older release
  knows holds; logins to installed servers then use the account's port,
  user and password again, which those servers do not take.
- **Kept data and `helm rollback`**: the release with the way [Keep the
  data, replace the system](hosts.md#keeping-the-data) added
  `status.lastCheck.plan`, `status.written.places` and
  `status.written.run` to MeshiHostDisks, and `kept` and `keptRoot` to a
  host's `status.installs`. A release before it cannot read a decision of
  this way: it calls the host undecided and refuses its install, and a
  host without the gate becomes `Available` with its data on it. The
  older CRDs drop the new fields at the next write, and with them how far
  an install came that failed while it wrote: finish it before you roll
  back. Leave alone (`hold`) the hosts whose data is to be kept. This
  lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.status.disks.way == "keep")
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```
- **An install that left the old system and `helm rollback`**: older CRDs
  drop `oldSystem` from a host's `status.installs` at the next write. Where
  meshi had installed that system, the older meshi logs in as the account
  says, which the server does not take, until the next install.
- **Disks that an install wrote to and `helm rollback`**: v0.1.0-rc.6 and older
  releases still go by a look that found the disks empty when an install has
  written to them since. A host that is `Pending` for that alone becomes
  `Available` there, whatever is on its disks. Look at the server again, or leave
  it alone (`hold`), before you roll back. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[]
      | select(any(.status.conditions[]?; .type == "DisksFree"
          and .message == "an install wrote to its disks since meshi last looked at them"))
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```
- **Talos and `helm rollback`**: the release with [Talos](hosts.md#talos) added the
  machine configuration to an install, in the Secret `<host>-install`. A release
  before it cannot go on with such an install, and does not delete the Secret, which
  holds the secrets of a cluster. So let these installs end, or cancel them and
  wait for their cleanup, before you roll back; *OS installs* above has the line that
  lists what runs. The older release does not know that a server with Talos has
  no SSH: its `inspect` and `acquire` try a login there, and fail.
- **Machines of clusters and `helm rollback`**: a release before the one in which machines
  [take servers](cluster-api.md#7-clusters-on-your-servers) does nothing for them. Their servers
  run on, and the hosts stay claimed. But a cluster or a `Machine` that you delete then waits:
  nobody orders its server back, and nobody takes the finalizer
  `meshi.zhurko.de/machine` off its `MeshiMachine`. So delete before the rollback what is to go, and
  wait until it has gone. What waits goes on after the next upgrade.
- **Claimed hosts that were installed and `helm rollback`**: the older CRDs refuse a hold
  beside a claim, and Kubernetes may then refuse every change of such a host. Let these
  installs end before you roll back, and look for hosts that one left half written: end
  the claim and [release](hosts.md#releasing-a-host) them, or install them again. This
  lists both:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.spec.hold and .spec.consumerRef)
      | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  The older CRDs also drop `status.claimed`, the record of [the disks that a cluster
  took](reference.md#disksclaimed), at the next write of a `MeshiHostDisks`.
- **Claimed hosts that are given back and `helm rollback`**: the release that [gives
  claimed hosts back](hosts.md#giving-a-claimed-host-back) added the action `give-back`,
  `spec.giveBack` and `status.giveBack` to MeshiHost, `status.claimed.erase` to
  MeshiHostDisks, and the finalizer `meshi.zhurko.de/claimed` to every claimed host. A
  release before it knows none of them. A give-back that is under way when you roll back
  ends `Failed` without its cleanup: the server stays in the rescue system, an erase that
  runs there goes on to its end, and the host stays claimed. The older CRDs drop
  the order at the next write. So let give-backs end, or [give
  up](hosts.md#when-a-give-back-does-not-get-through), before you roll back. This lists
  them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.spec.giveBack)
      | "\(.metadata.namespace)/\(.metadata.name) \(.status.giveBack.state)"'
  ```

  With the older release a claimed host that somebody deletes stays, and nothing gives
  it back. Order it back after the next upgrade, or take the finalizer away as [an
  uninstall](#uninstall) does.
- **A server's own login and `helm rollback`**: the release with [logins
  of a server's own](hosts.md#a-server-with-a-login-of-its-own) added
  `spec.login` and `status.inspection.loginHostKey` to MeshiHost. A
  release before it does not know them: it logs in to these servers as
  their account says, which they may not take, and its older CRDs drop
  both fields at the host's next write. Note the logins and [remove
  them](hosts.md#a-server-with-a-login-of-its-own) before you roll back:
  meshi deletes their passwords then. Set them again after the next
  upgrade. This lists them:

  ```console
  $ kubectl get mhost -A -o json | jq -r '.items[] | select(.spec.login)
      | "\(.metadata.namespace)/\(.metadata.name) \(.spec.login | tojson)"'
  ```

  The Secret `<host>-login` of a login that you did not remove stays, with
  the password in it: the older release does not delete it. The next
  upgrade does. If you stay with the older release, delete it yourself.
  This lists those that meshi made:

  ```console
  $ kubectl get secret -A -l meshi.zhurko.de/host
  ```
- **clusterctl**: `clusterctl upgrade apply` brings the CRDs of the new
  version with it ([clusterctl](#clusterctl)).

### Upgrading from a build before v0.1.0-rc.1

v0.1.0-rc.1, the first release, had sign-in already. This is for a meshi from before
it. One that has the shared tokens alone works as before: no cookies, no sessions. A
few things changed for everyone:

- **Tokens of fewer than 32 characters stop working.** meshi turns the
  role off and logs an ERROR that names the file. The chart's tokens
  have 48 characters; a token you set yourself may be shorter. Make a
  new one with `openssl rand -hex 32`
  ([Rotating a token](security.md#rotating-a-token)).
- **meshi answers only its own host names** (`--allowed-hosts`): the
  Service's names, `localhost`, `127.0.0.1`, `::1`, the Ingress hosts
  of the chart and the host of `publicURL`. A request for another name,
  such as an Ingress or load balancer of your own, gets `421
  misdirected_host`. Add such names to `api.allowedHosts`.
- **Scripts in auth mode `none`** send `X-Meshi-CSRF: 1` with every
  change, or get `403 csrf_header_missing`. Scripts with a bearer token
  need nothing new.
- **`requestedBy`** of new host operations is the principal's name,
  `token:admin` instead of `admin` ([the API](api.md#hosts)).
- **Event streams** past a cap get `429 too_many_streams` instead of
  `503`.
- **Accounts in meshi's own namespace** keep working, but once you set
  `publicURL` the chart refuses accounts there from the values, the API
  refuses new ones, and meshi logs a WARNING that names the ones it
  finds. Move them to another namespace before you turn sign-in on.

## Uninstall

```console
$ helm uninstall meshi -n meshi-system
```

This removes meshi, its RBAC, its Service, the tokens Secret if there is
one, and the chart's ConfigMap `meshi-auth`. It **keeps**:

- the CRDs (`crds.keep`), and so every `MeshiAccount` and `MeshiHost`
  with the operators' labels, descriptions and maintenance flags, every
  `MeshiHostDisks` and `MeshiOSProfile`, every `MeshiCluster`,
  `MeshiMachineTemplate` and `MeshiMachine`, and every `MeshiUser`,
  `MeshiRoleBinding` and `MeshiSession`: a later install finds them
  again;
- the sign-in Secrets meshi made in `meshi-system`: the keyring, the
  users' credentials, the bootstrap and reset passwords;
- the accounts' credentials Secrets and SSH key Secrets in the accounts'
  namespaces;
- accounts from values that have `keep: true`.

Your servers at the ISPs are not touched either way.

To remove everything, delete the users first, while meshi still runs, and
uninstall it then. If you have clusters of Cluster API with meshi's kinds,
delete those before (`kubectl delete cluster`), while meshi and Cluster API still
run: that [erases their servers](cluster-api.md#when-a-machine-goes). Wait until no host is
`Claimed` any more, and [give back](hosts.md#giving-a-claimed-host-back) what somebody
claimed by hand:

```console
$ kubectl -n meshi-system delete muser,mrb --all
$ helm uninstall meshi -n meshi-system
$ kubectl delete macct --all -A        # the hosts go with their accounts
$ kubectl delete crd meshiaccounts.infrastructure.cluster.x-k8s.io meshihosts.infrastructure.cluster.x-k8s.io meshihostdisks.infrastructure.cluster.x-k8s.io meshiosprofiles.infrastructure.cluster.x-k8s.io
$ kubectl delete crd meshiclusters.infrastructure.cluster.x-k8s.io meshimachines.infrastructure.cluster.x-k8s.io meshimachinetemplates.infrastructure.cluster.x-k8s.io
$ kubectl delete crd meshiusers.auth.meshi.zhurko.de meshirolebindings.auth.meshi.zhurko.de meshisessions.auth.meshi.zhurko.de
$ kubectl delete namespace meshi-system
```

Deleting the CRDs first deletes every account, host and OS profile at
once. Deleting the namespace deletes the Secrets.

The users come first because local users carry the finalizer
`auth.meshi.zhurko.de/credentials`, which meshi removes once it deleted their
Secrets. Without a meshi that signs people in, deleting them waits, and with
them their CRD and the namespace. If that is where you are, with meshi
uninstalled already or with shared tokens alone, take the finalizers away
yourself, and the commands that wait go on:

```console
$ for user in $(kubectl -n meshi-system get muser -o name); do
    kubectl -n meshi-system patch "$user" --type merge -p '{"metadata":{"finalizers":null}}'
  done
```

Claimed hosts wait in the same way, with their accounts' and the CRD's deletion, as they
carry the finalizer `meshi.zhurko.de/claimed` until they were given back. Without a meshi
nothing stops or erases their servers. Once you have done that yourself:

```console
$ kubectl get mhost -A -o json | jq -r '.items[] | select(.spec.consumerRef) | "\(.metadata.namespace) \(.metadata.name)"' |
    while read -r ns host; do
      kubectl -n "$ns" patch mhost "$host" --type merge -p '{"metadata":{"finalizers":null}}'
    done
```

So do the `MeshiMachine`s of clusters, which carry the finalizer `meshi.zhurko.de/machine`
until their server was stopped, and with them their `Machine`s and the `Cluster`:

```console
$ kubectl get mmachine -A -o json | jq -r '.items[] | "\(.metadata.namespace) \(.metadata.name)"' |
    while read -r ns machine; do
      kubectl -n "$ns" patch mmachine "$machine" --type merge -p '{"metadata":{"finalizers":null}}'
    done
```

### Installing again

The people that an uninstall kept are there again after the next install into
the same namespace, with their passwords, their authenticator apps and their
roles, and meshi makes nobody new. The chart cannot know whether you still
can sign in as one of them. So without `api.auth.signIn` that install has the
shared tokens, and its notes say so. When you can sign in, say it:

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system \
    --set api.auth.signIn=two-factor
```

When nobody can, turn people's sign-in on all the same: with the shared
tokens alone meshi neither resets nor deletes a local user. The tokens go on
working.

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system \
    --reuse-values --set api.auth.signIn=two-factor
```

Then either [reset a user](authentication.md#resets), or start with a new
`admin`: delete the users and the role bindings, and restart meshi, which
looks once after its start whether it has to make somebody.

```console
$ kubectl -n meshi-system delete muser,mrb --all
$ kubectl -n meshi-system rollout restart deploy/meshi
```

A role binding counts without its user as well. meshi makes no `admin`
beside one that gives `user-admin`, whether an earlier release left it or you
applied it before the install, so such an install has the shared tokens too.
Delete the binding (`kubectl -n meshi-system get mrb`), then set
`api.auth.signIn: two-factor`. The bindings that meshi made for an `admin`
who is gone do not count.

## clusterctl

This is the reference; [Cluster API](cluster-api.md) is the
walkthrough, from an empty cluster to a management cluster with Cluster
API and meshi, with the clusterctl version you need.

meshi is not in clusterctl's built-in provider list; tell clusterctl
where its releases are, in `~/.cluster-api/clusterctl.yaml`:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Then:

```console
$ clusterctl init --infrastructure meshi           # the latest release
$ clusterctl init --infrastructure meshi:v0.1.0    # a version
```

clusterctl reads the release's `metadata.yaml` (the release series
v0.1 implements the Cluster API contract `v1beta2`) and applies its
`infrastructure-components.yaml`: the namespace `meshi-system`, the
CRDs, RBAC, the Service and the Deployment, as the chart renders them
with its defaults. `--target-namespace` puts them into another
namespace. clusterctl upgrades and deletes the provider as any other
(`clusterctl upgrade apply`, `clusterctl delete --infrastructure meshi`).

They take one variable, `MESHI_CLUSTER_NAMESPACES`: the namespaces whose
clusters may take servers, separated by commas, by default none ([a listed
namespace](cluster-api.md#list-a-namespace)). Keep it in
`~/.cluster-api/clusterctl.yaml`, as an upgrade reads it again. Whether it is
set or not, meshi's ClusterRole has the [rights for
clusters](helm.md#rights) there.

The components say nothing of how people sign in: a published file must not
hold a password or a token, which everyone would know, and it cannot know
your address. meshi refuses every API request until you say it, once, with
the ConfigMap `meshi-auth`. For people with a password and an app code,
through a port-forward:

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

meshi reads it within a minute or two, without a restart, and makes `admin`
with a one-time password: [sign in](#sign-in) as after an install with Helm.

For scripts, or for the shared tokens in place of people, create the Secret
`meshi-api-tokens`, with the ConfigMap or without:

```console
$ kubectl -n meshi-system create secret generic meshi-api-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

meshi picks the tokens up within a minute or two, without a restart.

The components keep the chart's defaults for namespaces: accounts and
hosts in `default`, and the UI shows namespaces once they are in
several ([one namespace or several](#one-namespace-or-several)). To
show them from the start, add the flag to the Deployment:

```console
$ kubectl -n meshi-system patch deployment meshi --type=json \
    -p '[{"op": "add", "path": "/spec/template/spec/containers/0/args/-", "value": "--multi-namespace"}]'
```

`clusterctl upgrade apply` puts the Deployment back as the release has
it, so patch it again after an upgrade.

Sign-in takes no clusterctl variables. The components mount the
ConfigMap `meshi-auth` (key `auth.yaml`) and the Secret `meshi-api-tokens`
as optional, and the Role
`meshi-auth` gives meshi its rights in `meshi-system` for users,
bindings, sessions and sign-in Secrets. `clusterctl upgrade apply` leaves
both as you made them. [Cluster API](cluster-api.md#sign-in-with-clusterctl)
has an `auth.yaml` for an identity provider.
For anything beyond the defaults (an Ingress, namespaces, resources,
CA bundles of identity providers), install with Helm instead; a
provider is installed one way, not both.

## Air-gapped clusters

Mirror the image `ghcr.io/ofzhur/meshi:<version>` (and, for `helm
test`, `docker.io/curlimages/curl`) and the chart
(`helm pull oci://ghcr.io/ofzhur/charts/meshi --version <version>`)
into your registry, and set `image.repository`, `tests.image.repository`
and `imagePullSecrets`. meshi itself needs to reach only the Kubernetes
API, the ISP APIs, your servers and, for the published OS profiles,
ump's storage or a mirror of it.

The published [OS profiles](profiles.md) come from ump's storage. Set
`ump.storage` to a mirror of it that meshi reaches, or leave it: without
the storage, the list of published profiles is empty and says why, and
a profile of your own can be checked as long as it names no entries of
the storage.

## Without Kubernetes

meshi can keep everything in a database of its own: one SQLite file, on
one machine. Then it is one program and a few files, with no Kubernetes,
no API server and no database server. Where several machines are to run meshi,
the database can be [on a PostgreSQL server](#with-postgresql) instead. What
follows here is about the file. There are three ways to run it. They differ in
this:

| | [Package](#with-a-package) | [Docker Compose](#with-docker-compose) | [Binary](#with-the-binary) |
|---|---|---|---|
| Runs on | Linux, as the service `meshi` | what runs Docker | Linux and macOS |
| Its files | `/var/lib/meshi` | the volume `meshi_data`, which is `/var/lib/meshi` in the container | where you put the database |
| Settings | `/etc/meshi/meshi.env` | `compose.yaml` | the flags that you start it with |
| Start and stop | `sudo systemctl start meshi`, `stop` | `docker compose up -d`, `stop` | start it, and Ctrl-C |
| Log | `sudo journalctl -u meshi` | `docker compose logs meshi` | the terminal |
| [Commands](#commands) | `sudo meshi ...` | `docker compose exec meshi /meshi ...` | `meshi ... --database sqlite:<file>` |

What comes after the three is for all of them: [the first
sign-in](#the-first-sign-in), [what is
different](#what-is-different-from-a-meshi-in-a-cluster) from a meshi in
a cluster, [the files](#the-files), [the commands](#commands), [back up
and restore](#back-up-and-restore), [update and go
back](#update-and-go-back), and [sign-in for people](#sign-in-for-people),
with a second factor and without.

### With a package

The packages are for amd64 and arm64, and tested on Debian 12 and 13,
Ubuntu 24.04 and 26.04, Fedora 43 and Rocky Linux 9 and 10. On Debian and
Ubuntu:

```console
$ sudo apt install ./meshi_*_amd64.deb
```

On Fedora, RHEL and Rocky Linux:

```console
$ sudo dnf install ./meshi-*.x86_64.rpm
```

On arm64 the names end with `_arm64.deb` and `.aarch64.rpm`. The release
has `SHA256SUMS`, with which `sha256sum --check --ignore-missing
SHA256SUMS` compares what you have downloaded.

The installation starts nothing. It says how to go on:

```console
$ sudo systemctl enable --now meshi
$ sudo meshi user initial-password
```

The first line starts meshi, now and at every boot, and returns when it
is ready, for which it has five minutes. The second prints the one-time
password of the first administrator, `admin`. Browse to
<http://127.0.0.1:8080> on that machine, sign in with it ([the first
sign-in](#the-first-sign-in)), and add an account under **Accounts → Add
account**. From another machine, open a tunnel first and use the same
address there:

```console
$ ssh -L 8080:127.0.0.1:8080 <machine>
```

| File | What it is |
|---|---|
| `/usr/bin/meshi` | the program |
| `/etc/meshi/meshi.env` | the settings. An update keeps your changes |
| `/var/lib/meshi` | [the database](#the-files) with its key, and the shared tokens if there are any, for the user `meshi` only |
| `/usr/lib/systemd/system/meshi.service` | the service. `sudo systemctl edit meshi` changes it without touching this file |

The service runs as the user `meshi`, whom the package makes, and has no
more rights than it needs ([security](security.md#the-service)). That user
is the service's alone: when somebody can sign in as a user `meshi` on this
machine already, the installation stops, and says how to rename that one.

**Settings** are two lines in `/etc/meshi/meshi.env`: `MESHI_DATABASE`
names the database, and `MESHI_ARGS` holds further
[flags](reference.md#flags), all in one line. The file has examples. After
a change:

```console
$ sudo systemctl restart meshi
```

A database in another directory, which has to belong to the user `meshi`,
needs two lines more, as the service may write to `/var/lib/meshi` only.
`sudo systemctl edit meshi` takes them:

```ini
[Service]
ReadWritePaths=/srv/meshi
```

[meshi's commands](#commands) read the settings too, so `sudo meshi user
list` finds the database by itself. While the service is stopped, only the
user `meshi` can use them:

```console
$ sudo -u meshi meshi database check
```

**Back up** into a directory for that user, while meshi runs or not
([more about it](#back-up-and-restore)):

```console
$ sudo install -d -o meshi -g meshi -m 0700 /var/backups/meshi
$ sudo -u meshi meshi database backup /var/backups/meshi/meshi-2026-12-17.db
```

The key is the rest of it. Keep it somewhere else than the database;
without it, the secrets in the backup are [lost](#when-the-key-is-lost):

```console
$ sudo install -d -m 0700 /root/meshi-keys
$ sudo cp -p /var/lib/meshi/meshi.db.key /root/meshi-keys/
```

Where there are shared tokens, in `/var/lib/meshi/tokens`, a script may
need them again. Copy them to the same place with `sudo cp -Rp
/var/lib/meshi/tokens /root/meshi-keys/`.

Restore with the service stopped:

```console
$ sudo systemctl stop meshi
$ sudo -u meshi meshi database restore /var/backups/meshi/meshi-2026-12-17.db
$ sudo systemctl start meshi
```

**Update** with the new package, after a backup ([the
commands](#update-and-go-back)). A meshi that runs is started again with
the new version, and a stopped one stays stopped. There is no apt or yum
repository yet, so nothing updates meshi by itself.

**Remove** it with `sudo apt remove meshi` or `sudo dnf remove meshi`. The
service stops. The database stays, with its key and all that belongs to it, also after
`sudo apt purge meshi`: no package ever deletes it. When you are sure,
delete it with the backups and the settings, and the user `meshi` last:

```console
$ sudo rm -r /var/lib/meshi
$ sudo rm -r /var/backups/meshi
$ sudo rm -rf /etc/meshi
$ sudo userdel meshi
```

The system gives the number of a deleted user to the next one that it
makes, and with it every file that still has that number. So leave nothing
of the user `meshi` behind, also not in another directory that you have
chosen. Backups that you want to keep go to `root` first, with `sudo chown
-R root:root /var/backups/meshi` in the place of the second line.

### With Docker Compose

Put `compose.yaml` of the release into a directory of its own. It names
the image of the same release. In that directory:

```console
$ docker compose up -d
$ docker compose exec meshi /meshi user initial-password
```

The second line prints the one-time password of the first administrator,
`admin`. Browse to <http://127.0.0.1:8080> on that machine, sign in with it
([the first sign-in](#the-first-sign-in)), and add an account under
**Accounts → Add account**. The file publishes meshi on `127.0.0.1` only,
and people sign in there only. Another port of `127.0.0.1` works too, as
`127.0.0.1:9000:8080` below `ports:`. From another machine, use a tunnel as
[with the package](#with-a-package), or [HTTPS under a name of your
own](#docker-compose-with-https).

Docker keeps other machines away from `127.0.0.1` from Docker Engine 28 on.
With an older one, such as the one in Debian 12 and 13, a machine in the
same network can send its requests to the container's own address, and
reaches meshi without TLS. There they still need a token or an account, as
everybody does. Use a newer Docker (`docker version` shows yours), or have
the firewall drop what other machines send to meshi's container, in the
chain `DOCKER-USER`.

The container runs as the user with the number 65532, with a read-only
root file system and without any capability. All that meshi writes is in
the volume `meshi_data`: [the database](#the-files) with its key, and the
shared tokens if there are any.

**Settings** are in `compose.yaml`: add [flags](reference.md#flags) under
`command:`, and run `docker compose up -d` again.

**A directory instead of the volume** has to exist, and to belong to the
user of the container:

```console
$ sudo install -d -o 65532 -g 65532 -m 0700 /srv/meshi
```

Then write `/srv/meshi:/var/lib/meshi` in the place of
`data:/var/lib/meshi`. Use a disk of the machine: on a network file system
an SQLite database can be damaged. On a system with SELinux, such as
Fedora, a directory of the machine needs a `:z` at the end, as in
`/srv/meshi:/var/lib/meshi:z`, and so does the one for the backups below.
Do not write `:Z`, which gives the directory to one container alone: a
backup runs in a second one, and would take the database away from meshi.

**Back up** into a directory `backup` beside `compose.yaml`, which belongs
to the same user. Docker Desktop, on a Mac, does not need that: there
`mkdir backup` does. meshi goes on working meanwhile:

```console
$ sudo install -d -o 65532 -g 65532 -m 0700 backup
$ docker compose run --rm -v "$PWD/backup:/backup" meshi database backup /backup/meshi-2026-12-17.db
```

The key is the [rest of the backup](#back-up-and-restore); without it, the
secrets in the backup are [lost](#when-the-key-is-lost). It comes out of the
container with:

```console
$ mkdir -m 700 keys
$ docker compose cp meshi:/var/lib/meshi/meshi.db.key keys/
```

Where there are shared tokens, a script may need them again: `docker compose
cp meshi:/var/lib/meshi/tokens keys/`.

To restore the backup:

```console
$ docker compose stop
$ docker compose run --rm -v "$PWD/backup:/backup" meshi database restore /backup/meshi-2026-12-17.db
$ docker compose up -d
```

**On another machine**, or when the volume is gone, what you have in `keys`
goes into a new volume first. In a directory with `compose.yaml`, `keys` and
`backup`:

```console
$ docker compose create
$ docker compose cp keys/. meshi:/var/lib/meshi/
$ docker run --rm -v meshi_data:/data -v "$PWD/backup:/backup" busybox chown -R 65532:65532 /data /backup
$ docker compose run --rm -v "$PWD/backup:/backup" meshi database restore /backup/meshi-2026-12-17.db
$ docker compose up -d
```

The third line gives the files to the user of the container. Copied files
belong to whoever copies them, and meshi could not read its key.

**Update**: make a [backup](#update-and-go-back). Then take
`compose.yaml` of the new release, or write the new tag behind `image:` in
yours, and run `docker compose up -d`. A new container starts with the
same volume.

**Remove** it with `docker compose down`. The volume stays, and `docker
compose up -d` goes on with it. `docker compose down --volumes` deletes
the volume too, with the database, its key and all that belongs to it.

The image has meshi in it and nothing else, no shell either. To look at
the files in the volume, or to delete an old one that `database restore`
has kept, use an image that has one:

```console
$ docker run --rm -v meshi_data:/data busybox ls -l /data
```

### Docker Compose with HTTPS

For people on other machines, `compose.https.yaml` puts
[Caddy](https://caddyserver.com/) in front of meshi. Caddy has the certificate and the ports 80 and 443. meshi has no
port on the machine: from the network, people reach it through Caddy only,
with [Docker Engine 28 or later](#with-docker-compose). You need a name in
the DNS that leads to the machine, here `meshi.example.com`. Caddy gets
the certificate from Let's Encrypt or ZeroSSL by itself when the two ports
can be reached from the internet.

Give the name an A record and no AAAA record: the file publishes the ports
for IPv4 only. Over IPv6, Docker would hide who a request comes from. All
clients would have one address then, in the audit log and for the limit on
failed sign-ins, and one of them could lock the others out.

Put `compose.https.yaml` and `Caddyfile` of the release into a directory,
and a file `.env` beside them:

```
COMPOSE_FILE=compose.https.yaml
MESHI_HOST=meshi.example.com
```

The first line makes every `docker compose` command above work with this
file. Then write `auth/auth.yaml`, which says how people sign in. This one
is enough for the first administrator, here `admin`:

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com
local:
  enabled: true
  bootstrap:
    username: admin
```

There is no secret in it, and the user of the container has to read it
(`chmod 755 auth`, `chmod 644 auth/auth.yaml`). Start both, and print the
one-time password of `admin`:

```console
$ docker compose up -d
$ docker compose exec meshi /meshi user initial-password
```

Browse to `https://meshi.example.com` and sign in with it ([the first
sign-in](#the-first-sign-in)).

- **The volume is the one of `compose.yaml`.** A meshi that you have
  started with that file goes on here with its accounts, its hosts and its
  people, after `docker compose down` there. Who has signed in there as
  `admin` does so here, with the same password and the same app, and there
  is no one-time password any more.
- **A certificate of your own**, or a name that only your network knows:
  the comment in `Caddyfile` says what to write there.
- **The network between the two** has the addresses `10.213.77.0/28`, and
  Caddy always has `10.213.77.14`: meshi takes the address of a client
  from Caddy, and from nobody else. If you use these addresses already,
  name the first three numbers of free ones in `.env`, such as
  `MESHI_NETWORK=10.213.78`.
- **The programs of the machine itself** can reach meshi's container past
  Caddy. They need a token or a session as everybody does, and they cannot
  pass for another address ([TLS](security.md#tls)).
- **With SELinux**, as on Fedora, the two containers may not read your
  files until you allow it. Run `chcon -R -t container_file_t auth
  Caddyfile` before the first start.

### With the binary

An archive has the program, with the UI in it, for Linux and macOS, amd64
and arm64. Unpack the one for your machine, here a Mac with an Apple chip,
and start meshi with a database beside it:

```console
$ tar -xzf meshi_*_darwin_arm64.tar.gz && cd meshi_*_darwin_arm64/
$ mkdir -m 700 data
$ ./meshi --database "sqlite:$PWD/data/meshi.db"
```

Make the directory yourself; meshi makes the files in it. Do not write
`~` in the name: most shells leave a `~` after `sqlite:` as it is. meshi
logs to the terminal, one JSON object a line. Among the last lines of the
start is one that says where the UI is and how to sign in:

```
{"level":"info", ..., "msg":"meshi is ready: open http://127.0.0.1:8080 and sign in as admin with the one-time password, which is in the database and works until 2026-12-28 09:14 UTC: 'meshi user initial-password --database sqlite:/home/jane/meshi/data/meshi.db' shows it"}
```

In another terminal, in the same directory, print the password:

```console
$ export MESHI_DATABASE="sqlite:$PWD/data/meshi.db"
$ ./meshi user initial-password
```

The variable `MESHI_DATABASE` does the same as the flag `--database`, for
the server and for [the commands](#commands). Browse to
<http://127.0.0.1:8080>, sign in as `admin` with it ([the first
sign-in](#the-first-sign-in)), and add an account under **Accounts → Add
account**.

Ctrl-C or a `SIGTERM` stops meshi; the next start with the same file goes
on where it stopped. An update is another binary on the same database,
after a [backup](#update-and-go-back). To remove meshi, delete the
directory.

macOS does not open a program that a browser has downloaded and that Apple
does not know: meshi's is not signed. The browser marks the archive, and
the Finder passes the mark on to what it unpacks; `tar`, as above, does
not. If you have unpacked the archive in the Finder, compare it with
`SHA256SUMS`, and then take the mark off with `xattr -d
com.apple.quarantine meshi`.

**As a service on another Linux**, one without deb or rpm packages: the
archive for Linux has the package's unit and settings file. In the
unpacked directory:

```console
$ sudo install -m 0755 meshi /usr/bin/meshi
$ sudo useradd --system --user-group --home-dir /var/lib/meshi --no-create-home --shell /usr/sbin/nologin meshi
$ sudo install -d /etc/meshi
$ sudo install -o root -g meshi -m 0640 meshi.env /etc/meshi/meshi.env
$ sudo install -m 0644 meshi.service /etc/systemd/system/meshi.service
$ sudo systemctl daemon-reload
$ sudo systemctl enable --now meshi
$ sudo meshi user initial-password
```

From then on it is as [with the package](#with-a-package), except for two
things. For an update, take the program and the unit from the new archive,
after a [backup](#update-and-go-back):

```console
$ sudo install -m 0755 meshi /usr/bin/meshi
$ sudo install -m 0644 meshi.service /etc/systemd/system/meshi.service
$ sudo systemctl daemon-reload
$ sudo systemctl restart meshi
```

What you have changed with `systemctl edit meshi` stays. To remove meshi, take
away what you have installed:

```console
$ sudo systemctl disable --now meshi
$ sudo rm /etc/systemd/system/meshi.service /usr/bin/meshi
$ sudo systemctl daemon-reload
```

The database and the settings stay until you delete them, as with the
package, and the user `meshi` after them.

### Build them yourself

For a change of your own, or a version between two releases. You need Go,
Node.js and `make` on Linux or macOS, or Docker alone for the image
([versions](development.md#toolchain)):

```console
$ git clone https://github.com/ofzhur/meshi.git && cd meshi
```

| For | Run | Then you have |
|---|---|---|
| the package | `make packages` | the deb and rpm packages in `dist/` |
| Docker Compose | `make docker-build VERSION=dev` | the image `ghcr.io/ofzhur/meshi:dev`, which the files in the directory `deploy/compose` name: go on there |
| the binary | `make ui-deps ui-build build` | `bin/meshi`, for this machine |
| all files of a release | `make dist` | the packages, the archives for Linux and macOS, the files for Docker Compose and `SHA256SUMS` in `dist/` |

`make packages` and `make dist` build for amd64 and arm64. With
`DIST_ARCHS=amd64` behind it, it is one of them.

### The first sign-in

A new meshi has one account, `admin`, who may do everything. Its password
is made at the first start, works once, and for 24 hours. The command above
prints it; the log says where it is, and never what it is.

1. Open <http://127.0.0.1:8080> and sign in as `admin` with the one-time
   password.
2. meshi shows a QR code. Scan it with an app that shows codes (TOTP), such
   as Google Authenticator or the one that you use elsewhere already, and type
   the code that it shows then. The page says what Google Authenticator does
   with its codes ([where the codes
   are](authentication.md#where-the-codes-are)).
3. Keep the ten recovery codes that meshi shows, apart from the password and
   not only on this computer. Each opens the account once when the phone is
   gone ([two-factor
   authentication](authentication.md#two-factor-authentication)).
4. Choose a password of your own, of at least 12 characters, with a letter
   and a digit.

From then on you sign in with your password and a code. Accounts for others
are made in the UI, under **Administration → Users**.

- **The 24 hours are over**, or the password is lost: `meshi user
  initial-password` says so, and names the command that makes a new one:
  `meshi user reset-password admin --reason "…"`.
- **The code is not taken**: the clocks of the phone and of the machine that
  meshi runs on differ by more than half a minute. Up to ten minutes the page
  says how far, and what time meshi has. Set both by the network.
- **You are the only administrator then.** **Administration → Users** says so
  until there is a second one.
- **No phone at hand**, or no second factor wanted: [turn it
  off](#turning-the-second-factor-off), for now or for good.
- **A script** needs a token. meshi has made none: `meshi token rotate admin`
  makes one ([a token for a script](#a-token-for-a-script)).

A meshi that runs with a database from before, up to v0.1.0-rc.5, has none
of this: people sign in there with the shared tokens, as before the update
([sign-in for people](#sign-in-for-people)).

### What is different from a meshi in a cluster

- **It listens on this machine only**: the API and the UI on
  `127.0.0.1:8080`, the health checks on `127.0.0.1:8081`, the metrics
  on `127.0.0.1:8082`. The [flags](reference.md#flags) give other
  addresses. With Docker Compose the API listens on the container's port
  8080, which the file publishes on `127.0.0.1` only, and the other two
  are for the container. meshi has no TLS of its own, so do not open it to
  a network as it is. From another machine use a tunnel (`ssh -L
  8080:127.0.0.1:8080 <machine>`), or a web server with TLS in front on
  the same machine ([TLS](security.md#tls)).
- **It reaches no cluster** and reads no kubeconfig, whatever
  `$KUBECONFIG` or `~/.kube/config` say. `--kubeconfig` is refused, and so is
  `--cluster-namespaces`: Cluster API needs a meshi in Kubernetes.
- **One meshi has the database open.** A second one with the same file is
  refused, and so are `--leader-elect` and
  `--leader-election-namespace`. Several work on one database [on a
  PostgreSQL server](#with-postgresql).
- **Namespaces are only names.** New accounts go to `default`; another
  name needs nothing made before. meshi's own namespace is `meshi`, or
  what `--system-namespace` names.

Like any meshi it needs a way out to the ISP APIs and, for inspections,
to your servers. It runs without a way to ump's storage: only the
published [OS profiles](profiles.md) and the entries of the storage are
missing then.

### The files

The first start makes them, for the user who runs meshi and nobody else
(mode `0600`, and `0700` for the directory `tokens`):

| File | Holds |
|---|---|
| `meshi.db` | everything meshi keeps. What Kubernetes keeps in Secrets (ISP credentials, SSH keys and passwords, the secrets of sign-in) is encrypted in it |
| `meshi.db.key` | the key of those secrets; `--database-key-file` names another place. Keep a copy of it, apart from the backups of the database: without it [the secrets are lost](#when-the-key-is-lost) |
| `tokens/admin`, `tokens/viewer` | the shared API tokens of the two roles, where there are any |
| `meshi.db-wal`, `meshi.db-shm` | the newest changes, while meshi runs or after a crash; they belong to the database |
| `meshi.db.lock` | nothing: meshi holds it while it has the database open |
| `meshi.db.sock` | nothing: the [commands](#commands) reach a running meshi through it |
| `meshi.db.for-<version>-<time>` | the database from before an update, as [an older version](#update-and-go-back) opens it |

meshi makes the two tokens by itself only where they are the way to sign
in: with `--sign-in=token`, with a database from before that flag, and [in a
network without HTTPS](#in-the-network-without-https). It writes them into a
new or empty directory only, and never over a file that is there. Where
people have accounts of their own it makes none, and those that are there go
on working. To make or change a token, run `meshi token rotate admin`, or
write one of your own, of at least 32 characters, into its file; to turn a
role off, empty the file. meshi sees it within 5 seconds.

Where they are: in `/var/lib/meshi` with the package, in the volume with
Docker Compose, and beside the database that you have named with the
binary.

Whoever may write these files, or the directory they are in, is an
administrator of meshi. At its start meshi logs a WARNING when others may
do that. [Security](security.md#meshis-database) says what the key
protects.

### Commands

What people do with `kubectl` where meshi runs on Kubernetes, the program
does itself. Each command works while meshi runs and while it is stopped,
only `database restore` and `database forget-key` need it stopped:

```console
$ meshi user initial-password
$ meshi user list
$ meshi database check
```

`meshi help` lists the commands, `meshi help <command>` says more about
one, and the [reference](reference.md#commands) has them all.

- **They find the database** as the server does, by `--database` or
  `$MESHI_DATABASE`. Where neither names one, a command reads
  `/etc/meshi/meshi.env`, the settings of the service that the package
  installs, with the flags there that say where the key, the tokens and
  `auth.yaml` are. What you give with the command wins. The server itself
  never reads that file: systemd gives it what is in there.
- **With the package**: `sudo meshi user list`, and while the
  service is stopped `sudo -u meshi meshi user list`.
- **With Docker Compose**: `docker compose exec meshi /meshi user list`,
  and with `-T` for a command that reads a value from a file or a
  pipe. While the container is stopped: `docker compose run --rm meshi
  database check`.
- **With the binary**: `meshi user list --database
  sqlite:<file>`, or with `MESHI_DATABASE` set. sudo does not pass that
  variable on.
- **Run them as the user who runs meshi.** Anybody else is refused, and
  told which user it is; root can use them while meshi runs.
- **They wait for a meshi that has just been started**, some seconds for
  the database of a first start, and up to a minute for the
  sign-in. So a command can follow right after the start.
- **While meshi runs**, the command goes to it over a socket beside the
  database, `meshi.db.sock`. Nothing is added to the API, and nobody
  reaches the socket from the network. Who may use it is in
  [Security](security.md#meshis-database).
- **While meshi is stopped**, the command opens the database itself.
  Unless `/etc/meshi/meshi.env` says it, name your `auth.yaml` then with
  `--auth-config` for the commands that deal with users, and the files
  that you have put elsewhere with the flags of the server:
  `--tokens-dir`, or `token rotate` changes a token that nobody uses, and
  `--database-key-file`, or the command is refused: it makes no key file.
  A running meshi knows its own.
- **What cannot be undone asks first** when you type the command at a
  terminal. Elsewhere it changes nothing and says what it would do, and
  `--yes` lets it go on.
- **The audit log has each change**, with the name of the operating
  system's user, `os:jane`. With `sudo -u meshi` the name is `os:meshi`,
  and `sudoUser` beside it says `jane`. While meshi is stopped, that line
  is on the standard error of the command. Add it to your log if you keep
  one.

The name of the database's file, with its directories, can have at most
94 bytes on macOS and 98 on Linux: a socket with a longer name is not
possible. With a longer one meshi starts all the same, and so it does on
a file system that has no sockets. It logs a WARNING then, and while it
runs only `database backup` and `database check` work; the other commands
need it stopped.

### Is meshi ready?

```console
$ curl -sS http://127.0.0.1:8080/readyz
ok
```

`ok`, with the status `200`, means that people can use meshi. `not ready`,
with `503`, means that they cannot, or not all of it, such as while meshi
cannot read the database; its log says why. Nobody needs a token for this,
so a program that watches over meshi can ask it, and through a web server
in front too: `https://meshi.example.com/readyz`.

With a full disk it stays `ok`, as meshi can still be read, but nothing can
be changed. With the shared tokens everything can still be seen then. With
sign-in sessions that lasts 15 minutes only: meshi cannot store that
somebody is active, so it signs them out, and nobody can sign in again
before there is room on the disk. So watch `meshi_database_errors_total` of
the [metrics](reference.md#metrics) too. [Health
checks](reference.md#health-checks) has the rest. The files for Docker
Compose have no `healthcheck`, as the image has no program that could ask:
ask from outside.

### Back up and restore

Two things make a backup: the database and its key. The database has the
people in it, with their passwords, their apps and their rights, and it
knows how they sign in, so nothing else is needed for that. [With
a package](#with-a-package) and [with Docker
Compose](#with-docker-compose) there are the exact commands for these
two. With the binary, and a database in `$HOME/meshi`:

```console
$ meshi database backup /backup/database/meshi-2026-12-17.db
$ cp -p "$HOME/meshi/meshi.db.key" /backup/keys/
```

The shared tokens, where there are any, are files in the directory `tokens`
beside the database. Copy it to the key: the scripts that use them need the
same ones again. Without it, a meshi whose people sign in with the tokens
makes new ones at its next start.

If you start meshi with `--auth-config`, your `auth.yaml` belongs to it too.
It holds no secret, so it can lie with the database. So can
`/etc/meshi/meshi.env`, or the files of Docker Compose:

```console
$ cp -p "$HOME/meshi/auth.yaml" /backup/database/
```

The first command writes a copy of the database as it is at that moment,
while meshi runs and goes on working. It never writes over a file. Do not
copy `meshi.db` itself while meshi runs: the newest changes are in
`meshi.db-wal`.

Keep the key apart from the database. Together they are your ISP
credentials in the clear. Without the key nobody can read them again,
and you would have to [enter every account's credentials
anew](#when-the-key-is-lost). The key does
not change by itself, so one copy of it is enough until you run
`database rotate-key`; the database changes all the time. `database
backup` prints the ID of the key that the backup needs, as `database
check` does for the keys in the key file.

To restore, stop meshi, and put the backup in the place of the database:

```console
$ meshi database restore /backup/database/meshi-2026-12-17.db
```

The command looks at the whole backup first, at its version and at the
key file beside the database, which must have the key of the backup. Only
then it puts the backup in place, and keeps the database until now as
`meshi.db.before-<time>`. On another machine, or after the directory is
lost, make the directory, copy the key file into it, and `tokens` and your
`auth.yaml` if you have them, for the user who runs meshi and nobody else,
and then run the command. With the package, `sudo chown -R meshi:meshi
/var/lib/meshi` gives the files to that user, and [with Docker
Compose](#with-docker-compose) there are the commands for a new volume.
How people sign in, their passwords and sessions are as they were at the
backup too: a backup from before the [second factor](#sign-in-for-people)
comes back with its shared tokens, and a newer one with its people.
Operations that waited or ran at the time of the backup can run again when
meshi starts, such as a reboot that went through since.

<a id="servers-that-waited-at-the-backup"></a>
**Servers that waited in the rescue system at the time of the backup** may be in use
since, and the backup does not know that. So the restore takes out of it when meshi
last found each of them there, and says so. meshi looks at each once
it starts, and [moves none back](hosts.md#when-a-server-that-waits-restarts) that it
does not find waiting: such a host is `Pending`, and a person decides. A copy of
`meshi.db` that you put in place by hand, a machine that is set back to a snapshot
without its memory, and a restored Kubernetes cluster or PostgreSQL database are as safe
there: meshi moves back only servers that it has seen wait since it was started, and takes
only a server for [new](accounts.md#new-servers-by-themselves) that it has seen come since
then. A
snapshot with the machine's memory holds what meshi had seen as well: pause the accounts
before you go back to one, or restart meshi right after it. Do not let the
old meshi and the restored one run at the same time, as [two with one ISP
account](accounts.md#moved-back-after-a-restart) do not know of each other.

`meshi database check` reads the whole database and says whether it is in
order, its version, its size, what is in it, and which keys it needs. It
works on a running meshi too.

### Update and go back

A newer meshi may bring the database up to date when it opens it for the
first time. An older one then refuses it: `a newer meshi wrote it`. So the
newer meshi first puts a copy beside the database, such as
`meshi.db.for-v0.1.0-rc.6-20270104T101500Z`. The name says which version
opens it, the newest one that does, and when it was made, in UTC. Its log
says so once, in a line that begins with `WARNING: this meshi has brought
the database up to date`. A [command](#commands) that you run before the
first start of the new version does the same, and says so at the terminal.

The copy is like one of `database backup`: one file, for the user who runs
meshi only, with the secrets in it encrypted. meshi never writes over one
and never deletes one. Delete it when you are sure that you do not go back.
There is none when the new version leaves the database as it is; the older
one then opens that. There is none for a database that the new version has
made either: an older one does not open that.

**Before an update:**

- **Make a backup of your own**, on another disk: the copy is on the same
  one as the database.
- **Have as much room on the disk** as `meshi.db` needs, once more. When
  the copy does not fit, meshi does not start and says `make room on the
  disk`. The database is as it was then, and the older meshi still opens
  it.
- **Let operations end.** What waits or runs in the copy can run again
  after you have gone back, such as a reboot.

Here the new version is 0.3.0:

```console
$ sudo -u meshi meshi database backup /var/backups/meshi/before-the-update.db
$ sudo apt install ./meshi_0.3.0_amd64.deb
```

This is with the package; a meshi that runs is started again with the new
version. With dnf the second line is `sudo dnf install
./meshi-0.3.0-1.x86_64.rpm`. Name the version here: with the old package
beside the new one, a `*` would mean both. When you have changed
`/etc/meshi/meshi.env` and the new package has another one, apt asks which
to take: `N` keeps yours, and all that it says goes on to hold. dnf keeps
yours without asking, and puts the new one beside it as
`meshi.env.rpmnew`. The other two ways have their line about updates above.

In a script nobody can answer apt. It then stops at that question: the package
is half installed, and the old meshi goes on running. This keeps your file
without a question:

```console
$ sudo apt-get install -y -o Dpkg::Options::=--force-confold ./meshi_0.3.0_amd64.deb
```

Where apt has stopped already, `sudo dpkg --force-confold --configure -a` ends
the update in the same way.

**How people sign in stays as it is.** A database from before `--sign-in`, up
to v0.1.0-rc.5, goes on with its shared tokens, also when it is moved or put
back from a backup, and an `auth.yaml` goes on to count. [One
line](#from-shared-tokens-to-people) takes such a meshi over to people with a
second factor.

**What else changes** depends on the release that you have. [Upgrade](#upgrade)
has a part for each, and what they say holds here too. One thing from there: after
an update from v0.1.0-rc.4 or older, look at a server again before you [keep its
data](hosts.md#keeping-the-data).

**To go back**, stop meshi, put the older version in its place, have that
one restore the copy, and start it. When that version does not know
`--sign-in`, as v0.1.0-rc.5 and older ones do not, take the flag out of
`/etc/meshi/meshi.env` or `compose.yaml` before the start, or it ends with
`flag provided but not defined`. People then sign in as they did before the
update. Tokens that the older version makes go on after the next update:
empty their files then. Here the older version is 0.2.0:

```console
$ sudo systemctl stop meshi
$ sudo apt install --allow-downgrades ./meshi_0.2.0_amd64.deb
$ sudo ls /var/lib/meshi
$ sudo -u meshi meshi database restore /var/lib/meshi/meshi.db.for-v0.2.0-20270112T101500Z
$ sudo systemctl start meshi
```

apt asks about a changed `/etc/meshi/meshi.env` here too, and in a script it
stops there, with meshi stopped. The same option as for the update, `-o
Dpkg::Options::=--force-confold`, keeps your file, and the same line ends what
has stopped. With dnf the second line is `sudo dnf downgrade
./meshi-0.2.0-1.x86_64.rpm`. With Docker Compose:

```console
$ docker compose stop
$ docker run --rm -v meshi_data:/data busybox ls /data
```

Then write the older tag into `compose.yaml`, and go on with the name of
the copy:

```console
$ docker compose run --rm meshi database restore /var/lib/meshi/meshi.db.for-v0.2.0-20270112T101500Z
$ docker compose up -d
```

What you have then is the state from right before the update:

- **What has changed since then is lost**: new accounts, notes, users, the
  history, decisions about disks, logins of servers. `database restore`
  keeps the database until now as `meshi.db.before-<time>`. When you update
  again, the newer version can restore that one.
- **What the older version does not know is gone**, also what an account
  says with it. Where it does not know that an account [wants its servers in
  the rescue system](accounts.md#servers-that-wait-in-the-rescue-system), the
  hosts that were `Pending` for that alone are `Available` again as soon as it
  starts, whatever their servers run. Leave those alone after it that nobody
  is to use. It moves no [new server](accounts.md#new-servers-by-themselves) either.
- **The servers are as they are**, and meshi finds them again. It does not
  know what the newer version has done with them. So let installs end, or
  cancel them and wait for their cleanup, before you go back, and [start
  the servers from their
  disks](hosts.md#a-server-that-waits-in-the-rescue-system) that wait in
  the rescue system. Keys that meshi has registered at an ISP stay there.
- **Servers left alone (`hold`) or installed since the update** are not marked any
  more. Note them before you go back, and leave them alone again after it. Where
  their account has [acquisition](accounts.md#acquisition) or `auto`
  inspections, the older version may log in to them as soon as it starts.
- **After `database rotate-key`**, the copy needs the key file from before
  that ([a new key](#give-the-database-a-new-key)).

v0.1.0-rc.2, v0.1.0-rc.3 and v0.1.0-rc.4 open each other's databases, so a
copy named for v0.1.0-rc.4 can be of any of them. Restore it with the one
that you had. An older one of them drops what it does not know: v0.1.0-rc.2
shows the hosts that wait for a decision about their disks as `Available`,
loses these decisions, and ends an install under way without its cleanup.

### Give the database a new key

When the key may be in other hands, make a new one. (With PostgreSQL it [takes
two runs](#a-new-key-with-postgresql).)

```console
$ meshi database rotate-key
```

meshi puts the new key in front of the old one in the key file, encrypts
every secret with it, and then removes the old key. When it is
interrupted, the key file has both keys, the database opens, and the next
`rotate-key` finishes the work. Two things stay with you:

- Copy the new key file to where you keep the old one, and keep the old
  one as long as you keep backups from before: they need it.
- Who has the old key and an old copy of the database still reads what is
  in that copy. Change the ISP credentials as well when that may be so.

Give every database a key file of its own. The command removes every key
that this database does not need, and another one could need it.

### When the key is lost

The key file `meshi.db.key` opens the secrets in the database. When it is
gone, with every copy of it, nobody can read them again, and meshi does
not start. Everything else is still there: the servers, their notes,
prices, labels and history, the accounts, the profiles and the users.
`meshi database forget-key` gives the secrets up and keeps the rest, and
then you enter the credentials again. (With PostgreSQL, where every machine
has a copy of the key, [begin there](#when-the-key-is-lost-with-postgresql).)

**How you notice.** meshi does not start, and [its
log](#without-kubernetes) ends with one line:

```
meshi: the key file /var/lib/meshi/meshi.db.key is missing, and the database holds secrets sealed with the key 1f0c9a3e: put the key file back from its backup. Only when no copy of the key is left: see 'meshi help database forget-key'
```

Or the line says that the key is `not in the key file`, or that the file
`holds no key` or has a line that is `not a key`: there is a file, and it
is another one, or damaged. A meshi that runs has read the key when it
started, and goes on without the file. `meshi database check` tells you
then.

**Look for the key first.** Most often it is only in another place, and
nothing is lost:

- Does meshi still run? Then leave it running until you have looked: it
  works as before as long as nobody stops it.
- Which file does meshi read? `--database-key-file` names it, with the
  package in `/etc/meshi/meshi.env`. The name may be wrong, or the disk
  or the volume with the file not mounted.
- Is there a copy? In `/root/meshi-keys` or the directory `keys`, if you
  made the backup as [above](#back-up-and-restore), in the backup of the
  machine, or on the machine where this meshi ran before.
- Is it the right one? The message and `meshi database check` name the ID
  of the key that the database needs. A copy from before `meshi database
  rotate-key` is another key. `forget-key` says which keys a file has.
- Does the message name a line that is `not a key`? One such line is
  enough, and meshi does not read the file, also when the key is intact in
  another line. Put `#` before that line, and start meshi. A whole key has
  44 characters, and the last one is `=`.

Put the file back in its place, for the user who runs meshi (`chown`, and
`chmod 600`), and start meshi. That is all.

**What is lost without it**, and what stays:

| Gone | Stays |
|---|---|
| the accounts' credentials at the ISP | the accounts and their settings |
| the SSH keys that meshi made or you gave it, and the SSH passwords | the servers, with notes, labels, prices, dates and history |
| the password or the key of a server with a login of its own | which user, port and host key that login has |
| the machine configuration of an install of Talos that waits or runs | the server and its decision; that install fails, and you ask for it again with the file |
| passwords, authenticator apps and recovery codes of local users | the users, their roles and emails |
| the client secrets of identity providers | `auth.yaml` |
| the sessions: everybody signs in again | the shared tokens, which are files |

The servers themselves go on as they are. Nothing restarts, and meshi
asks the ISP for nothing before it has credentials again.

**Step by step:**

1. Stop meshi, and run the command at a terminal. With the package:

   ```console
   $ sudo systemctl stop meshi
   $ sudo -u meshi meshi database forget-key
   ```

   With Docker Compose:

   ```console
   $ docker compose stop
   $ docker compose run --rm meshi database forget-key
   ```

   With the binary, `meshi database forget-key --database
   "sqlite:$HOME/meshi/meshi.db"`.

2. Read what it says. It lists by name what is lost: each account, each
   server with a login of its own or an install of Talos, each user, each
   client secret. Nothing has changed yet. When it is right, type `forget`.

   The command refuses when the key file has the key, also when another
   line of the file is damaged, when it belongs to another database, and
   when a file beside it has the key. It refuses too when such a file may
   have the key and the user who runs meshi has no right to read it. Read
   what it says about the file then, before you move anything away.

3. Now meshi has a new key in `meshi.db.key`. Copy the file to where you
   keep such things, [apart from the backups](#back-up-and-restore) of the
   database. Keep what the command printed too: it is the list for the
   next steps.

4. Start meshi: `sudo systemctl start meshi`, or `docker compose up -d`.

5. Sign in. A shared token, if you have one, works as before: `meshi token
   show admin`. A person with a password needs a new one, also `admin` of a
   meshi without an `auth.yaml`, and for the first of them you make it on the
   machine (`sudo meshi …` with the package):

   ```console
   $ meshi user reset-password admin --reason "the key of the database was lost"
   ```

   It prints a password for one sign-in. The other users show **No
   password** in the UI, where a user-admin resets them. Who had an
   authenticator app sets it up again.

6. Give each account new credentials. It shows `SecretNotFound` until
   then. Make them at the ISP, a new API token or a new web service
   password, and enter them with **Edit** and [**Rotate
   credentials**](accounts.md#rotating-credentials). A sync starts at once.

7. Give each account a new SSH key with [**New key…**](accounts.md#a-new-key),
   and its SSH password if it had one. The servers still have only the old
   public key. Add the new one to their `authorized_keys` where meshi is
   to log in; an install and the rescue system take the new key by
   themselves.

8. For a server with [a login of its
   own](hosts.md#a-server-with-a-login-of-its-own), set that login again:
   until then meshi cannot log in there, and says so at its next look.
   Write a provider's client secret with `meshi secret set`, as when you
   set it up.

**Afterwards at the ISP.** The old credentials still work there, and
whoever finds the old key and an old copy of the database can read them.
So delete the old API tokens, and change the web service password if you
have not yet. The command names the public keys that meshi had put there:
delete them when no server needs them any more, and take the old line out
of the servers' `authorized_keys`.

**Servers in the middle of something.** The command names them. meshi
cannot log in any more to a server that [waits in the rescue
system](hosts.md#a-server-that-waits-in-the-rescue-system), and says so at
the host: move it there again once the account has its new key. An
operation that was under way when meshi stopped cannot go on. Most end as
failed at once. An install, or anything else with several steps, tries for
some time first, and until then the account takes no new SSH key: wait for
it, or cancel it. Look at that server then, as an install may have left it
in the rescue system.

**Only a backup is left**, and its key is gone. `meshi database restore`
refuses such a backup. Put it in the place of the database yourself, and
then go on with the steps above. With the package:

```console
$ sudo systemctl stop meshi
$ sudo -u meshi mkdir -m 700 /var/lib/meshi/before
$ sudo -u meshi sh -c 'mv /var/lib/meshi/meshi.db* /var/lib/meshi/before/'
$ sudo -u meshi cp /var/backups/meshi/meshi-2026-12-17.db /var/lib/meshi/meshi.db
$ sudo -u meshi meshi database forget-key
```

**One of several keys.** The key file can hold more than one key, such as
after an interrupted `rotate-key`. When one of them is lost, only what
that one had encrypted goes, and the key file stays as it is.

**When the key turns up after all.** `forget-key` keeps the database until
then beside it, as `meshi.db.before-<time>`. Stop meshi, add the line with
the old key to the key file, below the new one, and restore that copy with
`meshi database restore`: all of it is there again, as it was then. What
you have changed since is not in it. The database until this moment is
kept in the same way. Delete the copies when you do not need them any
more.

### What you do with kubectl elsewhere

There is no API server, so `kubectl`, GitOps and manifests do not work
here. What the rest of the documentation does with them goes like this:

| | Without Kubernetes |
|---|---|
| list and read accounts, hosts and OS profiles | the UI, or the [API](api.md) |
| create and change an account, its credentials, its SSH key or password; pause it; sync it now (the `sync-requested` annotation) | the UI, or the [API](api.md#accounts) |
| ask for an operation with an annotation, or cancel it | the UI, or the [API](api.md#hosts) |
| make a Secret yourself and name it in an account (**Use an existing Secret**, `existingSecret`) | not yet; give the credentials and the SSH key to the UI or the API, which keep them |
| label a host, put it in maintenance, describe it, set its price and date, archive or delete it | the UI, or the API |
| give a server [a login of its own](hosts.md#a-server-with-a-login-of-its-own) | the UI, or the [API](api.md#a-login-for-one-server), which keep the password or the key |
| write OS profiles | the UI, or the [API](api.md#os-profiles) |
| read an object's events | the host's history in the UI; for accounts too, meshi's log with `--zap-log-level debug` |
| read, make or change an API token | `meshi token show admin`, `meshi token rotate admin`; or its file, above |
| change `auth.yaml` in the ConfigMap | the file that `--auth-config` names; meshi reads it again every 10 seconds |
| manage users, role bindings and sessions | the administration pages or the API, for a person with `user-admin` |
| read the first administrator's one-time password (the Secret `meshi-auth-bootstrap`) | `meshi user initial-password` |
| write the client secret of an identity provider (`clientSecretRef`) | `meshi secret set NAME KEY < file` |
| reset a person's password or second factor with an annotation | `meshi user reset-password NAME --reason WHY`, with `--reset-mfa` for the second factor; a user-admin resets others in the UI |
| let a disabled or inactive user in again when nobody can sign in | `meshi user enable NAME` |
| delete the keyring and the sessions | `meshi keyring rotate` |
| clear the recorded SSH host key of a server that was installed again | `meshi host forget-key NAMESPACE/NAME`; for a server with a login of its own, set that login again in the UI |
| set an account's `url` | not yet |
| keep accounts, hosts' settings and role bindings in git, or edit any object as YAML | not yet; a script can use the API |

### Sign-in for people

A meshi with a database of its own begins with [an account for a
person](#the-first-sign-in), a password and the code of an app. There is no
file with settings for that. The flag `--sign-in` says something else:

| `--sign-in` | How people sign in |
|---|---|
| `two-factor` | with a password and the code of an app. A new meshi does this without the flag |
| `password` | with a password alone, which then has at least 15 characters. meshi warns of it at each start |
| `token` | with the shared tokens `admin` and `viewer`, which meshi makes. Nobody has an account of their own |

An `auth.yaml` of your own ([below](#an-authyaml-of-your-own)) says it in the
place of the flag, and so does `--auth-mode none`. meshi refuses the flag
beside them.

**The database notes it.** When a new database is made, it notes whether
people or tokens are the way to sign in. So the next start without the flag
does the same, and so does the database at another place, or a backup that
is put back.

- `two-factor` is noted, and holds from then on, also without the flag.
- `password` holds only while the flag is there. Without it, the next
  sign-in asks for an app again. So a second factor that somebody has turned
  off is never off by surprise, as after a restore.
- `token` is noted with a new database. On one whose people have accounts it
  holds only while the flag is there, and afterwards they are there as
  before. Where only the note says `token`, and no flag, the log has a WARNING
  at each start: it may come from a first start with an address in the
  network.
- **A database from before the flag** notes nothing, and stays with its
  shared tokens. The same is true for one that began with an `auth.yaml`,
  `--auth-mode none` or `--tokens-dir`: without them it has tokens. It asks
  for people with `--sign-in=two-factor`.

#### Turning the second factor off

A password alone is all that then stands between a stolen password and your
servers, so turn it off only where meshi is on one machine that is yours.

- **With the package**: `/etc/meshi/meshi.env` has the line as a comment.
  Take the `#` away. Of several lines `MESHI_ARGS=` the last one counts,
  alone, so put flags that you have already into the same line. Then run
  `sudo systemctl restart meshi`:

  ```
  MESHI_ARGS=--sign-in=password
  ```

- **With Docker Compose**: `compose.yaml` has the line as a comment below
  `command:`. Take the `#` away, and run `docker compose up -d`.
- **With the binary, or one container**: add the flag to the command line.
- **With [PostgreSQL](#with-postgresql)**, on every machine: each meshi goes by
  its own flags. Where they have an `auth.yaml`, that says it in the place of the
  flag, with `local.mfa.required: false`.

Who has an app already is still asked for its code. This takes the app away,
and prints a one-time password:

```console
$ meshi user reset-password admin --reset-mfa --reason "no second factor here"
```

Without a phone at the first sign-in, start with the flag, and take it out
later: the next sign-in then sets up the app, and sessions that began
without a code end. There is no button for all this in the UI: who has
taken over an administrator's session must not turn it off.

#### From shared tokens to people

An installation from before, with its shared tokens, goes over with one line:
`--sign-in=two-factor`, in the same places as above. The UI names it to
whoever is there with the admin token. At its next start meshi
makes the account `admin`, and you go on as at [the first
sign-in](#the-first-sign-in). The database notes it, so you can take the line
out again after that start. The tokens go on for scripts. When none needs
them, empty the files `tokens/admin` and `tokens/viewer`: they open meshi
without a second factor.

With [PostgreSQL](#with-postgresql) do it on every machine, as each meshi reads
the note when it starts. The tokens are in the database there. To end them, run
`sudo meshi token rotate admin` and `sudo meshi token rotate viewer`, and give the
new ones to nobody.

A database with an account that can manage access already, as from an
`auth.yaml` that you no longer use, gets no `admin`. That person signs in with
their password. When their role came from `local.bootstrap` of a file up to
v0.1.0-rc.5, start the new version once with that file before you go over:
it gives them the role for good ([an administrator that an older meshi
made](authentication.md#an-administrator-that-an-older-meshi-made)). If you
have gone over already, do it now: the log says `No user here can manage
access` at each start, and so does `meshi user initial-password`. When the file
is gone, write [one](#an-authyaml-of-your-own) with that person's name in
`local.bootstrap.username`.

#### A token for a script

A script signs in with a shared token, as before. Where people have accounts,
meshi has made none, and `meshi token show admin` says so. This makes one, and
prints it:

```console
$ meshi token rotate admin
$ meshi token show admin
```

Whoever has the token can do what the role `admin` can, without a password
and a second factor, over the API and on the sign-in page. A script that only
reads needs `viewer`. A script that sets up machines, old and new versions of
meshi, can ask for both in one line; the first part works where there is a
token already:

```console
$ TOKEN=$(meshi token show admin || { meshi token rotate admin >/dev/null && meshi token show admin; })
```

A meshi that runs takes a new token within 5 seconds. Until then it can answer
`401`, so let the script try again.

With `--tokens-dir` the tokens are in a directory of yours. meshi makes none
there. Where people have accounts the tokens in it work too, and an empty
`--tokens-dir=` means that there are none. A new database begins with people
then, also without `--sign-in`.

#### In the network without HTTPS

A password that goes over `http` can be read by whoever is on the way. So a
new meshi that other machines may reach as it is, with an
`--api-bind-address` other than `127.0.0.1`, or with a name in
`--allowed-hosts`, begins with the shared tokens, as before. At each start
its log says why, and what to do:

```
WARNING: no second factor: the shared tokens are the way to sign in, because meshi listens on 192.0.2.10:8080, an address in the network, and http does not keep a password from the network. For accounts with a second factor, put HTTPS in front of meshi, and say in an auth.yaml how people sign in (--auth-config; docs/install.md, "Sign-in for people")
```

- A tunnel needs nothing of this: with `ssh -L 8080:127.0.0.1:8080
  <machine>`, meshi stays on `127.0.0.1`, and people sign in through the
  tunnel.
- In a container meshi has to listen on all addresses, and begins with
  people all the same. They sign in at `127.0.0.1`, `localhost` and `[::1]`
  only, with any port. Under another name or address the sign-in page says
  so, and how to get there. So when you publish the port to the network, take a token, or
  put HTTPS in front.
- With `--sign-in=two-factor` meshi begins with people on `0.0.0.0` too, and
  they sign in from the machine itself or through a tunnel. On an address
  that is not this machine's own it refuses the flag.
- A database whose people have accounts already, and that you move to an
  address in the network: there the tokens are the way in, and meshi makes
  them if there are none. The accounts are there again as soon as meshi
  listens on `127.0.0.1` or has an `auth.yaml` with `https`.
- A meshi that began in the network, and that you move to `127.0.0.1`: the
  tokens stay the way in. The log says so at each start, until you start it
  once with `--sign-in=two-factor`, or for good with `--sign-in=token`.
- An address that meshi cannot listen on, as with a typing mistake, decides
  nothing: meshi ends before it makes a database or a token.

#### An auth.yaml of your own

`--auth-config` works as on Kubernetes: local users, the first
administrator, two-factor authentication, identity providers, role
bindings, sessions and the audit log. You need it for an address with HTTPS,
for an identity provider, and for every setting that is not the usual one.
[Docker Compose with HTTPS](#docker-compose-with-https) has it all in its
files. Elsewhere, write an `auth.yaml` that only the user who runs meshi, or
`root`, can change. This one does what a new meshi does without a file:

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: http://localhost:8080
local:
  enabled: true
  bootstrap:
    username: admin
```

`publicURL` is the address that people open in the browser. `http` works
for this machine only; with a web server in front it is its `https://`
address.
[Authentication](authentication.md#authyaml-without-the-charts-values) has
the rest, identity providers and role bindings among it.

With the binary, start meshi with the file:

```console
$ meshi --database "sqlite:$HOME/meshi/meshi.db" --auth-config "$HOME/meshi/auth.yaml"
```

With the package, put the file where the service can read it:

```console
$ sudo install -o root -g meshi -m 0640 auth.yaml /etc/meshi/auth.yaml
```

Name it in `/etc/meshi/meshi.env`, and run `sudo systemctl restart meshi`:

```
MESHI_ARGS=--auth-config=/etc/meshi/auth.yaml
```

With `compose.yaml`, make a directory `auth` beside it with the file in it. The
user of the container has to read both, and there is no secret in them:

```console
$ mkdir -p auth && mv auth.yaml auth/
$ chmod 755 auth && chmod 644 auth/auth.yaml
```

Add a flag under `command:` and a line under `volumes:`, and run `docker compose
up -d`:

```yaml
    command:
      - --api-bind-address=:8080
      - --auth-config=/etc/meshi/auth/auth.yaml
    volumes:
      - data:/var/lib/meshi
      - ./auth:/etc/meshi/auth:ro
```

Mount the directory and not the file: meshi reads a changed `auth.yaml` again, and
a single file would stay the old one. With SELinux, write `:ro,z`.

A meshi whose people sign in already goes on with them: `admin` signs in with
the same password and the same app, and has the same rights. When there is
nobody yet, meshi makes the user whom `local.bootstrap` names, and `meshi user
initial-password` prints their one-time password. Open
`http://localhost:8080`; `127.0.0.1` with the same port works too ([sign-in
over http](authentication.md#sign-in-over-http)). Take `--sign-in` out when
you name a file: meshi refuses the two together.

For people on other machines, a web server with a certificate has to be
in front, on the same machine. With [Caddy](https://caddyserver.com/) this
is the whole Caddyfile:

```
meshi.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

`publicURL` is `https://meshi.example.com` then, and meshi gets two flags
more: `--allowed-hosts=meshi.example.com`, so that it answers for that
name only, and `--trusted-proxies=127.0.0.1/32`, so that it takes the
address of a client from Caddy. The settings file of the package has this
line as an example.

The client secret of an identity provider goes into the database from a
file or a pipe, under the names that its `clientSecretRef` has:

```console
$ meshi secret set meshi-idp-corp client-secret < client-secret.txt
```

With `--auth-config` meshi makes no tokens, and takes those that are in
the directory `tokens` beside the database. `meshi token
rotate admin` makes one where there is none.

When you take the file away again, the database decides, as
[above](#sign-in-for-people): one that has noted people asks for a password
and a code, on this machine only, and another one for a token.

### What is missing so far

- A way for the lines with "not yet" above.
- The Helm chart with a database, for a cluster whose API meshi may not
  use.
- A way to move from Kubernetes to a database, from a file to a server, or back.
- An apt and a yum repository.

The [roadmap](roadmap.md#soon-a-database-instead-of-kubernetes) has the
order.

## With PostgreSQL

meshi can also keep everything in a database on a PostgreSQL server, in the
place of the [file](#the-files). Then several meshis, each on a machine of its
own, work on one database. Everybody can be sent to any of them. One of them,
the leader, syncs the accounts and runs the operations. When its machine dies,
another one takes over after about a minute and a half.

**Take the file when in doubt.** It needs no other program, a backup is one
command, and one machine with meshi is enough for most: when it is down, your
servers go on, and only meshi is away. PostgreSQL is for you when

- people have to reach meshi also while one of its machines is down, or is
  being updated, or
- a team of yours runs PostgreSQL already, with backups and a standby that
  somebody looks after.

It is not faster. Each write goes to the server and back several times, so the
database has to be on the same site as meshi. And with one PostgreSQL server
beside two meshis, that server is the part that must not fail.

A new database begins empty. There is no way yet to move from a file, or from
Kubernetes, to a server.

| | |
|---|---|
| The server | PostgreSQL 15 or newer. meshi's tests run on 15 and on 19 |
| The role | owns meshi's database, and has no other right. It needs no extension |
| The way there | TLS, with a certificate that meshi can check |
| On each machine | meshi, of the same version everywhere, and copies of three small files: the settings, the password, the key. With a CA of your own, its certificate too |

meshi asks the server which one it is, with the functions `pg_control_system()`
and `pg_walfile_name()`. That is how it notices that a standby has taken over
or that a backup was put back. PostgreSQL lets every role call them. Some
providers do not, and their servers cannot be used: the start ends with `the
server does not say which one it is`.

### The role and the database

An administrator of the server does this once, in `sudo -u postgres psql` on
the server's machine:

```sql
CREATE ROLE meshi LOGIN;
CREATE DATABASE meshi OWNER meshi ENCODING 'UTF8' TEMPLATE template0;
REVOKE CONNECT, TEMPORARY ON DATABASE meshi FROM PUBLIC;
```

The last line keeps the other roles of the server out. They could read nothing
in the database, but who may connect to it can keep a meshi from starting.

Then give the role a password, there too. psql asks for it, so that it is in no
history and in no log:

```
\password meshi
```

The server has to listen to the machines that run meshi, with TLS, and has to
let the role in. In `postgresql.conf` that is `listen_addresses` and `ssl =
on`, and in `pg_hba.conf` a line like this, with the network of those
machines:

```
hostssl  all  meshi  192.0.2.0/24  scram-sha-256
```

Then restart the server, as with `sudo systemctl restart postgresql`: to read
its files again is not enough for `listen_addresses`.

`all` stands for the databases, and `meshi` for the role. A
[restore](#back-up-and-restore-with-postgresql) goes into a database of another
name for a while. In the databases of others the role has no rights.

Its certificate has to have the name in it that you write into the URL, here
`db.example.com`, and to be from a CA that the machine trusts. The name is in its
`subjectAltName`: one in the CN alone does not count. When it is from
a CA of your own, meshi needs the file with the CA's certificate
([the URL](#the-url-of-the-database)).

### The first machine

Install [the package](#with-a-package), and do not start meshi yet. Write the
password into a file that only the service can read. The first line makes the
file, and in the second you type the password, and nothing else:

```console
$ sudo install -o meshi -g meshi -m 0600 /dev/null /etc/meshi/db-password
$ sudoedit /etc/meshi/db-password
```

In `/etc/meshi/meshi.env`, change the two settings to these. The file has them
as an example:

```
MESHI_DATABASE=postgres://meshi@db.example.com/meshi
MESHI_ARGS=--database-password-file=/etc/meshi/db-password --database-key-file=/var/lib/meshi/meshi.key
```

When the server has a standby, the URL has to name [both](#the-url-of-the-database),
or a name that always leads to the primary. Otherwise meshi does not find the
standby after it [has taken over](#when-another-server-takes-over).

Start meshi:

```console
$ sudo systemctl enable --now meshi
$ sudo meshi user initial-password
```

The first start makes the tables in the empty database, and the key file. From
here on it is as at any [first sign-in](#the-first-sign-in): on that machine,
or through a tunnel, sign in as `admin`. Then look at the database:

```console
$ sudo meshi database check
```

It says which server this is, how the way there is protected, when a write is
safe, which meshis are connected, and what is wrong, if anything is.

**Copy the key file now**, to a place apart from the backups of the database.
The key opens the credentials in it. It is in no backup, and [without it they
are lost](#when-the-key-is-lost-with-postgresql):

```console
$ sudo install -d -m 0700 /root/meshi-keys
$ sudo cp -p --backup=numbered /var/lib/meshi/meshi.key /root/meshi-keys/
```

An older copy that is there stays, as `meshi.key.~1~` and so on. Keep each of them as
long as you have a backup of the database from its time.

**Without the package** it is the same, with these two settings as the flags
`--database`, `--database-password-file` and `--database-key-file`. In a
container, the user of the image, 65532, has to own the two files, and the one
with the key is in a volume.

### A second machine

Each further machine gets the same version of meshi and copies of
`/etc/meshi/meshi.env`, `/etc/meshi/db-password` and
`/var/lib/meshi/meshi.key`. Bring the files there in a way that nobody else can
read, such as `scp`. The last two have to belong to the user `meshi`:

```console
$ sudo install -o root -g meshi -m 0640 meshi.env /etc/meshi/meshi.env
$ sudo install -o meshi -g meshi -m 0600 db-password /etc/meshi/db-password
$ sudo install -o meshi -g meshi -m 0600 meshi.key /var/lib/meshi/meshi.key
$ sudo systemctl enable --now meshi
```

When `meshi.env` names a file with the CA's certificate, that goes to the same
place too, before the last line: `sudo install -o root -g root -m 0644 db-ca.pem
/etc/meshi/db-ca.pem`. The files in `sslcert` and `sslkey` go there as well, the
second one for the user `meshi` alone.

Then delete the copies that you have brought. `sudo meshi database check` names
both machines now, on each of them.

**The key file has to be there before the first start.** Without it, or with
another key, meshi ends, changes nothing, and says which key it needs:

```
meshi: the database has secrets under the key 1f0c9a3e, and the key file /var/lib/meshi/meshi.key does not exist: copy the key file of another meshi on this database there, or put it back from its backup. Only when no machine and no backup has a copy of the key: see 'meshi help database forget-key'
```

A machine that has a key file, and finds the database empty, makes the tables
in it and warns: `the database was empty, and the key file was there before`.
That is right for a new database whose key you have brought. Otherwise the URL
names the wrong database: stop meshi, and look at the name.

### One address for several machines

People open one address, and a balancer sends them to a meshi that is ready. It
has the certificate for that address. This is a whole configuration for
[HAProxy](https://www.haproxy.org/), in `/etc/haproxy/haproxy.cfg`:

```
defaults
    mode http
    timeout connect 5s
    timeout client 60s
    timeout server 60s
    timeout check 5s

frontend meshi
    bind :80
    bind :443 ssl crt /etc/haproxy/meshi.example.com.pem
    http-request redirect scheme https unless { ssl_fc }
    option forwardfor
    use_backend running if { nbsrv(ready) eq 0 }
    default_backend ready

backend ready
    option httpchk GET /readyz
    default-server check inter 2s fall 2 on-marked-down shutdown-sessions
    server one 192.0.2.11:8080
    server two 192.0.2.12:8080

backend running
    option httpchk GET /healthz
    default-server check inter 2s fall 2
    server one 192.0.2.11:8080
    server two 192.0.2.12:8080
```

- **[`/readyz`](#is-meshi-ready)** says whether a meshi can serve people. One
  that cannot reach the database gets nobody until it can again, and its open
  [terminals](#terminals-on-hosts) end.
- **The second group** is for the time when no meshi is ready, as while the
  database is away. People then get meshi's own answer, which says what is
  wrong, and see what it has read before. Its `/healthz` only says that the
  program runs. For a program that watches over meshi, ask
  `https://meshi.example.com/readyz`: it says `not ready` then.
- **Between the balancer and meshi there is no TLS**, as meshi has none. So
  that network has to be yours alone, and a firewall on each machine lets only
  the balancer reach port 8080. Otherwise put a web server with a certificate
  on each machine, in front of a meshi that stays on `127.0.0.1`.

meshi has to answer in the network then, and to know the address that people
open. Write an `auth.yaml`, the same on every machine:

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com
local:
  enabled: true
  bootstrap:
    username: admin
```

```console
$ sudo install -o root -g meshi -m 0640 auth.yaml /etc/meshi/auth.yaml
```

Name it in `/etc/meshi/meshi.env`, with the address of the balancer behind
`--trusted-proxies`. All flags stand in one line:

```
MESHI_ARGS=--database-password-file=/etc/meshi/db-password --database-key-file=/var/lib/meshi/meshi.key --auth-config=/etc/meshi/auth.yaml --api-bind-address=:8080 --allowed-hosts=meshi.example.com --trusted-proxies=192.0.2.10
```

Restart meshi on each machine. Who has signed in as `admin` before does so here
too, with the same password and the same app. What is in the database is the
same for all machines: people, passwords, apps, sessions, tokens. What is in
`auth.yaml` and in the flags is not, so change it on every machine. What the UI
shows of these settings is that of the meshi which has answered.

**Behind a balancer you need the `auth.yaml`.** Without one nobody signs in there
with a password, as [http does not keep one from the
network](#in-the-network-without-https):

- With `--api-bind-address=:8080`, a database whose people have accounts keeps
  them. They sign in on the machine itself or through a tunnel, and not at the
  address of the balancer. There are no shared tokens until you make one with
  `sudo meshi token rotate admin`.
- With the machine's own address, such as `192.0.2.11:8080`, the shared tokens
  are the way in, for whoever has them, and meshi makes them if there are none.
  So it is too when the first start of all was in the network already. They are in
  the database, one pair for all machines: `sudo meshi token show admin` prints the
  same on each. On such an address `--sign-in=two-factor` is refused.

### The URL of the database

`postgres://<role>@<host>:<port>/<database>`. Without a port it is 5432, and
without a role `meshi`. A server's socket is
`postgres://meshi@%2Frun%2Fpostgresql/meshi`. Several servers, of which one
takes writes, have commas between:
`postgres://meshi@db-1.example.com,db-2.example.com/meshi`. meshi goes to the
one that takes writes, also after another one has taken over.

These may stand behind it, after a `?`, with `&` between:

| Parameter | |
|---|---|
| `sslmode` | `verify-full` is the default: TLS, and the server's certificate has to be right, with its name. `verify-ca` does not look at the name, so it needs an `sslrootcert` with a CA of your own: from the others anybody can have a certificate. `require` checks no certificate, and `disable` is without TLS: with these two, whoever is between meshi and the server can read and change everything, and meshi warns of it at each start. On the same machine, by a socket or `127.0.0.1`, there is no TLS without `sslmode` |
| `sslrootcert` | a file with the certificates of the CAs that meshi trusts here, in the place of those of the system. meshi reads it when it starts |
| `sslcert`, `sslkey` | files with a certificate of the role and its key, to sign in with these in the place of a password |

Every other one is refused, also `sslmode=prefer` and `allow`, with which a
connection can go on without TLS. Name files with their whole path. In a role,
a password or a file name, some characters have to be written with a `%`, such
as `@` as `%40`.

**The password** has one of these places:

- **A file**, which `--database-password-file` names. meshi reads it for every
  new connection, so a new password needs no restart.
- **The URL in `$MESHI_DATABASE`**, `postgres://meshi:<password>@…`, for
  containers that get their settings so. Do not write it into
  `/etc/meshi/meshi.env`. meshi refuses `--database` with a password in it, as
  everybody on the machine can see the flags of a program.

meshi takes nothing from the variables of PostgreSQL's own programs, such as
`PGPASSWORD` and `PGSSLMODE`, nor from `~/.pgpass`. No log and no message of
meshi's has the password: they name the database as
`postgres://meshi@db.example.com:5432/meshi`, and no parameter.

**An old password on the server** may be stored there as MD5. Over TLS with a
checked certificate meshi signs in with it, and otherwise refuses. PostgreSQL
is giving MD5 up, so renew it: in psql, `SET password_encryption =
'scram-sha-256';`, and then `\password meshi`.

**A server that does not ask for the password**, as with `trust` or `peer` in its
`pg_hba.conf`, may be anybody's who has taken its address. So when meshi has a
password, and no certificate says who the server is, it does not go on. When the
server is meant to ask for nothing, as a socket on the same machine, give meshi no
password. With a checked certificate `sudo meshi database check` tells of it.

### Commands with PostgreSQL

[meshi's commands](#commands) are the same, with `sudo meshi …` on any of the
machines, whether a meshi runs there or not. Each opens the database itself, and
every meshi hears of what it writes. Four differ:

- `database backup` and `database restore` change nothing. They print the lines
  for [PostgreSQL's own programs](#back-up-and-restore-with-postgresql), for
  your database.
- `database rotate-key` takes [two runs](#a-new-key-with-postgresql), as every
  machine needs the new key before one of them uses it.
- `database forget-key` works [while no meshi is
  connected](#when-the-key-is-lost-with-postgresql), and keeps no copy of the
  database. When the key file of one machine is gone, copy it from another one:
  that is no lost key.

No command makes the tables, or brings them up to date. With an empty or an
older database it says to start the service first. The line for the [audit
log](security.md#the-audit-log) of what a command has changed is on its standard
error, on the machine where you type it, and in no meshi's log.

In a container, or where there is no `/etc/meshi/meshi.env`, a command needs
the flags of the server: `--database` or `$MESHI_DATABASE`,
`--database-password-file`, `--database-key-file`, and `--auth-config` if there
is one. Run it as the user whom the key file belongs to, or as root, who then
goes on as that user.

### Update with PostgreSQL

1. Make a [backup](#back-up-and-restore-with-postgresql). meshi makes no copy
   of a database on a server before it brings it up to date.
2. Install the new version on one machine, as [with the
   package](#update-and-go-back). It starts again, and brings the tables up to
   date if they have to be. People are on the other machine meanwhile.
3. Do the same on each other machine, right after it.

When the tables have changed, the older meshis stop working at once: they store
nothing more, end, and say `a newer meshi … has taken it over: update this
one`. The update of their package starts them again. When nothing has changed,
old and new ones work side by side. When it was the tables, the log of the first
new one says so: `brought the tables of the database up to date; every older
meshi on it ends now, and needs this version too`.

An update of the tables waits for whatever else uses them, for a minute. A
`pg_dump` that takes longer, or a psql that somebody has left open in a
transaction, makes it fail. The log names that session, nothing has changed,
and the service tries again.

**To go back**, stop every meshi, put the older version in its place on each
machine, and [restore the backup](#back-up-and-restore-with-postgresql) from
before the update. What has changed since then [is lost, as with a
file](#update-and-go-back). An older meshi refuses the database of a newer one.

### Back up and restore with PostgreSQL

**Back up** with `pg_dump`, at any time, while meshi runs. It must not be older
than the server, and it asks for the password of the role. For a script,
PostgreSQL's programs read it from `~/.pgpass`:

```console
$ pg_dump --format=custom --file=meshi.dump 'postgres://meshi@db.example.com:5432/meshi?sslmode=verify-full&sslrootcert=system'
```

`sudo meshi database backup meshi.dump` prints this line for your database. A
`pg_dump` before version 16 wants a file in the place of the word `system`,
such as `/etc/ssl/certs/ca-certificates.crt`.

The rest of the backup is the key file, which you have [copied
already](#the-first-machine), and the files in `/etc/meshi`. Your own backups of
the whole server do as well, with an archive to go back to any minute.

**Restore** into a new database, and never into the one that is in use. So all
of the backup is there in the end, or the old database as it was. `sudo meshi
database restore meshi.dump` prints these steps with the names of your
database, and says which meshis are still connected:

1. Stop meshi on every machine:

   ```console
   $ sudo systemctl stop meshi
   ```

2. In psql, as an administrator of the server, put the present database aside,
   and make an empty one. The first line fails while a meshi is connected. After
   it, one that you have forgotten finds no database, and waits:

   ```sql
   ALTER DATABASE meshi RENAME TO meshi_before;
   CREATE DATABASE meshi_restored OWNER meshi ENCODING 'UTF8' TEMPLATE template0;
   REVOKE CONNECT, TEMPORARY ON DATABASE meshi_restored FROM PUBLIC;
   ```

   When the first line fails although every meshi is stopped, a machine that lost
   its power or its network has left sessions there. The server ends them by
   itself within a minute and a half, and this does at once: `SELECT
   pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'meshi';`

3. Put the backup there, all of it or nothing. `pg_restore` must not be older
   than the `pg_dump` that has written it. Leave none of the flags out, and
   never use `--data-only`:

   ```console
   $ pg_restore --exit-on-error --single-transaction --no-owner --dbname='postgres://meshi@db.example.com:5432/meshi_restored?sslmode=verify-full&sslrootcert=system' meshi.dump
   ```

4. Look at it. This compares its version with that of meshi, and opens every
   secret in it with the key file of this machine:

   ```console
   $ sudo meshi database check --database postgres://meshi@db.example.com:5432/meshi_restored --database-password-file /etc/meshi/db-password --database-key-file /var/lib/meshi/meshi.key
   ```

5. When it ends with `It is in order.`, give it the name, in psql:

   ```sql
   ALTER DATABASE meshi_restored RENAME TO meshi;
   ```

6. Start meshi on every machine:

   ```console
   $ sudo systemctl start meshi
   ```

**What has changed since the backup is gone**, as after a failover, and meshi
notices it when it starts. Go through [what is there
again](#what-is-there-again-after-a-loss): people who were disabled since then can
sign in.

Remove `meshi_before` when you are sure that you do not need it. To go back to
it, stop meshi, and give the two databases the other names.

When your provider puts back the whole server, or a cluster manager goes back
to a minute, only steps 1, 4 and 6 are yours, with the name of the database
that you use. Put a backup back with `pg_restore` or with PostgreSQL's own
recovery, which begins a new timeline.

**A snapshot** of the server's disk or of its virtual machine is another matter.
When the server simply goes on from an older one, meshi cannot know that the
database is older than it was. An operation that waited or ran at the time of the
snapshot, such as a reboot or an install, can run again when meshi starts, on a
server that may be in use since, and neither `database check` nor the audit log
says anything. So do not put
a snapshot in the place of the server. Bring it up as another server that no
meshi knows, take a `pg_dump` there, and restore that with the steps above: then
meshi notices.

### A new password for the role

In psql, `\password meshi`. Then, on every machine, write the password into
`/etc/meshi/db-password`, and look whether it works. The command opens a new
connection:

```console
$ sudoedit /etc/meshi/db-password
$ sudo meshi database check
```

meshi needs no restart. Its open connections go on for up to 30 minutes, so do
not wait with the second machine: one that you forget stops working only then.
Its log says `password authentication failed`, and names the file.

The key for the credentials in the database is another thing, and has a change of
its own.

### A new key with PostgreSQL

The [key file](#the-first-machine) encrypts the credentials in the database, and
every machine has a copy of it. When the key may be in other hands, as after a
machine or a copy of the file was stolen, give the database a new one. meshi
works all the time meanwhile.

It takes two runs of one command. The first one adds a new key to the file on one
machine, and nothing uses it yet. Then you copy the file to the others. With the
second run the new key takes the place of the old one, for all of them at once.
Each run says first which of the two it is, and at the end what comes next.

1. On one of the machines:

   ```console
   $ sudo meshi database rotate-key
   ```

   `/var/lib/meshi/meshi.key` has one line more now, at its end, and nothing else
   has changed.

2. Bring that file to each other machine, as [at the
   beginning](#a-second-machine), also to one whose meshi does not run now, and
   put it in its place there:

   ```console
   $ sudo install -o meshi -g meshi -m 0600 meshi.key /var/lib/meshi/meshi.key
   ```

   Then delete the copy that you have brought. meshi reads the file by itself,
   within 10 seconds.

3. Look who has the new key. On each machine this names those that are connected
   and lack it:

   ```console
   $ sudo meshi database check
   ```

   ```
   Note:      the key 5f0c1a2b comes next: the second run of 'meshi database rotate-key' has it seal, once every meshi has it. Connected, and without it: two (192.0.2.12)
   ```

4. When nobody is named there any more, the second run, on any of the machines:

   ```console
   $ sudo meshi database rotate-key
   ```

   It names the meshis that are connected, and asks whether one is missing. That
   one does not start again without the new key. When you say yes, the new key
   seals, and all credentials are encrypted with it again.

5. Make a new [backup](#back-up-and-restore-with-postgresql), and copy the key file
   to where you keep it:

   ```console
   $ sudo install -d -m 0700 /root/meshi-keys
   $ sudo cp -p --backup=numbered /var/lib/meshi/meshi.key /root/meshi-keys/
   ```

**The old key** stays in the files: nothing needs it any more but the backups until
now. So keep that copy with both keys as long as you have those, and take the line
with the old key out of the file on every machine. `sudo meshi database check` names
it, with the number of its line: a new key is always below the old ones. Type the
check once more after you have changed the file, and before meshi starts again. It
says so when the wrong line is gone. Wait for a day with all that if you have a
standby: when it [takes over without the last
changes](#when-another-server-takes-over), the old key counts again.

**What cannot go wrong here:**

- **The second run too early.** It is refused while a meshi is connected that lacks
  the new key, with the names of the machines, and `--yes` does not change that. It
  is refused for half a minute after the server was started again, too, or one of its
  processes has crashed, or another server has taken over, as not every meshi may be
  connected again.
- **The first run twice**, on two machines. The second one says where the new key
  is, and adds none. Copy the file from there. When no meshi that is connected has
  the new key, the change begins again with another one, and the question says so.
- **A run that was cut off.** Type the command again, on any machine that has the
  file: it says how far the change is, and goes on. Until it is done the files need
  both keys, and have them.
- **A machine that you forgot**, and that was switched off. Its meshi ends when it
  starts, changes nothing, and names the key that it lacks. Copy the file there.

Who has the old key and an old copy of the database still reads what is in that
copy. After a leak, [change the credentials
too](security.md#on-a-postgresql-server).

#### Where a tool provides the key file

When a tool writes the file on every machine, or a container gets it from
elsewhere, meshi cannot add a line to it, or loses that line again. Then you add
the line, and tell meshi which key it is.

1. Add a new key at the end of the file, in the place where the tool takes it from.
   Leave the lines that are there. This makes such a line, in a file named
   `meshi.key`, without showing it. The `echo` ends the line before, if nothing else
   does, as two keys in one line are none. Empty lines do not count:

   ```console
   $ (echo; openssl rand -base64 32) >> meshi.key
   ```

2. Have the tool bring the file to every machine.

3. `sudo meshi database check` names the new key by its ID, on every machine:

   ```
   Note:      nothing in the database needs this key in the key file here: 5f0c1a2b (line 4). An old one goes with the backups that need it, and can leave the file then. A new one that was just added by hand, at the end of the file, comes next with 'meshi database rotate-key --new-key=ID'
   ```

   When it names several, yours is the one in the last line. Do not take an old one:
   it may be in other hands.

4. Make it the next one, on one of the machines, with that ID. This is the first of
   the two runs:

   ```console
   $ sudo meshi database rotate-key --new-key=5f0c1a2b
   ```

   Then go on with step 3 [above](#a-new-key-with-postgresql). The second run has no
   `--new-key`.

meshi never takes a key by itself that it has not made: a file can have old ones,
too. The flag wants the ID and not the key. A key that you have typed into a
command is in the history of the shell: take another one.

### When the key is lost with PostgreSQL

When the key file of one machine is gone, nothing is lost: copy it from another
machine. This is about the day when no machine and no backup has the key any more.
Then nobody can read the credentials in the database again, and meshi does not
start. The servers, their notes, prices, labels and history, the accounts, the
profiles and the users are still there. `meshi database forget-key` gives the
credentials up and keeps the rest, and then you enter them again.

**Look for the key first.** The message of the start names its ID, and so does
`sudo meshi database check`:

- **On every other machine** that has or had a meshi on this database, also on one
  that is switched off. `sudo meshi database check` says there which keys its file
  has.
- **Where you keep copies**, as in `/root/meshi-keys`, and in the backups of the
  machines. An older copy may have the key, too. `sudo meshi database check
  --database-key-file=FILE` says which keys are in a file.
- **Does a meshi still run?** Then leave it running, and look into its key file.
  `forget-key` names the machine, and refuses. When its file is gone as well, only
  the memory of that meshi has the key, and nobody gets it out from there. But it
  works as before until it is stopped or its machine is. Use that time: have the new
  credentials of every account ready, and stop it only then.

With the right file, put it in [its place](#a-second-machine) and start meshi. That
is all.

**What is lost without it** is in the table [for a database in a
file](#when-the-key-is-lost), with one difference: the shared tokens are in the
database here, and go too. Where people sign in with them, the next start makes
new ones.

**Step by step:**

1. Stop meshi on every machine:

   ```console
   $ sudo systemctl stop meshi
   ```

2. On one of them, at a terminal:

   ```console
   $ sudo meshi database forget-key
   ```

   It lists by name what is lost, and changes nothing yet. It refuses when the key
   file here has the key, when a file beside it has it or may have it, and while a
   meshi is connected. When the meshi that led was not stopped, but killed or cut off,
   it refuses for a minute and a half, and names its machine: look there first.

3. Before you go on, make a backup in another window, with the line that the command
   prints. No copy of the database is kept otherwise. It is good for one thing: if
   the key turns up after all, the backup and the key together bring everything back.

   ```console
   $ pg_dump --format=custom --file='meshi-before-forget-key.dump' 'postgres://meshi@db.example.com:5432/meshi?sslmode=verify-full&sslrootcert=system'
   ```

4. When the list is right, type `forget`. What the key had encrypted is deleted, and
   a new key is in `/var/lib/meshi/meshi.key`. Right after a start of the database's
   server the command waits before that, for half a minute at most, and says so. Keep
   what it has printed: it is the list of what to enter again. Copy the file to where
   you keep it. An older copy there stays:

   ```console
   $ sudo install -d -m 0700 /root/meshi-keys
   $ sudo cp -p --backup=numbered /var/lib/meshi/meshi.key /root/meshi-keys/
   ```

5. **Bring the new file to every other machine before meshi starts there**, and put it
   in its place:

   ```console
   $ sudo install --backup=numbered -o meshi -g meshi -m 0600 meshi.key /var/lib/meshi/meshi.key
   ```

   A key file that was there stays beside it, as `meshi.key.~1~`. It may have the lost
   key, so look which one it has, with its name behind `--database-key-file=` as
   above. If it is the lost one, it [has turned up](#a-lost-key-that-turns-up).

6. Start meshi on each of them:

   ```console
   $ sudo systemctl start meshi
   ```

7. Enter everything again: this is the same as with a database in a file, from [step
   5](#when-the-key-is-lost) there, with what comes after the steps. An
   administrator with a password gets a new one with `sudo meshi user reset-password
   admin --reason "the key of the database was lost"`. The shared tokens are gone.
   Where people sign in with them, there are new ones: `sudo meshi token show admin`.
   Where only scripts use one, make it: `sudo meshi token rotate admin`, or `viewer`.

**A machine that you forgot** does no harm. Without the new file, or with an old one,
its meshi ends when it starts, and says which key it needs. `forget-key` there refuses,
and says that the new key is on another machine, or that the file is not the one of
this database. Bring the new file, as in step 5, which keeps the old one. Two people
who run it at the same moment on two machines delete everything once: one of them has
the new key file, and the other one is told where it is.

**A run that was cut off** leaves everything as it was, or everything done. Type the
command again: it says which, or goes on. A new key file may be there already. Leave
it there, as the next run uses it.

**Where a tool provides the key file**, or meshi may not write it, make a file with
one new line [as above](#where-a-tool-provides-the-key-file), bring it to every
machine, and go on with `sudo meshi database forget-key --new-key=ID`. `database
check` names the ID.

**One of several keys.** The file can hold more than one, such as in the middle of a
change. When one of them is lost, only what that one had encrypted goes, and the key
file stays as it is.

#### A lost key that turns up

Add its line to the key file on every machine, below the new one, and
[restore](#back-up-and-restore-with-postgresql) the backup from step 3. All of it is
there again, as it was then. What you have changed since is not in it. When you have
entered most of it again already, go on with the new key, and keep the file with the
old one as long as that backup.

### When another server takes over

While the database is away, changes get an error that says so. When it is back,
meshi goes on by itself, on the same server or on another one that has become the
primary. The log has an error every few seconds until then, and sometimes for 90
seconds longer.

**meshi finds another server only by the URL.** So that names [all of
them](#the-url-of-the-database), with commas between, or a name that your cluster
manager moves to the new primary. The certificate of each server needs the name
that the URL has for it. With the name of one server alone, meshi goes on asking
that one, until you change the URL on every machine and restart meshi there.

- **The leader ends itself after 75 seconds**, as another one may lead by then, and
  at once when the database has lost changes: `meshi ends at once, for it has lost
  the lead; its service starts it again`. The service calls that a failure with the
  code 1, and starts it again. It is there for people again when the database is.
  There is nothing to do about it.
- **Until a meshi leads again** it can take a minute and a half more, also with one
  meshi alone. No account is synced and no operation runs until then.
- **The other meshis** go on to show what they have read before. With one meshi
  alone, there is nothing to see after the 75 seconds.
- **An open [terminal](#terminals-on-hosts) ends**, and none opens. Behind [the
  balancer above](#one-address-for-several-machines) that takes some seconds. Without
  one, or when it was [opened before the balancer's last reload](#terminals-on-hosts),
  it takes one to two minutes. The leader's end with it.
- **Nobody is signed out**, unless the database was away for longer than
  `sessions.idleTimeout`, which is 15 minutes.

**A standby that takes over may lack the last changes**, those that the old
server had not sent to it yet. meshi notices that the database is on another
server, and from then on is careful with what it cannot know:

- **It sends no request a second time.** A reboot, an install or another
  operation that was asked for before the failover, and may have begun, is
  Failed: `interrupted: the database lost its last changes …`. Look at the
  server, and ask again if there is still a reason to. Until meshi knows how
  the server is, such a request cannot be withdrawn either.
- **For 24 hours it moves no server by itself**: none [back into the rescue
  system](hosts.md#when-a-server-that-waits-restarts), and no [new
  one](accounts.md#new-servers-by-themselves). The host says why, and a person
  can ask for the move.
- **A server that an account's first sync after it does not know yet** is left to
  a person, in every account: meshi may have begun to move it. Its host says `look
  which system it runs`.
- **What people did right before it** may have to be done again, as the next part
  says.

**To lose nothing**, have the server wait for a standby at each write
(`synchronous_standby_names`). Do that only with two standbys, or with a
cluster manager that turns it off in time: with one alone, nothing can be stored
from the moment on when it dies. meshi says so then, and so does `database
check`.

Two servers that both take writes, as after a failover that left the old one
running, meshi does not notice on its own: your cluster manager has to prevent
that. An upgrade with `pg_upgrade` looks to meshi like a failover that may have
lost something.

#### What is there again after a loss

The audit log is not in the database, so it still says what was changed. Whoever
notices the loss first, one of the meshis or a command, has a line
`database.changes-lost` in it, with when that was noticed, and why. `lastChangeAt`
there is the time of the last change that is not lost, by the clock of the server.
`sudo meshi database check` says it too, until about an hour after that line. Look
at the lines from between the two:

- **After a failover**, all since the standby got its last change. That is a few
  seconds before the failover as a rule, and days when it had been cut off for
  days. In psql on the new primary, `SELECT pg_last_xact_replay_timestamp();` says
  when it was, until that server is started again.
- **After a restore**, all since the backup.

Where the lines are:

- **Each meshi has the lines of what was done through it**, so look on every
  machine. With the package they are in `sudo journalctl -u meshi`, with a
  container in its log.
- **A [command](#commands-with-postgresql)** has its line where it was typed, and in
  no meshi's log. The log of sudo has who ran one.

| What may be lost, or there again | The events |
|---|---|
| a change of an account, a server, a profile, a price, a note or a user's name, and a decision about disks | `api.write`, `user.updated`, `disks.decided`, `disks.decision-removed` |
| an operation, although the ISP has had the request: look at the server before you ask again | `api.write` |
| a new user, or a role that was given, is gone. A user who had been enabled again is disabled, or inactive | `user.created`, `binding.created`, `user.enabled`, `user.reactivated` |
| a user who was deleted or disabled can sign in | `user.deleted`, `user.disabled` |
| a role that was taken away or changed counts as before. While [terminals](#terminals-on-hosts) are on, `admin` opens a shell on a server | `binding.deleted`, `binding.updated` |
| the old password and the old app work, and so do the sessions that their change had ended | `auth.password.changed`, `auth.password.reset`, `auth.mfa.enrolled`, `auth.mfa.reset` |
| a used recovery code works once more. After new ones were made, the old ones work, and the new ones do not | `auth.recovery_code.used`, `auth.recovery_codes.renewed` |
| a session that was signed out or ended goes on, for who has its cookie | `session.ended` |
| a shared token that was replaced works | `auth.token.rotated`, `auth.tokens.changed` |
| a keyring that was replaced, as after a leak, is the old one, with its sessions | `keyring.replaced` |
| a secret that a command wrote, such as that of an identity provider, is the old one | `secret.set` |
| an SSH host key that was forgotten is recorded again. [A server's login](hosts.md#a-server-with-a-login-of-its-own) that was set, replaced or removed is the one from before, with its host key. A terminal may open to either without a question, as somebody had confirmed it | `host.key.forgotten`, `api.write` with `login` in its `details` |
| the [old key](#a-new-key-with-postgresql) of the database counts again. When its line is out of the key files, put it back, and then change the key once more | `database.key.added`, `database.key.rotated` |
| what `forget-key` had deleted is there again, and needs [the lost key](#when-the-key-is-lost-with-postgresql). Run it once more: it takes the new key that is in the file | `database.key.forgotten` |

Where people went over to accounts of their own after the backup, without an
`auth.yaml`, the shared tokens are the way in again: [go over once
more](#from-shared-tokens-to-people).

After an old backup it is quicker to end every session with `sudo meshi keyring
rotate`, and to replace the tokens with `sudo meshi token rotate admin` and `sudo
meshi token rotate viewer`. Each meshi takes the new keyring within 30 seconds, so
sign in after that. Users, roles, passwords and apps need a look all the same.
`sudo meshi database check` says, too, when changes may have been lost.

### What to watch with PostgreSQL

- **The disk of the server.** What fills it is seldom meshi: it is an archive
  that fails (`archive_command`), or a replication slot of a standby that is
  gone. The server keeps its log for both until the disk is full, and then
  nothing can be stored: `the disk of the database is full`.
- **Connections.** Each meshi has 6. Those of a machine that was cut off stay on
  the server for up to a minute and a half. So let `max_connections` have room for
  some more.
- **A pooler** between has to work in session mode, as pgbouncer does with
  `pool_mode = session`. In transaction mode a meshi hears of the writes of the
  others late, and nobody has tested the rest.
- **Other databases on the same server** share its queue of notifications and
  its standbys. A program of theirs that hangs in a commit can hold up the
  writes of meshi, which get an error after 15 seconds.
- **The metrics** of each meshi ([reference](reference.md#metrics)):
  `meshi_database_errors_total`, `meshi_database_lock_wait_seconds` and
  `meshi_database_listening`.

## See also

- [Getting started](getting-started.md): from the installation to the
  first hosts.
- [Cluster API](cluster-api.md): meshi in a Cluster API management
  cluster, today and in step 2.
- [The chart](helm.md): what it renders, the CRDs and tokens across
  upgrades, accounts from values, GitOps.
- [Chart values](../charts/meshi/README.md): every value.
- [Authentication](authentication.md): sign-in with identity
  providers and local users, roles and role bindings.
- [OS profiles](profiles.md): the published ones, the storage, your own.
- [Security](security.md): tokens, sessions, RBAC, network exposure.
- [Troubleshooting](troubleshooting.md): a pod or a service that does not
  start, an account that does not sync.
